package containers

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

// waitDelay bounds how long os/exec waits for I/O pipes to close after the
// runtime process has been killed. It prevents a timed-out command whose
// children inherited stdout/stderr from hanging the caller indefinitely.
const waitDelay = 2 * time.Second

// outputBudget is a shared byte budget for the streams of one command so
// MaxOutputBytes bounds the total captured output, not each stream separately.
type outputBudget struct {
	mu        sync.Mutex
	remaining int64
}

func (b *outputBudget) take(n int64) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.remaining <= 0 || n <= 0 {
		return 0
	}
	if n > b.remaining {
		taken := b.remaining
		b.remaining = 0
		return taken
	}
	b.remaining -= n
	return n
}

// boundedBuffer keeps at most the bytes granted by its shared budget and
// records whether more were written. It is safe for concurrent use so logs
// can merge stdout and stderr.
type boundedBuffer struct {
	mu        sync.Mutex
	budget    *outputBudget
	buf       []byte
	truncated bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	allowed := b.budget.take(int64(len(p)))
	if allowed < int64(len(p)) {
		b.truncated = true
	}
	if allowed > 0 {
		b.buf = append(b.buf, p[:allowed]...)
	}
	return len(p), nil
}

func (b *boundedBuffer) snapshot() ([]byte, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf...), b.truncated
}

// commandResult is the bounded outcome of one runtime invocation. It never
// contains raw output in an error path; callers parse stdout into structured
// values only when the command succeeded.
type commandResult struct {
	stdout          []byte
	stderr          []byte
	stdoutTruncated bool
	stderrTruncated bool
	exitCode        int
}

// execute runs the runtime binary with explicit argv, a minimal environment,
// a fixed working directory, a timeout and bounded output. It never uses a
// shell. A non-zero exit becomes a structured errs.Error whose message is
// derived only from classification markers, never from raw stderr.
func (s *Service) execute(ctx context.Context, rt runtimeInfo, operation string, timeout time.Duration, argv []string, merge bool) (commandResult, *errs.Error) {
	return s.executeEnv(ctx, rt, operation, timeout, runtimeEnvironment(), argv, merge)
}

// executeEnv is execute with an explicit environment. It is used by runtime
// installation helpers which need extra variables such as DEBIAN_FRONTEND.
func (s *Service) executeEnv(ctx context.Context, rt runtimeInfo, operation string, timeout time.Duration, env []string, argv []string, merge bool) (commandResult, *errs.Error) {
	if timeout <= 0 {
		timeout = s.commandTimeout
	}
	if env == nil {
		env = runtimeEnvironment()
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, rt.path, argv...)
	cmd.Env = env
	cmd.Dir = toolWorkDir()
	cmd.Stdin = nil
	cmd.WaitDelay = waitDelay

	var res commandResult
	var err error
	if merge {
		shared := &boundedBuffer{budget: &outputBudget{remaining: s.maxOutputBytes}}
		cmd.Stdout = shared
		cmd.Stderr = shared
		err = cmd.Run()
		res.stdout, res.stdoutTruncated = shared.snapshot()
	} else {
		budget := &outputBudget{remaining: s.maxOutputBytes}
		stdout := &boundedBuffer{budget: budget}
		stderr := &boundedBuffer{budget: budget}
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		err = cmd.Run()
		res.stdout, res.stdoutTruncated = stdout.snapshot()
		res.stderr, res.stderrTruncated = stderr.snapshot()
	}

	if err == nil {
		return res, nil
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return res, timeoutError(rt.name, operation)
	}
	if errors.Is(runCtx.Err(), context.Canceled) || ctx.Err() != nil {
		return res, cancelledError(rt.name, operation)
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		res.exitCode = exitErr.ExitCode()
		output := res.stderr
		if merge {
			output = res.stdout
		}
		return res, mapFailure(rt, operation, res.exitCode, output)
	}
	if errors.Is(err, os.ErrPermission) {
		return res, &errs.Error{
			Code:     errs.OSOperationFailed,
			Message:  "container runtime " + operation + " failed: permission was denied",
			Platform: rt.name,
		}
	}
	return res, &errs.Error{
		Code:     errs.OSOperationFailed,
		Message:  "container runtime " + operation + " failed: command could not be executed",
		Platform: rt.name,
	}
}

// mapFailure classifies a runtime stderr into a stable error without copying
// any of its text into the message. Only fixed, non-sensitive marker phrases
// and the process exit code are used.
func mapFailure(rt runtimeInfo, operation string, exitCode int, output []byte) *errs.Error {
	lower := strings.ToLower(string(output))
	code := errs.OSOperationFailed
	reason := "command failed"
	retryable := false

	daemonMarkers := []string{
		"cannot connect to the docker daemon",
		"is the docker daemon running",
		"error during connect",
		"cannot connect to podman",
		"unable to connect to podman",
		"cannot connect to the container runtime",
		"connection refused",
		"dial unix",
		"docker daemon is not running",
		"podman socket",
	}
	permissionMarkers := []string{
		"permission denied",
		"operation not permitted",
	}
	authMarkers := []string{
		"unauthorized",
		"authentication required",
		"requested access to the resource is denied",
		"access denied",
		"docker login",
		"podman login",
		"login required",
		"credentials",
	}
	notFoundMarkers := []string{
		"no such container",
		"no such image",
		"no such volume",
		"no such network",
		"no such object",
		"no such",
		"not found",
		"manifest unknown",
		"repository does not exist",
		"does not exist",
		"unable to find image",
		"image not known",
	}
	conflictMarkers := []string{
		"conflict",
		"already exists",
		"already in use",
		"is already running",
		"is not running",
		"container state is not running",
		"cannot remove",
		"has active endpoints",
		"volume is in use",
		"in use",
		"name is already in use",
	}
	invalidMarkers := []string{
		"invalid",
		"unknown flag",
		"unknown shorthand flag",
		"flag needs an argument",
		"bad parameter",
		"requires at least",
		"requires exactly",
		"no port specified",
		"invalid reference format",
		"unable to parse",
		"cannot parse",
	}

	switch {
	case containsAny(lower, daemonMarkers):
		reason = "runtime daemon is unavailable"
		retryable = true
	case containsAny(lower, notFoundMarkers):
		code = errs.NotFound
		reason = "resource was not found"
	case containsAny(lower, permissionMarkers):
		reason = "permission was denied"
	case containsAny(lower, authMarkers):
		reason = "authentication failed"
	case containsAny(lower, conflictMarkers):
		code = errs.Conflict
		reason = "operation conflicts with the current state"
	case containsAny(lower, invalidMarkers):
		code = errs.InvalidArgument
		reason = "request was rejected as invalid"
	}

	return &errs.Error{
		Code:       code,
		Message:    "container runtime " + operation + " failed: " + reason,
		Platform:   rt.name,
		NativeCode: exitCode,
		Retryable:  retryable,
	}
}
