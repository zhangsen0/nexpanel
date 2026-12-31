// Package containers implements the core container.runtime primitive used by
// NexPanel service plugins. It discovers a Docker or Podman CLI in a fixed set
// of system directories (never an arbitrary PATH), invokes it with explicit
// argv and a minimal environment, and maps failures to the stable errs shape
// without ever placing raw command output in an error.
//
// The package never starts a shell in production. Tests use fake executable
// scripts placed in Options.ToolDirs.
package containers

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

const (
	// platformName is attached to errors that are not tied to a detected
	// runtime (for example a missing runtime or an invalid argument).
	platformName = "container"
	// capability is the core primitive implemented by this package.
	capability = "container.runtime"

	defaultCommandTimeout = 1800 * time.Second
	defaultMaxOutputBytes = int64(1 << 20) // 1 MiB
)

// fixedToolPath is the fixed PATH supplied to runtime commands. The process
// PATH is never inherited; on Windows the system and program directories are
// used instead.
func fixedToolPath() string {
	if runtime.GOOS == "windows" {
		sysRoot := os.Getenv("SystemRoot")
		if sysRoot == "" {
			sysRoot = `C:\Windows`
		}
		parts := []string{
			filepath.Join(sysRoot, "System32"),
			sysRoot,
			filepath.Join(sysRoot, "System32", "Wbem"),
		}
		for _, key := range []string{"ProgramFiles", "ProgramFiles(x86)", "ProgramData"} {
			if v := os.Getenv(key); v != "" {
				parts = append(parts, v)
			}
		}
		if pf := os.Getenv("ProgramFiles"); pf != "" {
			parts = append(parts, filepath.Join(pf, "Docker", "Docker", "resources", "bin"))
		}
		return strings.Join(parts, ";")
	}
	return "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
}

// defaultToolDirs is the fixed directory allowlist searched for docker/podman
// and install tools. The process PATH is deliberately never consulted.
func defaultToolDirs() []string {
	if runtime.GOOS == "windows" {
		dirs := []string{}
		add := func(p string) {
			if p != "" {
				dirs = append(dirs, p)
			}
		}
		if pf := os.Getenv("ProgramFiles"); pf != "" {
			add(filepath.Join(pf, "Docker", "Docker", "resources", "bin"))
			add(filepath.Join(pf, "Docker", "Docker"))
		}
		if pd := os.Getenv("ProgramData"); pd != "" {
			add(filepath.Join(pd, "DockerDesktop", "version-bin"))
			add(filepath.Join(pd, "chocolatey", "bin"))
		}
		if sysRoot := os.Getenv("SystemRoot"); sysRoot != "" {
			add(filepath.Join(sysRoot, "System32"))
		}
		if la := os.Getenv("LOCALAPPDATA"); la != "" {
			add(filepath.Join(la, "Microsoft", "WindowsApps"))
		}
		add(`C:\Program Files\Docker\Docker\resources\bin`)
		add(`C:\Program Files\Docker\Docker`)
		add(`C:\ProgramData\DockerDesktop\version-bin`)
		add(`C:\ProgramData\chocolatey\bin`)
		add(`C:\Windows\System32`)
		return dirs
	}
	return []string{
		"/usr/local/sbin",
		"/usr/local/bin",
		"/usr/sbin",
		"/usr/bin",
		"/sbin",
		"/bin",
	}
}

// runtimeNames lists the supported runtimes in preference order.
var runtimeNames = []string{"docker", "podman"}

// runtimeEnvAllowlist is the complete set of parent-process environment
// variables forwarded to a runtime binary. Everything else (cloud
// credentials, API tokens, proxy passwords, ...) is dropped. PATH is always
// replaced with fixedToolPath.
var runtimeEnvAllowlist = []string{
	"HOME",
	"LANG",
	"LC_ALL",
	"DOCKER_HOST",
	"DOCKER_CONTEXT",
	"DOCKER_CONFIG",
	"DOCKER_TLS_VERIFY",
	"DOCKER_CERT_PATH",
	"CONTAINER_HOST",
	"CONTAINER_CONNECTION",
	"CONTAINER_SSHKEY",
	"XDG_RUNTIME_DIR",
	"XDG_CONFIG_HOME",
}

