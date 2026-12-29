package containers

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

func TestFailureMappingNeverLeaksOutput(t *testing.T) {
	cases := []struct {
		name       string
		stderr     string
		exitCode   int
		code       string
		retryable  bool
		reasonPart string
	}{
		{
			name:       "not found",
			stderr:     "Error: No such object: foo SECRET_TOKEN",
			exitCode:   1,
			code:       errs.NotFound,
			reasonPart: "not found",
		},
		{
			name:       "missing image",
			stderr:     "Error response from daemon: pull access denied for secret/image, repository does not exist or may require 'docker login' SECRET_TOKEN",
			exitCode:   1,
			code:       errs.NotFound,
			reasonPart: "not found",
		},
		{
			name:       "conflict",
			stderr:     "Error response from daemon: Conflict. The container name is already in use SECRET_TOKEN",
			exitCode:   1,
			code:       errs.Conflict,
			reasonPart: "conflicts",
		},
		{
			name:       "invalid",
			stderr:     "Error response from daemon: invalid reference format SECRET_TOKEN",
			exitCode:   1,
			code:       errs.InvalidArgument,
			reasonPart: "invalid",
		},
		{
			name:       "daemon unavailable",
			stderr:     "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running? SECRET_TOKEN",
			exitCode:   1,
			code:       errs.OSOperationFailed,
			retryable:  true,
			reasonPart: "daemon is unavailable",
		},
		{
			name:       "permission denied",
			stderr:     "permission denied while trying to connect to the Docker daemon socket SECRET_TOKEN",
			exitCode:   1,
			code:       errs.OSOperationFailed,
			reasonPart: "permission",
		},
		{
			name:       "auth failure",
			stderr:     "unauthorized: authentication required SECRET_TOKEN",
			exitCode:   1,
			code:       errs.OSOperationFailed,
			reasonPart: "authentication",
		},
		{
			name:       "unclassified with custom exit",
			stderr:     "some weird failure SECRET_TOKEN",
			exitCode:   42,
			code:       errs.OSOperationFailed,
			reasonPart: "command failed",
		},
		{
			name:       "empty stderr",
			stderr:     "",
			exitCode:   1,
			code:       errs.OSOperationFailed,
			reasonPart: "command failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			script := "printf '%s' " + shellQuote(tc.stderr) + " >&2\n" +
				"exit " + strconv.Itoa(tc.exitCode) + "\n"
			svc, _, _ := fakeService(t, "docker", script, Options{})
			_, err := svc.Invoke(testCtx, "list", nil)
			wantCode(t, err, tc.code)
			if err.Retryable != tc.retryable {
				t.Fatalf("Retryable = %v, want %v", err.Retryable, tc.retryable)
			}
			if err.Platform != "docker" {
				t.Fatalf("Platform = %q, want docker", err.Platform)
			}
			if native, ok := err.NativeCode.(int); !ok || native != tc.exitCode {
				t.Fatalf("NativeCode = %#v, want %d", err.NativeCode, tc.exitCode)
			}
			if !strings.Contains(err.Message, tc.reasonPart) {
				t.Fatalf("message = %q, want substring %q", err.Message, tc.reasonPart)
			}
			if strings.Contains(err.Message, "SECRET_TOKEN") || strings.Contains(err.Message, "unix://") {
				t.Fatalf("error leaked raw stderr: %q", err.Message)
			}
		})
	}
}

func TestJSONOutputTruncationFails(t *testing.T) {
	longID := strings.Repeat("a", 200)
	svc, _, _ := fakeService(t, "docker",
		"printf '%s\\n' '{\"ID\":\""+longID+"\"}'\n", Options{MaxOutputBytes: 32})
	_, err := svc.Invoke(testCtx, "list", nil)
	wantCode(t, err, errs.OSOperationFailed)
	if !strings.Contains(err.Message, "exceeded") {
		t.Fatalf("message = %q, want output-limit reason", err.Message)
	}
	if strings.Contains(err.Message, longID) {
		t.Fatalf("error leaked raw output: %q", err.Message)
	}
}

func TestLogsTruncation(t *testing.T) {
	svc, _, _ := fakeService(t, "docker", `
printf 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\n'
printf 'BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB\n' >&2
`, Options{MaxOutputBytes: 16})
	res := wantMap(t, invokeOK(t, svc, "logs", map[string]any{"id": "web"}))
	logs, _ := res["logs"].(string)
	if res["truncated"] != true {
		t.Fatalf("truncated = %v, want true", res["truncated"])
	}
	if len(logs) > 16 {
		t.Fatalf("logs length = %d, want <= 16", len(logs))
	}
}

func TestStatusVersionTruncationFails(t *testing.T) {
	svc, _, _ := fakeService(t, "docker",
		"printf 'Docker version 27.1.1, build abc\\n'\n", Options{MaxOutputBytes: 8})
	_, err := svc.Invoke(testCtx, "status", nil)
	wantCode(t, err, errs.OSOperationFailed)
	if !strings.Contains(err.Message, "exceeded") {
		t.Fatalf("message = %q", err.Message)
	}
}

func TestMutationOutputIsIgnoredEvenWhenTruncated(t *testing.T) {
	svc, _, _ := fakeService(t, "docker",
		"printf 'oops this is not JSON and is long %0200d\\n' 0\n", Options{MaxOutputBytes: 8})
	res := wantMap(t, invokeOK(t, svc, "start", map[string]any{"id": "web"}))
	if res["success"] != true {
		t.Fatalf("start result = %#v", res)
	}
}

func TestCommandTimeout(t *testing.T) {
	svc, _, _ := fakeService(t, "docker", "exec sleep 5\n", Options{CommandTimeout: 50 * time.Millisecond})
	start := time.Now()
	_, err := svc.Invoke(testCtx, "list", nil)
	elapsed := time.Since(start)
	wantCode(t, err, errs.TaskTimeout)
	if !err.Retryable || err.Platform != "docker" {
		t.Fatalf("timeout error = %#v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("timeout took %s, want < 2s", elapsed)
	}
}

func TestKillTimeoutIsAppliedAsClientDeadline(t *testing.T) {
	svc, _, _ := fakeService(t, "docker", "exec sleep 5\n", Options{})
	start := time.Now()
	_, err := svc.Invoke(testCtx, "kill", map[string]any{"id": "web", "timeout": 1})
	elapsed := time.Since(start)
	wantCode(t, err, errs.TaskTimeout)
	if elapsed < 500*time.Millisecond || elapsed > 3*time.Second {
		t.Fatalf("kill timeout elapsed %s, want about 1s", elapsed)
	}
}

func TestParentContextCancellation(t *testing.T) {
	svc, _, _ := fakeService(t, "docker", "exec sleep 5\n", Options{})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := svc.Invoke(ctx, "list", nil)
	wantCode(t, err, errs.TaskCancelled)

	ctx, cancel = context.WithCancel(context.Background())
	timer := time.AfterFunc(50*time.Millisecond, cancel)
	defer timer.Stop()
	start := time.Now()
	_, err = svc.Invoke(ctx, "list", nil)
	elapsed := time.Since(start)
	wantCode(t, err, errs.TaskCancelled)
	if elapsed > 2*time.Second {
		t.Fatalf("cancellation took %s, want < 2s", elapsed)
	}
}

func TestParentDeadlineIsTimeout(t *testing.T) {
	svc, _, _ := fakeService(t, "docker", "exec sleep 5\n", Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := svc.Invoke(ctx, "list", nil)
	wantCode(t, err, errs.TaskTimeout)
}
