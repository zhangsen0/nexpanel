package containers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

const fakeContainerID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// splitCIDFile replaces the generated --cidfile path with a placeholder so
// argv comparisons stay deterministic.
func splitCIDFile(t *testing.T, argv []string) ([]string, string) {
	t.Helper()
	out := append([]string(nil), argv...)
	idx := -1
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == "--cidfile" {
			idx = i + 1
			break
		}
	}
	if idx < 0 || idx+1 > len(argv) || argv[idx] == "" {
		t.Fatalf("argv has no usable --cidfile: %#v", argv)
	}
	cidPath := argv[idx]
	if !filepath.IsAbs(cidPath) {
		t.Fatalf("cidfile path is not absolute: %q", cidPath)
	}
	out[idx] = "<CIDFILE>"
	return out, cidPath
}

func noPullPrefixOptions(t *testing.T) Options {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "etc/nexpanel")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "container-pull-proxy.json"), []byte(`{"prefix":"","allow_direct_fallback":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return Options{Root: root}
}

func TestCreateMinimal(t *testing.T) {
	svc, logPath, _ := fakeService(t, "docker", cidLogScript, noPullPrefixOptions(t))
	res := wantMap(t, invokeOK(t, svc, "create", map[string]any{"image": "alpine:3.20"}))
	if res["id"] != fakeContainerID || res["runtime"] != "docker" {
		t.Fatalf("create result = %#v", res)
	}
	if _, ok := res["name"]; ok {
		t.Fatalf("name should be omitted when caller did not provide one: %#v", res)
	}
	got, cidPath := splitCIDFile(t, readArgv(t, logPath))
	wantArgv(t, got, []string{"create", "--cidfile", "<CIDFILE>", "--", "alpine:3.20"})
	if _, err := os.Stat(cidPath); !os.IsNotExist(err) {
		t.Fatalf("temporary cidfile was not cleaned up: %q (err=%v)", cidPath, err)
	}
}

func TestRunMinimalIsDetached(t *testing.T) {
	svc, logPath, _ := fakeService(t, "docker", cidLogScript, noPullPrefixOptions(t))
	res := wantMap(t, invokeOK(t, svc, "run", map[string]any{"image": "alpine:3.20"}))
	if res["id"] != fakeContainerID {
		t.Fatalf("run result = %#v", res)
	}
	got, cidPath := splitCIDFile(t, readArgv(t, logPath))
	wantArgv(t, got, []string{"run", "-d", "--cidfile", "<CIDFILE>", "--", "alpine:3.20"})
	if _, err := os.Stat(cidPath); !os.IsNotExist(err) {
		t.Fatalf("temporary cidfile was not cleaned up")
	}
}

func TestRunFullSpecArgv(t *testing.T) {
	svc, logPath, _ := fakeService(t, "docker", cidLogScript, Options{})
	args := map[string]any{
		"image":   "registry.example.com:5000/ns/app:v1",
		"name":    "demo",
		"command": []any{"sh", "-c", "echo hi"},
		"env":     map[string]any{"ZED": "last", "ALPHA": "first"},
		"ports": []any{
			map[string]any{"host": float64(8080), "container": float64(80), "protocol": "tcp"},
			map[string]any{"host": 5353, "container": 53, "protocol": "udp"},
			map[string]any{"host": 9000, "container": 9000},
		},
		"volumes": []any{
			map[string]any{"source": "/host/data", "target": "/data", "read_only": true},
			map[string]any{"source": "myvol", "target": "/var/lib/app"},
		},
		"labels":          map[string]any{"z.label": "z", "a.label": "a"},
		"network":         "mynet",
		"restart":         "on-failure:3",
		"privileged":      true,
		"memory_limit_mb": 256,
		"cpus":            1.5,
		"hostname":        "demo-host",
		"user":            "1000:1000",
		"working_dir":     "/app",
	}
	res := wantMap(t, invokeOK(t, svc, "run", args))
	if res["id"] != fakeContainerID || res["name"] != "demo" || res["runtime"] != "docker" {
		t.Fatalf("run result = %#v", res)
	}
	got, _ := splitCIDFile(t, readArgv(t, logPath))
	want := []string{
		"run", "-d",
		"--name", "demo",
		"--cidfile", "<CIDFILE>",
		"--env", "ALPHA=first",
		"--env", "ZED=last",
		"--publish", "8080:80/tcp",
		"--publish", "5353:53/udp",
		"--publish", "9000:9000/tcp",
		"--volume", "/host/data:/data:ro",
		"--volume", "myvol:/var/lib/app",
		"--label", "a.label=a",
		"--label", "z.label=z",
		"--network", "mynet",
		"--restart", "on-failure:3",
		"--privileged",
		"--memory", "256m",
		"--cpus", "1.5",
		"--hostname", "demo-host",
		"--user", "1000:1000",
		"--workdir", "/app",
		"--", "registry.example.com:5000/ns/app:v1",
		"sh", "-c", "echo hi",
	}
	wantArgv(t, got, want)
}

func TestCreateSeparatesCommandArgsAfterTerminator(t *testing.T) {
	svc, logPath, _ := fakeService(t, "docker", cidLogScript, noPullPrefixOptions(t))
	_, err := svc.Invoke(testCtx, "create", map[string]any{
		"image":   "alpine:3.20",
		"command": []any{"-c", "echo hi"},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	got, _ := splitCIDFile(t, readArgv(t, logPath))
	wantArgv(t, got, []string{"create", "--cidfile", "<CIDFILE>", "--", "alpine:3.20", "-c", "echo hi"})
}

func TestCreateRunValidation(t *testing.T) {
	svc, logPath, _ := fakeService(t, "docker", cidLogScript, Options{})
	// withImage returns a fresh valid spec so each case mutates only its field.
	withImage := func() map[string]any {
		return map[string]any{"image": "alpine:3.20"}
	}
	cases := []struct {
		name string
		args map[string]any
	}{
		{"missing image", map[string]any{}},
		{"empty image", map[string]any{"image": ""}},
		{"image leading dash", map[string]any{"image": "-alpine"}},
		{"image whitespace", map[string]any{"image": "alpine 3.20"}},
		{"image control", map[string]any{"image": "alpine\n"}},
		{"image shell chars", map[string]any{"image": "alpine;rm"}},
		{"image double slash", map[string]any{"image": "registry//alpine"}},
		{"image trailing slash", map[string]any{"image": "alpine/"}},
		{"name leading dash", map[string]any{"image": "alpine", "name": "-bad"}},
		{"name control", map[string]any{"image": "alpine", "name": "bad\nname"}},
		{"name empty", map[string]any{"image": "alpine", "name": ""}},
		{"name slash", map[string]any{"image": "alpine", "name": "bad/name"}},
		{"command wrong type", map[string]any{"image": "alpine", "command": "echo hi"}},
		{"command control", map[string]any{"image": "alpine", "command": []any{"echo", "line\nbreak"}}},
		{"command non-string", map[string]any{"image": "alpine", "command": []any{1}}},
		{"env invalid key", map[string]any{"image": "alpine", "env": map[string]any{"1BAD": "x"}}},
		{"env dash key", map[string]any{"image": "alpine", "env": map[string]any{"-BAD": "x"}}},
		{"env newline value", map[string]any{"image": "alpine", "env": map[string]any{"A": "line\nbreak"}}},
		{"env non-string", map[string]any{"image": "alpine", "env": map[string]any{"A": 1}}},
		{"env wrong type", map[string]any{"image": "alpine", "env": []any{}}},
		{"port host zero", map[string]any{"image": "alpine", "ports": []any{map[string]any{"host": 0, "container": 80}}}},
		{"port host too big", map[string]any{"image": "alpine", "ports": []any{map[string]any{"host": 65536, "container": 80}}}},
		{"port container zero", map[string]any{"image": "alpine", "ports": []any{map[string]any{"host": 8080, "container": 0}}}},
		{"port container too big", map[string]any{"image": "alpine", "ports": []any{map[string]any{"host": 8080, "container": 65536}}}},
		{"port protocol", map[string]any{"image": "alpine", "ports": []any{map[string]any{"host": 8080, "container": 80, "protocol": "sctp"}}}},
		{"port protocol case", map[string]any{"image": "alpine", "ports": []any{map[string]any{"host": 8080, "container": 80, "protocol": "TCP"}}}},
		{"port missing host", map[string]any{"image": "alpine", "ports": []any{map[string]any{"container": 80}}}},
		{"port missing container", map[string]any{"image": "alpine", "ports": []any{map[string]any{"host": 8080}}}},
		{"ports string", map[string]any{"image": "alpine", "ports": "8080:80"}},
		{"port not object", map[string]any{"image": "alpine", "ports": []any{"8080:80"}}},
		{"port host string", map[string]any{"image": "alpine", "ports": []any{map[string]any{"host": "8080", "container": 80}}}},
		{"port unknown field", map[string]any{"image": "alpine", "ports": []any{map[string]any{"host": 8080, "container": 80, "extra": 1}}}},
		{"volume source leading dash", map[string]any{"image": "alpine", "volumes": []any{map[string]any{"source": "-bad", "target": "/data"}}}},
		{"volume source colon", map[string]any{"image": "alpine", "volumes": []any{map[string]any{"source": "/host:/x", "target": "/data"}}}},
		{"volume source dotdot", map[string]any{"image": "alpine", "volumes": []any{map[string]any{"source": "/host/../etc", "target": "/data"}}}},
		{"volume target relative", map[string]any{"image": "alpine", "volumes": []any{map[string]any{"source": "/host", "target": "relative"}}}},
		{"volume target root", map[string]any{"image": "alpine", "volumes": []any{map[string]any{"source": "/host", "target": "/"}}}},
		{"volume target dotdot", map[string]any{"image": "alpine", "volumes": []any{map[string]any{"source": "/host", "target": "/data/../etc"}}}},
		{"volume read_only type", map[string]any{"image": "alpine", "volumes": []any{map[string]any{"source": "/host", "target": "/data", "read_only": "yes"}}}},
		{"volume missing target", map[string]any{"image": "alpine", "volumes": []any{map[string]any{"source": "/host"}}}},
		{"volumes string", map[string]any{"image": "alpine", "volumes": "bad"}},
		{"label key leading dash", map[string]any{"image": "alpine", "labels": map[string]any{"-bad": "x"}}},
		{"label value newline", map[string]any{"image": "alpine", "labels": map[string]any{"ok": "line\nbreak"}}},
		{"label non-string", map[string]any{"image": "alpine", "labels": map[string]any{"ok": 1}}},
		{"network leading dash", map[string]any{"image": "alpine", "network": "-bad"}},
		{"network slash", map[string]any{"image": "alpine", "network": "bad/net"}},
		{"restart unsupported", map[string]any{"image": "alpine", "restart": "sometimes"}},
		{"restart leading dash", map[string]any{"image": "alpine", "restart": "-always"}},
		{"restart retries zero", map[string]any{"image": "alpine", "restart": "on-failure:0"}},
		{"privileged type", map[string]any{"image": "alpine", "privileged": "true"}},
		{"memory zero", map[string]any{"image": "alpine", "memory_limit_mb": 0}},
		{"memory negative", map[string]any{"image": "alpine", "memory_limit_mb": -5}},
		{"memory float", map[string]any{"image": "alpine", "memory_limit_mb": 1.5}},
		{"memory string", map[string]any{"image": "alpine", "memory_limit_mb": "256"}},
		{"cpus zero", map[string]any{"image": "alpine", "cpus": 0}},
		{"cpus negative", map[string]any{"image": "alpine", "cpus": -1.0}},
		{"cpus string", map[string]any{"image": "alpine", "cpus": "1.5"}},
		{"cpus too large", map[string]any{"image": "alpine", "cpus": 5000}},
		{"hostname leading dash", map[string]any{"image": "alpine", "hostname": "-bad"}},
		{"hostname space", map[string]any{"image": "alpine", "hostname": "bad host"}},
		{"hostname empty", map[string]any{"image": "alpine", "hostname": ""}},
		{"user leading dash", map[string]any{"image": "alpine", "user": "-1000"}},
		{"user too many parts", map[string]any{"image": "alpine", "user": "a:b:c"}},
		{"user empty", map[string]any{"image": "alpine", "user": ""}},
		{"working dir leading dash", map[string]any{"image": "alpine", "working_dir": "-app"}},
		{"working dir control", map[string]any{"image": "alpine", "working_dir": "line\nbreak"}},
		{"working dir empty", map[string]any{"image": "alpine", "working_dir": ""}},
		{"unknown field", map[string]any{"image": "alpine", "unknown": true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, op := range []string{"create", "run"} {
				_, err := svc.Invoke(testCtx, op, tc.args)
				wantCode(t, err, errs.InvalidArgument)
			}
		})
	}
	assertLogAbsent(t, logPath)

	// Spot-check that a valid base spec built by the helper is accepted.
	svc2, _, _ := fakeService(t, "docker", cidLogScript, Options{})
	invokeOK(t, svc2, "create", withImage())
}

func TestCreateRunCIDFileFailures(t *testing.T) {
	findCID := `prev=""
cid=""
for a in "$@"; do
  if [ "$prev" = "--cidfile" ]; then cid="$a"; fi
  prev="$a"
done
`
	cases := []struct {
		name       string
		script     string
		code       string
		messageSub string
	}{
		{
			name:       "missing cidfile",
			script:     findCID + "printf '%s\\n' \"$@\" > {{LOG}}\nexit 0\n",
			code:       errs.OSOperationFailed,
			messageSub: "did not provide a container id",
		},
		{
			name:       "invalid cidfile content",
			script:     findCID + "printf '%s\\n' \"$@\" > {{LOG}}\nprintf 'bad id with spaces\\n' > \"$cid\"\n",
			code:       errs.OSOperationFailed,
			messageSub: "invalid container id",
		},
		{
			name:       "oversized cidfile",
			script:     findCID + "printf '%s\\n' \"$@\" > {{LOG}}\nprintf '%0300d' 0 > \"$cid\"\n",
			code:       errs.OSOperationFailed,
			messageSub: "did not provide a container id",
		},
		{
			name:       "runtime failure",
			script:     "printf 'Error response from daemon: Conflict. Container name already in use SECRET\\n' >&2\nexit 1\n",
			code:       errs.Conflict,
			messageSub: "conflicts with the current state",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, _ := fakeService(t, "docker", tc.script, Options{})
			_, err := svc.Invoke(testCtx, "run", map[string]any{"image": "alpine:3.20"})
			wantCode(t, err, tc.code)
			if !strings.Contains(err.Message, tc.messageSub) {
				t.Fatalf("message = %q, want substring %q", err.Message, tc.messageSub)
			}
			if strings.Contains(err.Message, "SECRET") || strings.Contains(err.Message, "Conflict") {
				t.Fatalf("error leaked raw runtime output: %q", err.Message)
			}
		})
	}
}
