package containers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRewritePullImage(t *testing.T) {
	cases := []struct {
		prefix string
		image  string
		want   string
		ok     bool
	}{
		{defaultPullProxyPrefix, "nginx:latest", "v4.gh-proxy.org/docker/nginx:latest", true},
		{defaultPullProxyPrefix, "docker.io/library/nginx:latest", "v4.gh-proxy.org/docker/nginx:latest", true},
		{defaultPullProxyPrefix, "apache/kvrocks", "v4.gh-proxy.org/docker/apache/kvrocks", true},
		{"https://v4.gh-proxy.org/docker/${image}", "nginx:latest", "v4.gh-proxy.org/docker/nginx:latest", true},
		{"https://mirror.example/", "nginx:latest", "mirror.example/docker/nginx:latest", true},
		{defaultPullProxyPrefix, "ghcr.io/mtvpls/moontvplus:latest", "ghcr.io/mtvpls/moontvplus:latest", false},
		{"", "nginx:latest", "nginx:latest", false},
	}
	for _, tc := range cases {
		got, ok := rewritePullImage(tc.prefix, tc.image)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("rewritePullImage(%q, %q) = (%q, %v), want (%q, %v)", tc.prefix, tc.image, got, ok, tc.want, tc.ok)
		}
	}
}

func TestPullProxyConfigNormalizeAndApply(t *testing.T) {
	root := t.TempDir()
	svc, logPath, _ := fakeService(t, "docker", "printf '%s\\n' \"$@\" >> {{LOG}}\nexit 0\n", Options{Root: root})
	writeFake(t, filepath.Dir(logPath), "systemctl", "printf '%s\\n' \"$@\" >> "+shellQuote(logPath)+"\nexit 0\n")
	got := wantMap(t, invokeOK(t, svc, "runtime_pull_proxy_get", nil))
	cfg := got["config"].(PullProxyConfig)
	if cfg.Prefix != defaultPullProxyPrefix || !cfg.AllowDirectFallback {
		t.Fatalf("default config = %#v", cfg)
	}
	res := wantMap(t, invokeOK(t, svc, "runtime_pull_proxy_set", map[string]any{
		"prefix":                "https://v4.gh-proxy.org/${url}",
		"prefix_username":       "alice",
		"prefix_password":       "secret",
		"http_proxy":            "proxy.example:8080",
		"http_proxy_username":   "bob",
		"http_proxy_password":   "pw",
		"allow_direct_fallback": true,
	}))
	if res["ok"] != true || res["auth_written"] != true || res["proxy_changed"] != true {
		t.Fatalf("set result = %#v", res)
	}
	data, err := os.ReadFile(filepath.Join(root, "etc/nexpanel/container-pull-proxy.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "${url}") {
		t.Fatalf("placeholder was lost: %s", data)
	}
	proxyConf, err := os.ReadFile(filepath.Join(root, "etc/systemd/system/docker.service.d/nexpanel-http-proxy.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(proxyConf), "HTTP_PROXY=http://bob:pw@proxy.example:8080") || !strings.Contains(string(proxyConf), "NO_PROXY=localhost,127.0.0.1,::1,v4.gh-proxy.org") {
		t.Fatalf("proxy unit = %s", proxyConf)
	}
	authData, err := os.ReadFile(filepath.Join(root, "root/.docker/config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var authDoc struct {
		Auths map[string]map[string]string `json:"auths"`
	}
	if err := json.Unmarshal(authData, &authDoc); err != nil {
		t.Fatal(err)
	}
	wantToken := base64.StdEncoding.EncodeToString([]byte("alice:secret"))
	if authDoc.Auths["v4.gh-proxy.org"]["auth"] != wantToken {
		t.Fatalf("docker auth = %s", authData)
	}
	logData, _ := os.ReadFile(logPath)
	if !strings.Contains(string(logData), "restart") || !strings.Contains(string(logData), "docker") {
		t.Fatalf("systemctl log = %s", logData)
	}
}

func TestImagePullRewritesDockerHubWithFallback(t *testing.T) {
	root := t.TempDir()
	svc, logPath, _ := fakeService(t, "docker", `printf '%s\n' "$@" >> {{LOG}}
if [ "$1" = "pull" ] && [ "$2" = "v4.gh-proxy.org/docker/nginx:latest" ]; then exit 1; fi
exit 0
`, Options{Root: root})
	res := wantMap(t, invokeOK(t, svc, "image_pull", map[string]any{"name": "nginx:latest"}))
	if res["success"] != true || res["name"] != "nginx:latest" || res["fallback"] != "direct" {
		t.Fatalf("result = %#v", res)
	}
	data, _ := os.ReadFile(logPath)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "v4.gh-proxy.org/docker/nginx:latest") || !strings.Contains(joined, "nginx:latest") {
		t.Fatalf("pull argv = %s", joined)
	}
}

func TestRunRewritesDockerHubImage(t *testing.T) {
	root := t.TempDir()
	svc, logPath, _ := fakeService(t, "docker", `printf '%s\n' "$@" >> {{LOG}}
if [ "$1" = "run" ]; then
  prev=""
  for a in "$@"; do
    if [ "$prev" = "--cidfile" ]; then printf '1234567890abcdef\n' > "$a"; fi
    prev="$a"
  done
fi
printf 'Docker version 27.1.1\n'
`, Options{Root: root})
	invokeOK(t, svc, "run", map[string]any{"image": "nginx:latest", "name": "web"})
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "v4.gh-proxy.org/docker/nginx:latest") {
		t.Fatalf("run argv = %s", data)
	}
	// Non-Docker Hub images must pass through unchanged.
	_ = os.Remove(logPath)
	invokeOK(t, svc, "run", map[string]any{"image": "ghcr.io/example/app:latest", "name": "app"})
	data, _ = os.ReadFile(logPath)
	if !strings.Contains(string(data), "ghcr.io/example/app:latest") || strings.Contains(string(data), "v4.gh-proxy.org") {
		t.Fatalf("ghcr run argv = %s", data)
	}
}

func TestPullProxyValidation(t *testing.T) {
	root := t.TempDir()
	svc := New(Options{ToolDirs: []string{t.TempDir()}, Root: root})
	for _, args := range []map[string]any{
		{"prefix": "ftp://mirror.example/${url}"},
		{"prefix": "https://mirror.example/${url}?a=1"},
		{"prefix": "https://mirror.example/${url}", "prefix_password": "p"},
		{"http_proxy": "ftp://proxy:1"},
		{"http_proxy": "http://proxy:1", "http_proxy_password": "p"},
	} {
		_, err := svc.Invoke(context.Background(), "runtime_pull_proxy_set", args)
		if err == nil {
			t.Fatalf("expected validation error for %#v", args)
		}
	}
}
