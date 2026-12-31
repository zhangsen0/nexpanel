// paneld is the single executable NexPanel core. It contains the HTTP server,
// plugin VM, OS adapters, market client, updater and embedded UI.
package main

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/zhangsen0/nexpanel/internal/auth"
	"github.com/zhangsen0/nexpanel/internal/bootstrap"
	"github.com/zhangsen0/nexpanel/internal/config"
	"github.com/zhangsen0/nexpanel/internal/core"
	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/httpserver"
	"github.com/zhangsen0/nexpanel/internal/osadapter"
	"github.com/zhangsen0/nexpanel/internal/plugin/nvm"
	"github.com/zhangsen0/nexpanel/internal/rbac"
	"github.com/zhangsen0/nexpanel/internal/storage"
	"github.com/zhangsen0/nexpanel/internal/webui"
)

type flags struct {
	configPath      string
	listen          string
	dataDir         string
	logDir          string
	tlsCert         string
	tlsKey          string
	allowPkgInstall bool
	bootstrapToken  string
	createUser      string
	passwordFile    string
	role            string
	preinstallCore  bool
	selfTest        bool
	doctor          bool
	initTLSDir      string
	initTLSSan      string
	initTLSForce    bool
	version         bool
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "paneld: "+err.Error())
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) > 1 && os.Args[1] == "uninstall" {
		return runUninstall(os.Args[2:])
	}
	var f flags
	fs := flag.NewFlagSet("paneld", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&f.configPath, "config", "", "path to paneld.json (default platform path)")
	fs.StringVar(&f.listen, "listen", "", "listen address (default from config, 127.0.0.1:7800)")
	fs.StringVar(&f.dataDir, "data-dir", "", "data directory")
	fs.StringVar(&f.logDir, "log-dir", "", "log directory")
	fs.StringVar(&f.tlsCert, "tls-cert", "", "TLS certificate PEM (required for non-loopback listeners)")
	fs.StringVar(&f.tlsKey, "tls-key", "", "TLS private key PEM")
	fs.BoolVar(&f.allowPkgInstall, "allow-package-install", false, "enable package.install capability (enabled by default; set allow_package_install=false in config to disable)")
	fs.StringVar(&f.bootstrapToken, "bootstrap-token-file", "", "file containing a one-time owner bootstrap token")
	fs.StringVar(&f.createUser, "create-user", "", "create an administrator account and exit")
	fs.StringVar(&f.passwordFile, "password-file", "", "file containing the password for --create-user")
	fs.StringVar(&f.role, "role", "owner", "role for --create-user")
	fs.BoolVar(&f.preinstallCore, "preinstall-core-plugins", false, "install the latest official core plugins that are missing and exit")
	fs.BoolVar(&f.selfTest, "self-test", false, "run local, no-network self checks and exit")
	fs.BoolVar(&f.doctor, "doctor", false, "run local diagnostics (identity, capabilities, storage, NVM, loopback) and print JSON")
	fs.StringVar(&f.initTLSDir, "init-tls-dir", "", "generate a self-signed TLS certificate/key pair in this directory and exit")
	fs.StringVar(&f.initTLSSan, "init-tls-san", "", "comma-separated extra public IPs or DNS names for --init-tls-dir")
	fs.BoolVar(&f.initTLSForce, "init-tls-force", false, "overwrite existing TLS material for --init-tls-dir")
	fs.BoolVar(&f.version, "version", false, "print version and exit")
	if err := fs.Parse(os.Args[1:]); err != nil {
		return err
	}
	if f.version {
		fmt.Printf("NexPanel %s (%s/%s)\n", config.Version, runtime.GOOS, runtime.GOARCH)
		return nil
	}
	if f.selfTest {
		return selfTest()
	}
	if f.doctor {
		return doctor()
	}
	if f.initTLSDir != "" {
		return initTLSDir(f.initTLSDir, f.initTLSSan, f.initTLSForce)
	}
	cfgPath := f.configPath
	if cfgPath == "" {
		cfgPath = bootstrap.DefaultConfigPath()
	}
	cfg, _, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	if f.listen != "" {
		cfg.Listen = f.listen
	}
	if f.dataDir != "" {
		cfg.DataDir = f.dataDir
	}
	if f.logDir != "" {
		cfg.LogDir = f.logDir
	}
	if f.tlsCert != "" {
		cfg.TLSCert = f.tlsCert
	}
	if f.tlsKey != "" {
		cfg.TLSKey = f.tlsKey
	}
	if f.allowPkgInstall {
		cfg.AllowPackageInstall = true
	}
	cfg.Normalize()
	if err := cfg.ValidateSecurity(); err != nil {
		return err
	}
	if os.Getenv("GOMAXPROCS") == "" {
		runtime.GOMAXPROCS(1)
	}
	debug.SetGCPercent(50)
	debug.SetMemoryLimit(cfg.MemoryLimitBytes)
	if _, err := bootstrap.Prepare(cfgPath, &cfg); err != nil {
		return err
	}
	lock, err := bootstrap.Acquire(filepath.Join(cfg.DataDir, "paneld.lock"))
	if err != nil {
		return err
	}
	defer lock.Release()

	if f.createUser != "" {
		return createUser(cfg, f)
	}
	if f.preinstallCore {
		return preinstallCore(cfg)
	}
	return serve(cfg, f)
}

