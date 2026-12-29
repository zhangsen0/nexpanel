//go:build windows

package windows

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

const (
	defaultCommandTimeout  = 15 * time.Second
	installTimeout         = 10 * time.Minute
	defaultRollbackTimeout = 2 * time.Minute
	maxCommandOutput       = 256 * 1024
	maxReadLength          = 4 * 1024 * 1024
)

// commandResult is the bounded output of an allowlisted external command.
type commandResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
	TimedOut bool
	Canceled bool
}

type boundedBuffer struct {
	buf       []byte
	limit     int
	truncated bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if len(b.buf) >= b.limit {
		b.truncated = true
		return len(p), nil
	}
	remaining := b.limit - len(b.buf)
	if len(p) > remaining {
		b.buf = append(b.buf, p[:remaining]...)
		b.truncated = true
		return len(p), nil
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func defaultToolDirs() []string {
	seen := map[string]bool{}
	dirs := make([]string, 0, 8)
	add := func(dir string) {
		if dir == "" || !filepath.IsAbs(dir) {
			return
		}
		dir = filepath.Clean(dir)
		if !seen[dir] {
			seen[dir] = true
			dirs = append(dirs, dir)
		}
	}
	systemRoot := os.Getenv("SystemRoot")
	if systemRoot == "" {
		systemRoot = `C:\Windows`
	}
	add(filepath.Join(systemRoot, "System32"))
	add(systemRoot)
	programData := os.Getenv("ProgramData")
	if programData == "" {
		programData = `C:\ProgramData`
	}
	add(filepath.Join(programData, "chocolatey", "bin"))
	add(filepath.Join(programData, "scoop", "shims"))
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		add(filepath.Join(local, "Microsoft", "WindowsApps"))
	}
	if profile := os.Getenv("USERPROFILE"); profile != "" {
		add(filepath.Join(profile, "scoop", "shims"))
	}
	return dirs
}

// lookTool resolves an internal, allowlisted tool name in the configured tool
// directories. Tool names are internal constants and never contain directory
// separators.
func (a *Adapter) lookTool(name string) (string, bool) {
	if name == "" || strings.ContainsAny(name, `/\`) {
		return "", false
	}
	for _, dir := range a.toolDirs {
		candidate := filepath.Join(dir, name)
		st, err := os.Stat(candidate)
		if err == nil && !st.IsDir() {
			return candidate, true
		}
	}
	return "", false
}

// minimalEnvironment builds the whitelisted child environment. Secrets in the
// service environment (tokens, plugin configuration, API keys) are never
// inherited.
func minimalEnvironment(toolDirs []string) []string {
	env := []string{
		"PATH=" + strings.Join(toolDirs, ";"),
		"PATHEXT=.COM;.EXE;.BAT;.CMD",
	}
	for _, key := range []string{
		"SystemRoot", "windir", "SystemDrive", "TEMP", "TMP",
		"LOCALAPPDATA", "APPDATA", "USERPROFILE", "USERNAME", "USERDOMAIN",
		"ProgramData", "ProgramFiles", "ProgramFiles(x86)",
		"CommonProgramFiles", "CommonProgramFiles(x86)",
		"NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE", "OS",
	} {
		if val, ok := os.LookupEnv(key); ok && val != "" {
			env = append(env, key+"="+val)
		}
	}
	return env
}

// runCommand executes an allowlisted tool with explicit argv, a minimal
// environment, a timeout and bounded output. It never uses a shell and never
// returns raw output through the stable error contract.
func (a *Adapter) runCommand(ctx context.Context, capability, tool string, args []string, timeout time.Duration) (commandResult, *errs.Error) {
	path, ok := a.lookTool(tool)
	if !ok {
		return commandResult{}, contract.Unsupported(platformName, capability, tool+" was not found")
	}
	if timeout <= 0 {
		timeout = a.commandTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, path, args...)
	cmd.Env = minimalEnvironment(a.toolDirs)
	if a.workDir != "" {
		cmd.Dir = a.workDir
	}
	cmd.WaitDelay = 5 * time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	stdout := &boundedBuffer{limit: maxCommandOutput}
	stderr := &boundedBuffer{limit: maxCommandOutput}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	err := cmd.Run()
	res := commandResult{Stdout: stdout.buf, Stderr: stderr.buf}

	if runCtx.Err() == context.DeadlineExceeded {
		res.TimedOut = true
		e := errs.New(errs.TaskTimeout, tool+" timed out")
		e.Platform = platformName
		e.Retryable = true
		return res, e
	}
	if ctx.Err() != nil || runCtx.Err() == context.Canceled {
		res.Canceled = true
		e := errs.New(errs.TaskCancelled, tool+" was cancelled")
		e.Platform = platformName
		return res, e
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
			return res, contract.Failed(platformName, capability, res.ExitCode)
		}
		return res, contract.Failed(platformName, capability, "exec_error")
	}
	return res, nil
}

func (a *Adapter) requireAdmin(capability string) *errs.Error {
	if a.isAdmin() {
		return nil
	}
	e := errs.New(errs.PermissionDenied, "administrator privileges are required")
	e.Platform = platformName
	return e
}

func isNativeExit(e *errs.Error, code int) bool {
	if e == nil {
		return false
	}
	switch v := e.NativeCode.(type) {
	case int:
		return v == code
	case int32:
		return int(v) == code
	case int64:
		return int(v) == code
	}
	return false
}
