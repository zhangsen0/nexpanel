package containers

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/x509"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFakeTool(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeInstallAlreadyInstalled(t *testing.T) {
	dir := t.TempDir()
	writeFakeTool(t, dir, "docker", `echo "Docker version 27.1.1, build deadbeef"`)
	s := New(Options{ToolDirs: []string{dir}})
	got, e := s.Invoke(context.Background(), "runtime_install", map[string]any{"runtime": "docker"})
	if e != nil {
		t.Fatal(e)
	}
	m := got.(map[string]any)
	if m["already_installed"] != true || m["version"] != "27.1.1" {
		t.Fatalf("unexpected result: %#v", m)
	}
}

func TestRuntimeInstallAptAndMirrors(t *testing.T) {
	dir := t.TempDir()
	root := t.TempDir()
	log := filepath.Join(dir, "apt.log")
	writeFakeTool(t, dir, "apt-get", `echo "$@" >> `+log+`
if [ "$1" = "install" ]; then
  printf '#!/bin/sh\necho "Docker version 27.1.1, build abc"\n' > `+dir+`/docker
  chmod +x `+dir+`/docker
fi
exit 0`)
	writeFakeTool(t, dir, "systemctl", `echo "$@" >> `+log+`
exit 0`)
	s := New(Options{ToolDirs: []string{dir}, Root: root})
	got, e := s.Invoke(context.Background(), "runtime_install", map[string]any{"runtime": "docker"})
	if e != nil {
		t.Fatal(e)
	}
	m := got.(map[string]any)
	if m["ok"] != true || m["installed"] != true || m["already_installed"] != false || m["service_started"] != true {
		t.Fatalf("unexpected install result: %#v", m)
	}
	if m["version"] != "27.1.1" {
		t.Fatalf("version = %v", m["version"])
	}
	steps, _ := m["steps"].([]installStep)
	if len(steps) < 4 {
		t.Fatalf("steps = %#v", m["steps"])
	}
	for _, st := range steps {
		if !st.OK {
			t.Fatalf("step failed: %#v", st)
		}
	}
	conf := filepath.Join(root, "etc/docker/daemon.json")
	data, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	mirrors, _ := cfg["registry-mirrors"].([]any)
	if len(mirrors) != len(defaultDockerMirrors) {
		t.Fatalf("mirrors = %#v", cfg["registry-mirrors"])
	}
	logData, _ := os.ReadFile(log)
	if !strings.Contains(string(logData), "apt-get") && !strings.Contains(string(logData), "update") {
		t.Fatalf("apt log = %s", logData)
	}
}