func createUser(cfg config.Config, f flags) error {
	if f.passwordFile == "" {
		return errors.New("--create-user requires --password-file")
	}
	pw, err := readSecretFile(f.passwordFile)
	if err != nil {
		return fmt.Errorf("read password file: %w", err)
	}
	st, err := storage.Open(cfg.DataDir, storage.Options{})
	if err != nil {
		return err
	}
	defer st.Close()
	authMgr := auth.NewManager(st, auth.Options{})
	rec, err := authMgr.CreateUser(f.createUser, pw, rbac.Role(f.role))
	if err != nil {
		return err
	}
	fmt.Printf("created user %s with role %s\n", rec.Username, rec.Role)
	return nil
}

func serve(cfg config.Config, f flags) error {
	var bootstrapToken string
	if f.bootstrapToken != "" {
		b, err := os.ReadFile(f.bootstrapToken)
		if err != nil {
			return fmt.Errorf("read bootstrap token file: %w", err)
		}
		bootstrapToken = strings.TrimSpace(string(b))
		if bootstrapToken == "" {
			return errors.New("bootstrap token file is empty")
		}
		_ = os.Remove(f.bootstrapToken)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Production embeds no plugin code. Missing official core plugins are
	// installed from the trusted official market at first run; installed
	// versions are never replaced by a core update.
	app, err := core.New(ctx, cfg, core.Options{})
	if err != nil {
		return err
	}
	defer app.Close()
	ensureCtx, cancelEnsure := context.WithTimeout(ctx, 10*time.Minute)
	if err := app.EnsurePreinstalledCorePlugins(ensureCtx); err != nil {
		app.Log.Warn("core plugin preinstall incomplete; will retry on next start", "error", err)
	}
	cancelEnsure()
	// After the panel core version changes (for example the built-in updater
	// replaced the binary), upgrade installed official core plugins to the
	// latest compatible versions from the official market. Run this in the
	// background so a slow mirror never delays panel startup; if it fails the
	// marker stays at the old version and it retries on the next start.
	var runState struct {
		Version string `json:"version"`
	}
	prevVersion := ""
	if ok, _ := app.Store.GetJSON("core.runtime", "last_version", &runState); ok {
		prevVersion = runState.Version
	}
	if prevVersion == "" {
		_ = app.Store.Put("core.runtime", "last_version", map[string]any{"version": config.Version})
	} else if prevVersion != config.Version {
		go func() {
			upgradeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			if err := app.EnsureUpdatedOfficialCorePlugins(upgradeCtx); err != nil {
				app.Log.Warn("core plugin auto update incomplete; will retry on next start", "from", prevVersion, "to", config.Version, "error", err)
				return
			}
			_ = app.Store.Put("core.runtime", "last_version", map[string]any{"version": config.Version})
			app.Log.Info("core plugins auto updated after panel upgrade", "from", prevVersion, "to", config.Version)
		}()
	}
	if bootstrapToken != "" {
		app.SetBootstrapToken(bootstrapToken)
	}
	server := httpserver.New(app, webui.Static(), config.Version)
	httpSrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           server.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 * 1024,
		ErrorLog:          nil,
	}
	if cfg.TLSCert != "" {
		httpSrv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen %s: %w", cfg.Listen, err)
	}
	scheme := "http"
	if cfg.TLSCert != "" {
		scheme = "https"
	}
	fmt.Printf("NexPanel %s listening on %s://%s (data %s)\n", config.Version, scheme, cfg.Listen, cfg.DataDir)
	if app.Auth.FirstRun() && bootstrapToken == "" {
		fmt.Printf("No administrator exists. Create one with: paneld --create-user admin --password-file <file> --data-dir %s\n", cfg.DataDir)
	}
	errCh := make(chan error, 1)
	go func() {
		if cfg.TLSCert != "" {
			errCh <- httpSrv.ServeTLS(ln, cfg.TLSCert, cfg.TLSKey)
		} else {
			errCh <- httpSrv.Serve(ln)
		}
	}()
	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
		if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}

