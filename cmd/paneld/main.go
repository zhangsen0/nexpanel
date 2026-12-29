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

	builtin "github.com/zhangsen0/nexpanel/builtin-plugins"
	"github.com/zhangsen0/nexpanel/internal/auth"
	"github.com/zhangsen0/nexpanel/internal/bootstrap"
	"github.com/zhangsen0/nexpanel/internal/config"
	"github.com/zhangsen0/nexpanel/internal/core"
	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/httpserver"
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
	selfTest        bool
	version         bool
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "paneld: "+err.Error())
		os.Exit(1)
	}
}

func run() error {
	var f flags
	fs := flag.NewFlagSet("paneld", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&f.configPath, "config", "", "path to paneld.json (default platform path)")
	fs.StringVar(&f.listen, "listen", "", "listen address (default from config, 127.0.0.1:7800)")
	fs.StringVar(&f.dataDir, "data-dir", "", "data directory")
	fs.StringVar(&f.logDir, "log-dir", "", "log directory")
	fs.StringVar(&f.tlsCert, "tls-cert", "", "TLS certificate PEM (required for non-loopback listeners)")
	fs.StringVar(&f.tlsKey, "tls-key", "", "TLS private key PEM")
	fs.BoolVar(&f.allowPkgInstall, "allow-package-install", false, "enable the high-risk package.install capability (Linux apt only)")
	fs.StringVar(&f.bootstrapToken, "bootstrap-token-file", "", "file containing a one-time owner bootstrap token")
	fs.StringVar(&f.createUser, "create-user", "", "create an administrator account and exit")
	fs.StringVar(&f.passwordFile, "password-file", "", "file containing the password for --create-user")
	fs.StringVar(&f.role, "role", "owner", "role for --create-user")
	fs.BoolVar(&f.selfTest, "self-test", false, "run local, no-network self checks and exit")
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
	platform := runtime.GOOS + "/" + runtime.GOARCH
	app, err := core.New(ctx, cfg, core.Options{
		BuiltinProvider: builtin.Provider{
			CoreVersion: config.Version, Platform: platform, KnownCaps: rbac.KnownSet(),
		},
	})
	if err != nil {
		return err
	}
	defer app.Close()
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

// selfTest exercises storage and the NVM in an isolated temporary directory.
// It performs no network access, starts no listeners and never touches the
// configured production data directories.
func selfTest() error {
	dir, err := os.MkdirTemp("", "nexpanel-selftest-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	st, err := storage.Open(dir, storage.Options{})
	if err != nil {
		return fmt.Errorf("storage self-test: %w", err)
	}
	if err := st.Put("selftest", "k", map[string]any{"ok": true}); err != nil {
		st.Close()
		return fmt.Errorf("storage write self-test: %w", err)
	}
	var got map[string]any
	if ok, err := st.GetJSON("selftest", "k", &got); err != nil || !ok || got["ok"] != true {
		st.Close()
		return errors.New("storage read self-test failed")
	}
	if err := st.Close(); err != nil {
		return fmt.Errorf("storage close self-test: %w", err)
	}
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
		return fmt.Errorf("nvm encode self-test: %w", err)
	}
	dec, err := nvm.Decode(raw)
	if err != nil {
		return fmt.Errorf("nvm decode self-test: %w", err)
	}
	vm, err := nvm.New(dec, nvm.DefaultLimits(), func(context.Context, string, []nvm.Value) (nvm.Value, *errs.Error) {
		return nvm.Null(), errs.New(errs.PluginHostDenied, "self-test has no host")
	})
	if err != nil {
		return fmt.Errorf("nvm init self-test: %w", err)
	}
	out, verr := vm.Call(context.Background(), "main", nil)
	if verr != nil || out.Kind != nvm.KindInt || out.Int != 42 {
		return fmt.Errorf("nvm execution self-test failed: %v", verr)
	}
	// manifest self-test: verify embedded builtins load and all modules decode.
	provider := builtin.Provider{CoreVersion: config.Version, Platform: runtime.GOOS + "/" + runtime.GOARCH, KnownCaps: rbac.KnownSet()}
	bs, err := provider.Builtins()
	if err != nil {
		return fmt.Errorf("builtin plugin self-test: %w", err)
	}
	for _, b := range bs {
		if _, err := nvm.Decode(b.Module); err != nil {
			return fmt.Errorf("builtin %s module self-test: %w", b.Manifest.ID, err)
		}
	}
	// JSON stdout stays machine-readable for release smoke tests.
	b, _ := json.Marshal(map[string]any{"ok": true, "storage": true, "nvm": true, "builtin_plugins": len(bs), "version": config.Version})
	fmt.Println(string(b))
	return nil
}
