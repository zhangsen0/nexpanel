package containers

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

// shellQuote quotes a path for use in the fake runtime scripts. Only tests
// create shell scripts; production code never invokes a shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func writeFake(t *testing.T, dir, name, script string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	content := "#!/bin/sh\n" + script
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("write fake %s: %v", name, err)
	}
	return path
}

// fakeService creates a temp tool directory containing one fake runtime. The
// script may use {{LOG}} to reference the argv log file, which is replaced
// with a quoted path after the temp directory exists.
func fakeService(t *testing.T, name, script string, opts Options) (*Service, string, string) {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "argv.log")
	body := strings.ReplaceAll(script, "{{LOG}}", shellQuote(logPath))
	toolPath := writeFake(t, dir, name, body)
	opts.ToolDirs = []string{dir}
	if opts.CommandTimeout == 0 {
		opts.CommandTimeout = 5 * time.Second
	}
	return New(opts), logPath, toolPath
}

func readArgv(t *testing.T, logPath string) []string {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read argv log: %v", err)
	}
	if len(data) == 0 {
		return nil
	}
	text := strings.TrimSuffix(string(data), "\n")
	return strings.Split(text, "\n")
}

func assertLogAbsent(t *testing.T, logPath string) {
	t.Helper()
	if _, err := os.Stat(logPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("runtime was invoked despite validation failure (stat err=%v)", err)
	}
}

func mustOK(t *testing.T, v any, err *errs.Error) any {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return v
}

func invokeOK(t *testing.T, svc *Service, operation string, args map[string]any) any {
	t.Helper()
	v, err := svc.Invoke(testCtx, operation, args)
	if err != nil {
		t.Fatalf("%s: unexpected error: %v", operation, err)
	}
	return v
}

func wantMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("result is %T, want map[string]any", v)
	}
	return m
}

func wantCode(t *testing.T, err *errs.Error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error code %s, got nil", code)
	}
	if err.Code != code {
		t.Fatalf("error code = %s (%s), want %s", err.Code, err.Message, code)
	}
}

func wantArgv(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("argv = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("argv = %#v, want %#v", got, want)
		}
	}
}

var testCtx = context.Background()

const cidLogScript = `prev=""
cid=""
for a in "$@"; do
  if [ "$prev" = "--cidfile" ]; then cid="$a"; fi
  prev="$a"
done
printf '%s\n' "$@" > {{LOG}}
if [ -n "$cid" ]; then printf '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n' > "$cid"; fi
exit 0`