func TestRuntimeInstallDNFWritesRepo(t *testing.T) {
	dir := t.TempDir()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/os-release"), []byte("ID=centos\nID_LIKE=\"rhel fedora\"\nVERSION_ID=9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeFakeTool(t, dir, "dnf", `if [ "$1" = "install" ]; then
  printf '#!/bin/sh\necho "Docker version 27.2.0, build x"\n' > `+dir+`/docker
  chmod +x `+dir+`/docker
fi
exit 0`)
	writeFakeTool(t, dir, "systemctl", `exit 0`)
	s := New(Options{ToolDirs: []string{dir}, Root: root})
	got, e := s.Invoke(context.Background(), "runtime_install", map[string]any{"runtime": "docker"})
	if e != nil {
		t.Fatal(e)
	}
	m := got.(map[string]any)
	if m["ok"] != true || m["installed"] != true {
		t.Fatalf("unexpected result: %#v", m)
	}
	repo, err := os.ReadFile(filepath.Join(root, "etc/yum.repos.d/docker-ce.repo"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(repo), "mirrors.aliyun.com/docker-ce/linux/centos") {
		t.Fatalf("repo = %s", repo)
	}
}

func TestRuntimeMirrorsPreservesDockerConfig(t *testing.T) {
	dir := t.TempDir()
	root := t.TempDir()
	writeFakeTool(t, dir, "docker", `echo "Docker version 27.1.1, build x"`)
	svcLog := filepath.Join(dir, "svc.log")
	writeFakeTool(t, dir, "systemctl", `echo "$@" >> `+svcLog+`
exit 0`)
	conf := filepath.Join(root, "etc/docker/daemon.json")
	if err := os.MkdirAll(filepath.Dir(conf), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, []byte(`{"log-driver":"json-file","data-root":"/data/docker"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(Options{ToolDirs: []string{dir}, Root: root})
	got, e := s.Invoke(context.Background(), "runtime_mirrors", map[string]any{
		"mirrors":      []any{"docker.m.daocloud.io", "docker.1ms.run"},
		"ghcr_mirrors": []any{"ghcr.nju.edu.cn"},
	})
	if e != nil {
		t.Fatal(e)
	}
	m := got.(map[string]any)
	if m["ok"] != true || m["docker_configured"] != true || m["changed"] != true || m["restarted"] != true {
		t.Fatalf("unexpected result: %#v", m)
	}
	data, _ := os.ReadFile(conf)
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["log-driver"] != "json-file" || cfg["data-root"] != "/data/docker" {
		t.Fatalf("existing keys lost: %#v", cfg)
	}
	list, _ := cfg["registry-mirrors"].([]any)
	if len(list) != 2 || list[0] != "https://docker.m.daocloud.io" {
		t.Fatalf("mirrors = %#v", cfg["registry-mirrors"])
	}
	logData, _ := os.ReadFile(svcLog)
	if !strings.Contains(string(logData), "restart docker") {
		t.Fatalf("systemctl log = %s", logData)
	}
	// Same list again: no change and no restart.
	if err := os.WriteFile(svcLog, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	got, e = s.Invoke(context.Background(), "runtime_mirrors", map[string]any{
		"mirrors": []any{"docker.m.daocloud.io", "docker.1ms.run"},
	})
	if e != nil {
		t.Fatal(e)
	}
	m = got.(map[string]any)
	if m["changed"] != false || m["restarted"] != false {
		t.Fatalf("second save should be no-op: %#v", m)
	}
	if data, _ := os.ReadFile(svcLog); len(strings.TrimSpace(string(data))) != 0 {
		t.Fatalf("unexpected restart: %s", data)
	}
}

func TestRuntimeMirrorsRejectsInvalidExistingJSON(t *testing.T) {
	dir := t.TempDir()
	root := t.TempDir()
	writeFakeTool(t, dir, "docker", `echo "Docker version 27.1.1, build x"`)
	conf := filepath.Join(root, "etc/docker/daemon.json")
	if err := os.MkdirAll(filepath.Dir(conf), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(Options{ToolDirs: []string{dir}, Root: root})
	got, e := s.Invoke(context.Background(), "runtime_mirrors", map[string]any{"mirrors": []any{"docker.1ms.run"}})
	if e != nil {
		t.Fatal(e)
	}
	m := got.(map[string]any)
	if m["ok"] != false || m["docker_configured"] != false {
		t.Fatalf("expected safe failure: %#v", m)
	}
	if data, _ := os.ReadFile(conf); string(data) != "{bad" {
		t.Fatalf("invalid config was modified: %q", data)
	}
}

func TestDockerRepoContentDistros(t *testing.T) {
	s := New(Options{})
	cases := []struct {
		osr  osRelease
		want string
	}{
		{osRelease{ID: "ubuntu", IDLike: "debian"}, "/centos/"},
		{osRelease{ID: "centos", IDLike: "rhel fedora", Version: "9"}, "/centos/"},
		{osRelease{ID: "rocky", IDLike: "rhel centos fedora"}, "/centos/"},
		{osRelease{ID: "fedora", IDLike: "fedora"}, "/fedora/"},
	}
	for _, tc := range cases {
		got := s.dockerRepoContent(tc.osr)
		if !strings.Contains(got, tc.want) {
			t.Fatalf("%s: repo %q does not contain %q", tc.osr.ID, got, tc.want)
		}
		if !strings.Contains(got, "mirrors.aliyun.com/docker-ce/linux/") {
			t.Fatalf("repo missing aliyun mirror: %s", got)
		}
	}
}

func TestExtractDockerTarball(t *testing.T) {
	dir := t.TempDir()
	tgz := filepath.Join(dir, "docker.tgz")
	f, err := os.Create(tgz)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	files := map[string]string{"docker/docker": "#!/bin/sh\necho docker\n", "docker/dockerd": "daemon", "docker/unrelated": "skip"}
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := extractDockerTarball(tgz, binDir); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"docker", "dockerd"} {
		st, err := os.Stat(filepath.Join(binDir, name))
		if err != nil || st.Mode().Perm()&0o111 == 0 {
			t.Fatalf("%s not extracted executable: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(binDir, "unrelated")); !os.IsNotExist(err) {
		t.Fatalf("unrelated file must not be extracted: %v", err)
	}
}

func TestDockerMirrorURLAddsHTTPS(t *testing.T) {
	got := dockerMirrorList([]string{"docker.m.daocloud.io", "https://docker.1ms.run/", "http://mirror.local:5000"})
	want := []string{"https://docker.m.daocloud.io", "https://docker.1ms.run/", "http://mirror.local:5000"}
	if len(got) != len(want) {
		t.Fatalf("got %#v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %#v want %#v", got, want)
		}
	}
}

func TestEmbeddedCABundleIsUsable(t *testing.T) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(embeddedCABundle) {
		t.Fatal("embedded CA bundle could not be parsed")
	}
}

func TestRuntimeMirrorsWritesContainersConfigWithoutDocker(t *testing.T) {
	root := t.TempDir()
	s := New(Options{ToolDirs: []string{t.TempDir()}, Root: root})
	got, e := s.Invoke(context.Background(), "runtime_mirrors", map[string]any{
		"mirrors":      []any{"https://docker.m.daocloud.io/", "docker.1ms.run"},
		"ghcr_mirrors": []any{"ghcr.nju.edu.cn"},
	})
	if e != nil {
		t.Fatal(e)
	}
	m := got.(map[string]any)
	if m["ok"] != true || m["docker_configured"] != false || m["containers_configured"] != true || m["containers_changed"] != true {
		t.Fatalf("unexpected result: %#v", m)
	}
	if m["containers_path"] != "/etc/containers/registries.conf.d/999-nexpanel-mirrors.conf" {
		t.Fatalf("containers_path = %#v", m["containers_path"])
	}
	conf := filepath.Join(root, "etc/containers/registries.conf.d/999-nexpanel-mirrors.conf")
	data, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{`location = "docker.io"`, `location = "docker.m.daocloud.io"`, `location = "ghcr.io"`, `location = "ghcr.nju.edu.cn"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("containers config missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "https://") {
		t.Fatalf("containers config should not contain scheme:\n%s", text)
	}
	got, e = s.Invoke(context.Background(), "runtime_mirrors", map[string]any{
		"mirrors":      []any{"docker.m.daocloud.io", "docker.1ms.run"},
		"ghcr_mirrors": []any{"ghcr.nju.edu.cn"},
	})
	if e != nil {
		t.Fatal(e)
	}
	if got.(map[string]any)["containers_changed"] != false {
		t.Fatalf("second write should be a no-op: %#v", got)
	}
	if _, e = s.Invoke(context.Background(), "runtime_mirrors", map[string]any{"mirrors": []any{"bad\"\nlocation"}}); e == nil || e.Code != "INVALID_ARGUMENT" {
		t.Fatalf("expected invalid mirror rejection, got %#v", e)
	}
}
