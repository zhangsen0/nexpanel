//go:build linux

package linux

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

const (
	defaultToolPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
)

// commandResult is the bounded output of an allowlisted external command.
type commandResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
	TimedOut bool
	Canceled bool
}

// lookTool resolves an allowlisted tool name in the configured tool dirs.
// Tool names are internal constants; they must not contain path separators.
func (a *Adapter) lookTool(name string) (string, bool) {
	if name == "" || strings.ContainsRune(name, '/') || strings.ContainsRune(name, '\\') {
		return "", false
	}
	for _, dir := range a.toolDirs {
		candidate := filepath.Join(dir, name)
		st, err := os.Stat(candidate)
		if err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return candidate, true
		}
	}
	return "", false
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

// runCommand executes an allowlisted tool with explicit argv, a minimal
// environment, a timeout and bounded output. It never uses a shell. The
// returned error carries the native exit code but never the raw command
// output, which must be parsed by the caller into structured data.
func (a *Adapter) runCommand(ctx context.Context, capability, tool string, args []string, timeout time.Duration) (commandResult, *errs.Error) {
	return a.runCommandWithStdin(ctx, capability, tool, args, nil, timeout)
}

// runCommandWithStdin is runCommand with an optional bounded stdin payload.
// It is used for chpasswd so passwords never appear in argv. The payload is
// not included in errors or logs by this package.
func (a *Adapter) runCommandWithStdin(ctx context.Context, capability, tool string, args []string, stdin []byte, timeout time.Duration) (commandResult, *errs.Error) {
	path, ok := a.lookTool(tool)
	if !ok {
		return commandResult{}, contract.Unsupported(platformName, capability, tool+" binary not found")
	}
	if timeout <= 0 {
		timeout = a.commandTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, path, args...)
	cmd.Env = minimalEnvironment()
	cmd.Dir = a.workDir
	stdout := &boundedBuffer{limit: maxCommandOutput}
	stderr := &boundedBuffer{limit: maxCommandOutput}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}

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
			e := contract.Failed(platformName, capability, res.ExitCode)
			return res, e
		}
		e := contract.Failed(platformName, capability, "exec_error")
		return res, e
	}
	return res, nil
}

// minimalEnvironment returns the whitelisted environment for external tools.
func minimalEnvironment() []string {
	env := []string{"PATH=" + defaultToolPath}
	for _, key := range []string{"LANG", "LC_ALL", "TERM"} {
		if val, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+val)
		}
	}
	return env
}

// ctxError converts a context cancellation into a stable error.
func (a *Adapter) ctxError(capability string, err error) *errs.Error {
	if errors.Is(err, context.DeadlineExceeded) {
		e := errs.New(errs.TaskTimeout, capability+" timed out")
		e.Platform = platformName
		e.Retryable = true
		return e
	}
	e := errs.New(errs.TaskCancelled, capability+" was cancelled")
	e.Platform = platformName
	return e
}