// preinstallCore runs the automatic official-core-plugin installation without
// starting the HTTP server. The installer invokes it after deploying the
// binary and before starting the service, so a fresh installation already has
// the latest official plugins installed.
func preinstallCore(cfg config.Config) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	app, err := core.New(ctx, cfg, core.Options{SkipJobWorkers: true})
	if err != nil {
		return err
	}
	defer app.Close()
	if err := app.EnsurePreinstalledCorePlugins(ctx); err != nil {
		return fmt.Errorf("preinstall core plugins: %w", err)
	}
	fmt.Println("official core plugins are installed")
	return nil
}

func readSecretFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	s := strings.TrimRight(string(b), "\r\n")
	if s == "" {
		return "", errors.New("secret file is empty")
	}
	return s, nil
}

type selfTestResult struct {
	Storage bool
	NVM     bool
	Errors  []string
}

func (r selfTestResult) OK() bool {
	return r.Storage && r.NVM
}

func runSelfTest() selfTestResult {
	res := selfTestResult{}
	if err := checkStorageSelfTest(); err != nil {
		res.Errors = append(res.Errors, "storage: "+err.Error())
	} else {
		res.Storage = true
	}
	if err := checkNVMSelfTest(); err != nil {
		res.Errors = append(res.Errors, "nvm: "+err.Error())
	} else {
		res.NVM = true
	}
	return res
}