var versionPattern = regexp.MustCompile(`(?i)\bversion\s+([0-9][0-9A-Za-z.+-]*)`)

// Options configures a container runtime Service.
type Options struct {
	// ToolDirs overrides the directories searched for the docker and podman
	// executables. It exists for tests. When empty, the fixed system tool
	// directories are searched. Paths are never taken from PATH.
	ToolDirs []string
	// CommandTimeout bounds each runtime command. Zero means 1800 seconds.
	CommandTimeout time.Duration
	// MaxOutputBytes bounds captured stdout/stderr per command. Zero means
	// 1 MiB. Output beyond the limit is discarded and flagged as truncated.
	MaxOutputBytes int64
	// Root optionally prefixes configuration file paths written by runtime
	// installation/mirror operations. It exists for tests; empty means "/".
	Root string
}

// Service is the container.runtime implementation.
type Service struct {
	toolDirs       []string
	commandTimeout time.Duration
	maxOutputBytes int64
	root           string
}

// runtimeInfo identifies a detected runtime executable.
type runtimeInfo struct {
	name string
	path string
}

// New constructs a Service from opts.
func New(opts Options) *Service {
	dirs := opts.ToolDirs
	if len(dirs) == 0 {
		dirs = defaultToolDirs()
	}
	toolDirs := make([]string, 0, len(dirs))
	seen := make(map[string]bool, len(dirs))
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			continue
		}
		abs = filepath.Clean(abs)
		if seen[abs] {
			continue
		}
		seen[abs] = true
		toolDirs = append(toolDirs, abs)
	}
	timeout := opts.CommandTimeout
	if timeout <= 0 {
		timeout = defaultCommandTimeout
	}
	maxOutput := opts.MaxOutputBytes
	if maxOutput <= 0 {
		maxOutput = defaultMaxOutputBytes
	}
	return &Service{
		toolDirs:       toolDirs,
		commandTimeout: timeout,
		maxOutputBytes: maxOutput,
		root: func() string {
			if opts.Root == "" {
				return ""
			}
			return filepath.Clean(opts.Root)
		}(),
	}
}

// Invoke dispatches one container.runtime operation. Operation names and
// argument keys are strict; unknown operations and arguments are rejected.
// The returned value is always JSON-serializable (maps, slices, strings,
// booleans and numbers).
func (s *Service) Invoke(ctx context.Context, operation string, args map[string]any) (any, *errs.Error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil, contextError(platformName, ctx)
	}
	switch operation {
	case "status":
		return s.opStatus(ctx, args)
	case "list":
		return s.opList(ctx, args)
	case "inspect":
		return s.opInspect(ctx, args)
	case "logs":
		return s.opLogs(ctx, args)
	case "images":
		return s.opImages(ctx, args)
	case "volumes":
		return s.opVolumes(ctx, args)
	case "networks":
		return s.opNetworks(ctx, args)
	case "start":
		return s.opStart(ctx, args)
	case "stop":
		return s.opStop(ctx, args)
	case "restart":
		return s.opRestart(ctx, args)
	case "kill":
		return s.opKill(ctx, args)
	case "remove":
		return s.opRemove(ctx, args)
	case "image_pull":
		return s.opImagePull(ctx, args)
	case "image_upgrade":
		return s.opImageUpgrade(ctx, args)
	case "image_remove":
		return s.opImageRemove(ctx, args)
	case "volume_create":
		return s.opVolumeCreate(ctx, args)
	case "volume_remove":
		return s.opVolumeRemove(ctx, args)
	case "network_create":
		return s.opNetworkCreate(ctx, args)
	case "network_remove":
		return s.opNetworkRemove(ctx, args)
	case "create":
		return s.opCreateOrRun(ctx, "create", args)
	case "run":
		return s.opCreateOrRun(ctx, "run", args)
	case "runtime_install":
		return s.opRuntimeInstall(ctx, args)
	case "runtime_mirrors":
		return s.opRuntimeMirrors(ctx, args)
	case "runtime_pull_proxy_get":
		return s.opRuntimePullProxyGet(ctx, args)
	case "runtime_pull_proxy_set":
		return s.opRuntimePullProxySet(ctx, args)
	default:
		return nil, errs.Invalid("unknown container runtime operation")
	}
}