// checkStorageSelfTest exercises the WAL store in an isolated temp directory.
func checkStorageSelfTest() error {
	dir, err := os.MkdirTemp("", "nexpanel-selftest-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	st, err := storage.Open(dir, storage.Options{})
	if err != nil {
		return err
	}
	if err := st.Put("selftest", "k", map[string]any{"ok": true}); err != nil {
		st.Close()
		return fmt.Errorf("write: %w", err)
	}
	var got map[string]any
	if ok, err := st.GetJSON("selftest", "k", &got); err != nil || !ok || got["ok"] != true {
		st.Close()
		return errors.New("read-back failed")
	}
	if err := st.Close(); err != nil {
		return fmt.Errorf("close: %w", err)
	}
	return nil
}

func checkNVMSelfTest() error {
	// vm: return 42
	code := make([]byte, 10)
	code[0] = nvm.OpConstI64
	binary.BigEndian.PutUint64(code[1:9], 42)
	code[9] = nvm.OpRet
	mod := &nvm.Module{
		Name: "self-test", Version: nvm.FormatVersion,
		Functions: []nvm.Function{{Name: "main", Code: code}},
		Exports:   map[string]uint16{"main": 0},
	}
	raw, err := nvm.Encode(mod)
	if err != nil {
		return fmt.Errorf("encode: %w", err)
	}
	dec, err := nvm.Decode(raw)
	if err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	vm, err := nvm.New(dec, nvm.DefaultLimits(), func(context.Context, string, []nvm.Value) (nvm.Value, *errs.Error) {
		return nvm.Null(), errs.New(errs.PluginHostDenied, "self-test has no host")
	})
	if err != nil {
		return fmt.Errorf("init: %w", err)
	}
	out, verr := vm.Call(context.Background(), "main", nil)
	if verr != nil || out.Kind != nvm.KindInt || out.Int != 42 {
		return fmt.Errorf("execution failed: %v", verr)
	}
	return nil
}

// selfTest exercises storage and the NVM in an isolated temporary directory.
// It performs no network access, starts no listeners and never touches the
// configured production data directories.
func selfTest() error {
	res := runSelfTest()
	if !res.OK() {
		return errors.New(strings.Join(res.Errors, "; "))
	}
	// JSON stdout stays machine-readable for release smoke tests.
	b, _ := json.Marshal(map[string]any{"ok": true, "storage": true, "nvm": true, "embedded_plugins": 0, "version": config.Version})
	fmt.Println(string(b))
	return nil
}

// doctor performs local startup diagnostics without touching production data.
// It verifies the plugins/storage runtime, OS adapter identity/capabilities and
// local loopback listener support. Unsupported platform capabilities are
// reported but do not make a valid minimal system fail the doctor check.
func doctor() error {
	res := runSelfTest()
	report := map[string]any{
		"product":      "NexPanel",
		"version":      config.Version,
		"runtime_os":   runtime.GOOS,
		"runtime_arch": runtime.GOARCH,
		"go_version":   runtime.Version(),
		"checks": map[string]any{
			"storage":          res.Storage,
			"nvm":              res.NVM,
			"embedded_plugins": map[string]any{"ok": true, "count": 0},
		},
	}
	var problems []string
	problems = append(problems, res.Errors...)

	dir, err := os.MkdirTemp("", "nexpanel-doctor-*")
	if err != nil {
		problems = append(problems, "adapter temp dir: "+err.Error())
	} else {
		defer os.RemoveAll(dir)
		adapter := osadapter.New(osadapter.Options{DataDir: dir})
		id, idErr := adapter.Identity(context.Background())
		if idErr != nil {
			problems = append(problems, "identity: "+idErr.Error())
			report["identity_error"] = idErr
		} else {
			report["identity"] = id
		}
		caps, capErr := adapter.Capabilities(context.Background())
		if capErr != nil {
			problems = append(problems, "capabilities: "+capErr.Error())
			report["capabilities_error"] = capErr
		} else {
			supported, unsupported := 0, 0
			for _, c := range caps.Capabilities {
				if c.Supported {
					supported++
				} else {
					unsupported++
				}
			}
			report["capabilities"] = map[string]any{
				"supported": supported, "unsupported": unsupported,
				"detail": caps.Capabilities,
			}
			report["checks"].(map[string]any)["capabilities"] = true
		}
		report["checks"].(map[string]any)["identity"] = idErr == nil
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		problems = append(problems, "loopback listener: "+err.Error())
		report["checks"].(map[string]any)["loopback"] = false
	} else {
		report["checks"].(map[string]any)["loopback"] = true
		report["loopback_address"] = listener.Addr().String()
		_ = listener.Close()
	}
	report["problems"] = problems
	report["ok"] = len(problems) == 0
	b, _ := json.MarshalIndent(report, "", "  ")
	fmt.Println(string(b))
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}