// executableNames returns candidate file names for a tool on the current OS.
func executableNames(name string) []string {
	if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(name), ".exe") {
		return []string{name + ".exe", name}
	}
	return []string{name}
}

// findExecutable searches the fixed tool directories for an executable regular
// file. It never consults PATH or touches a daemon.
func (s *Service) findExecutable(name string) (string, bool) {
	names := executableNames(name)
	for _, dir := range s.toolDirs {
		for _, n := range names {
			candidate := filepath.Join(dir, n)
			st, err := os.Stat(candidate)
			if err != nil || st.IsDir() {
				continue
			}
			if runtime.GOOS == "windows" || st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 {
				return candidate, true
			}
		}
	}
	return "", false
}

// detectRuntime searches the fixed tool directories for docker, then podman.
// It only checks for an executable regular file; it never touches a daemon.
func (s *Service) detectRuntime() (runtimeInfo, bool) {
	for _, name := range runtimeNames {
		if p, ok := s.findExecutable(name); ok {
			return runtimeInfo{name: name, path: p}, true
		}
	}
	return runtimeInfo{}, false
}

func (s *Service) requireRuntime() (runtimeInfo, *errs.Error) {
	rt, ok := s.detectRuntime()
	if !ok {
		return runtimeInfo{}, unsupportedRuntime()
	}
	return rt, nil
}

func unsupportedRuntime() *errs.Error {
	return &errs.Error{
		Code:     errs.Unsupported,
		Message:  capability + " is not supported: neither docker nor podman was found in the allowed tool directories",
		Platform: platformName,
	}
}

// runtimeEnvironment builds the minimal environment for a runtime command.
func runtimeEnvironment() []string {
	env := []string{"PATH=" + fixedToolPath()}
	keys := runtimeEnvAllowlist
	if runtime.GOOS == "windows" {
		keys = append(append([]string(nil), runtimeEnvAllowlist...),
			"SystemRoot", "SystemDrive", "ProgramFiles", "ProgramFiles(x86)", "ProgramData",
			"USERPROFILE", "APPDATA", "LOCALAPPDATA", "TEMP", "TMP", "USERNAME", "COMPUTERNAME",
			"ProgramW6432", "CommonProgramFiles")
	}
	for _, key := range keys {
		if val, ok := os.LookupEnv(key); ok && val != "" {
			env = append(env, key+"="+val)
		}
	}
	return env
}

// toolWorkDir returns the fixed working directory used for runtime commands.
func toolWorkDir() string {
	if runtime.GOOS == "windows" {
		sysRoot := os.Getenv("SystemRoot")
		if sysRoot == "" {
			sysRoot = `C:\Windows`
		}
		if p := filepath.Join(sysRoot, "Temp"); dirExists(p) {
			return p
		}
		if p := os.TempDir(); dirExists(p) {
			return p
		}
		return ""
	}
	if dirExists("/") {
		return "/"
	}
	return ""
}

func dirExists(p string) bool {
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func contextError(platform string, ctx context.Context) *errs.Error {
	switch ctx.Err() {
	case context.DeadlineExceeded:
		return &errs.Error{
			Code:      errs.TaskTimeout,
			Message:   "container runtime operation timed out",
			Platform:  platform,
			Retryable: true,
		}
	case context.Canceled:
		return &errs.Error{
			Code:     errs.TaskCancelled,
			Message:  "container runtime operation was cancelled",
			Platform: platform,
		}
	}
	return &errs.Error{
		Code:     errs.TaskCancelled,
		Message:  "container runtime operation was cancelled",
		Platform: platform,
	}
}

func timeoutError(platform, operation string) *errs.Error {
	return &errs.Error{
		Code:      errs.TaskTimeout,
		Message:   "container runtime " + operation + " timed out",
		Platform:  platform,
		Retryable: true,
	}
}

func cancelledError(platform, operation string) *errs.Error {
	return &errs.Error{
		Code:     errs.TaskCancelled,
		Message:  "container runtime " + operation + " was cancelled",
		Platform: platform,
	}
}

func containsAny(s string, markers []string) bool {
	for _, marker := range markers {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}
