package containers

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

func TestStatusPrefersDocker(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "argv.log")
	logLine := "printf '%s\\n' \"$@\" > " + shellQuote(logPath) + "\n"
	dockerPath := writeFake(t, dir, "docker", logLine+
		"if [ \"$1\" = \"--version\" ]; then printf 'Docker version 27.1.1, build abc123\\n'; fi")
	writeFake(t, dir, "podman", "printf 'podman version 4.9.3\\n'\n")
	svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 5 * time.Second})

	res := wantMap(t, invokeOK(t, svc, "status", nil))
	if res["runtime"] != "docker" {
		t.Fatalf("runtime = %v, want docker", res["runtime"])
	}
	if res["path"] != dockerPath {
		t.Fatalf("path = %v, want %s", res["path"], dockerPath)
	}
	if res["version"] != "27.1.1" {
		t.Fatalf("version = %v, want 27.1.1", res["version"])
	}
	wantArgv(t, readArgv(t, logPath), []string{"--version"})
}

func TestStatusPodmanFallback(t *testing.T) {
	svc, _, _ := fakeService(t, "podman", "printf 'podman version 4.9.3\\n'\n", Options{})
	res := wantMap(t, invokeOK(t, svc, "status", nil))
	if res["runtime"] != "podman" || res["version"] != "4.9.3" {
		t.Fatalf("status = %#v", res)
	}
}

func TestStatusRejectsUnknownArgs(t *testing.T) {
	svc, logPath, _ := fakeService(t, "docker", "printf 'Docker version 24.0.7\\n'\n", Options{})
	_, err := svc.Invoke(testCtx, "status", map[string]any{"all": true})
	wantCode(t, err, errs.InvalidArgument)
	assertLogAbsent(t, logPath)
}

func TestStatusVersionParseFailure(t *testing.T) {
	svc, _, _ := fakeService(t, "docker", "printf 'gibberish SECRET\\n'\n", Options{})
	_, err := svc.Invoke(testCtx, "status", nil)
	wantCode(t, err, errs.OSOperationFailed)
	if strings.Contains(err.Message, "gibberish") || strings.Contains(err.Message, "SECRET") {
		t.Fatalf("error leaked raw version output: %q", err.Message)
	}
}

func TestMissingRuntimeIsUnsupported(t *testing.T) {
	svc := New(Options{ToolDirs: []string{t.TempDir()}})
	for _, tc := range []struct {
		op   string
		args map[string]any
	}{
		{"status", nil},
		{"list", nil},
		{"inspect", map[string]any{"id": "web"}},
		{"images", nil},
		{"run", map[string]any{"image": "alpine:3.20"}},
	} {
		_, err := svc.Invoke(testCtx, tc.op, tc.args)
		wantCode(t, err, errs.Unsupported)
		if !strings.Contains(err.Message, "neither docker nor podman") {
			t.Fatalf("%s: message = %q, want clear missing-runtime reason", tc.op, err.Message)
		}
	}
}

func TestNonExecutableRuntimeIsNotDetected(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "podman"), 0o755); err != nil {
		t.Fatal(err)
	}
	svc := New(Options{ToolDirs: []string{dir}})
	_, err := svc.Invoke(testCtx, "status", nil)
	wantCode(t, err, errs.Unsupported)
}

func TestPATHIsNotTrusted(t *testing.T) {
	fakePathDir := t.TempDir()
	writeFake(t, fakePathDir, "docker", "printf 'Docker version 1.2.3\\n'\n")
	t.Setenv("PATH", fakePathDir+":"+os.Getenv("PATH"))
	svc := New(Options{ToolDirs: []string{t.TempDir()}})
	_, err := svc.Invoke(testCtx, "status", nil)
	wantCode(t, err, errs.Unsupported)
}

func TestStatusDoesNotContactDaemon(t *testing.T) {
	svc, logPath, _ := fakeService(t, "docker", `
printf '%s\n' "$@" > {{LOG}}
if [ "$1" = "--version" ]; then
  printf 'Docker version 24.0.7, build abc\n'
  exit 0
fi
printf '%s\n' 'Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running? SECRET_TOKEN' >&2
exit 1
`, Options{})
	res := wantMap(t, invokeOK(t, svc, "status", nil))
	if res["version"] != "24.0.7" {
		t.Fatalf("status version = %v", res["version"])
	}
	_, err := svc.Invoke(testCtx, "list", nil)
	wantCode(t, err, errs.OSOperationFailed)
	if !err.Retryable {
		t.Fatalf("daemon unavailable error should be retryable: %#v", err)
	}
	if strings.Contains(err.Message, "SECRET_TOKEN") || strings.Contains(err.Message, "unix://") {
		t.Fatalf("error leaked raw command output: %q", err.Message)
	}
	if err.NativeCode != 1 {
		t.Fatalf("NativeCode = %#v, want 1", err.NativeCode)
	}
	wantArgv(t, readArgv(t, logPath), []string{"ps", "-a", "--no-trunc", "--format", "{{json .}}"})
}

func TestListParsesJSONLinesAndAppliesDefaults(t *testing.T) {
	svc, logPath, _ := fakeService(t, "docker", `
all=0
for a in "$@"; do
  if [ "$a" = "-a" ]; then all=1; fi
done
printf '%s\n' "$@" > {{LOG}}
if [ "$all" = "1" ]; then
  printf '{"ID":"c1","Names":"one","State":"running"}\n'
  printf '{"ID":"c2","Names":"two","State":"exited"}\n'
else
  printf '{"ID":"c3","Names":"three","State":"running"}\n'
fi
`, Options{})

	res := wantMap(t, invokeOK(t, svc, "list", nil))
	containers, ok := res["containers"].([]map[string]any)
	if !ok || len(containers) != 2 {
		t.Fatalf("containers = %#v", res["containers"])
	}
	if res["count"] != 2 || res["runtime"] != "docker" {
		t.Fatalf("result = %#v", res)
	}
	if containers[0]["ID"] != "c1" || containers[1]["State"] != "exited" {
		t.Fatalf("unexpected parsed containers: %#v", containers)
	}
	wantArgv(t, readArgv(t, logPath), []string{"ps", "-a", "--no-trunc", "--format", "{{json .}}"})

	res = wantMap(t, invokeOK(t, svc, "list", map[string]any{"all": false}))
	containers = res["containers"].([]map[string]any)
	if len(containers) != 1 || containers[0]["ID"] != "c3" {
		t.Fatalf("all=false containers = %#v", containers)
	}
	wantArgv(t, readArgv(t, logPath), []string{"ps", "--no-trunc", "--format", "{{json .}}"})

	res = wantMap(t, invokeOK(t, svc, "list", map[string]any{"limit": 1}))
	containers = res["containers"].([]map[string]any)
	if len(containers) != 1 || containers[0]["ID"] != "c1" {
		t.Fatalf("limit containers = %#v", containers)
	}
	if res["count"] != 1 {
		t.Fatalf("count = %v, want 1", res["count"])
	}

	res = wantMap(t, invokeOK(t, svc, "list", map[string]any{"limit": float64(0)}))
	if res["count"] != 2 {
		t.Fatalf("limit=0 count = %v, want 2", res["count"])
	}

	if _, err := json.Marshal(res); err != nil {
		t.Fatalf("list result is not JSON serializable: %v", err)
	}
}

func TestListAcceptsGoSliceAndNumberTypes(t *testing.T) {
	svc, _, _ := fakeService(t, "docker", "printf '{}\\n'\n", Options{})
	res := wantMap(t, invokeOK(t, svc, "list", map[string]any{"all": false, "limit": int64(1)}))
	if res["count"] != 1 {
		t.Fatalf("count = %v", res["count"])
	}
}

func TestListArgumentValidation(t *testing.T) {
	svc, logPath, _ := fakeService(t, "docker", "printf '{}\\n'\n", Options{})
	cases := []map[string]any{
		{"all": "yes"},
		{"limit": -1},
		{"limit": 10001},
		{"limit": 1.5},
		{"limit": "5"},
		{"unknown": true},
	}
	for _, args := range cases {
		_, err := svc.Invoke(testCtx, "list", args)
		wantCode(t, err, errs.InvalidArgument)
	}
	assertLogAbsent(t, logPath)
}

func TestListMalformedOutput(t *testing.T) {
	svc, _, _ := fakeService(t, "docker", "printf 'not-json\\n'\n", Options{})
	_, err := svc.Invoke(testCtx, "list", nil)
	wantCode(t, err, errs.OSOperationFailed)
	if !strings.Contains(err.Message, "invalid JSON") {
		t.Fatalf("message = %q", err.Message)
	}
}

func TestListEmptyOutput(t *testing.T) {
	svc, _, _ := fakeService(t, "docker", "exit 0\n", Options{})
	res := wantMap(t, invokeOK(t, svc, "list", nil))
	containers, ok := res["containers"].([]map[string]any)
	if !ok || len(containers) != 0 || res["count"] != 0 {
		t.Fatalf("result = %#v", res)
	}
}

func TestImagesVolumesNetworks(t *testing.T) {
	svc, logPath, _ := fakeService(t, "podman", `
printf '%s\n' "$@" > {{LOG}}
if [ "$1" = "images" ]; then
  printf '{"Repository":"alpine","Tag":"latest"}\n'
elif [ "$1" = "volume" ]; then
  printf '{"Name":"vol1","Driver":"local"}\n'
elif [ "$1" = "network" ]; then
  printf '{"Name":"net1","Driver":"bridge"}\n'
fi
`, Options{})

	res := wantMap(t, invokeOK(t, svc, "images", nil))
	images := res["images"].([]map[string]any)
	if len(images) != 1 || images[0]["Repository"] != "alpine" || res["count"] != 1 {
		t.Fatalf("images result = %#v", res)
	}
	wantArgv(t, readArgv(t, logPath), []string{"images", "--no-trunc", "--format", "{{json .}}"})

	res = wantMap(t, invokeOK(t, svc, "volumes", nil))
	volumes := res["volumes"].([]map[string]any)
	if len(volumes) != 1 || volumes[0]["Name"] != "vol1" {
		t.Fatalf("volumes result = %#v", res)
	}
	wantArgv(t, readArgv(t, logPath), []string{"volume", "ls", "--format", "{{json .}}"})

	res = wantMap(t, invokeOK(t, svc, "networks", nil))
	networks := res["networks"].([]map[string]any)
	if len(networks) != 1 || networks[0]["Name"] != "net1" {
		t.Fatalf("networks result = %#v", res)
	}
	wantArgv(t, readArgv(t, logPath), []string{"network", "ls", "--format", "{{json .}}"})

	for _, op := range []string{"images", "volumes", "networks"} {
		_, err := svc.Invoke(testCtx, op, map[string]any{"all": true})
		wantCode(t, err, errs.InvalidArgument)
	}
}

func TestInspect(t *testing.T) {
	svc, logPath, _ := fakeService(t, "docker", `
printf '%s\n' "$@" > {{LOG}}
printf '[{"Id":"abc123","Name":"/demo","State":{"Running":true}}]\n'
`, Options{})
	res := wantMap(t, invokeOK(t, svc, "inspect", map[string]any{"id": "abc123"}))
	objects, ok := res["objects"].([]any)
	if !ok || len(objects) != 1 || res["count"] != 1 {
		t.Fatalf("inspect result = %#v", res)
	}
	obj := objects[0].(map[string]any)
	if obj["Id"] != "abc123" {
		t.Fatalf("inspect object = %#v", obj)
	}
	wantArgv(t, readArgv(t, logPath), []string{"inspect", "abc123"})
}

func TestInspectMalformedJSON(t *testing.T) {
	svc, _, _ := fakeService(t, "docker", "printf '{\"not\":\"an array\"}\\n'\n", Options{})
	_, err := svc.Invoke(testCtx, "inspect", map[string]any{"id": "web"})
	wantCode(t, err, errs.OSOperationFailed)
}

func TestInspectRejectsInvalidID(t *testing.T) {
	svc, logPath, _ := fakeService(t, "docker", "printf '[]\\n'\n", Options{})
	for _, id := range []any{"-evil", "bad\nid", "", "bad/id", "bad id", 42} {
		_, err := svc.Invoke(testCtx, "inspect", map[string]any{"id": id})
		wantCode(t, err, errs.InvalidArgument)
	}
	assertLogAbsent(t, logPath)
}

func TestLogsMergesStreamsAndBoundedTail(t *testing.T) {
	svc, logPath, _ := fakeService(t, "docker", `
printf '%s\n' "$@" > {{LOG}}
printf 'out-one\n'
printf 'err-one\n' >&2
`, Options{})

	res := wantMap(t, invokeOK(t, svc, "logs", map[string]any{"id": "web"}))
	logs, _ := res["logs"].(string)
	if !strings.Contains(logs, "out-one") || !strings.Contains(logs, "err-one") {
		t.Fatalf("logs = %q, want both stdout and stderr", logs)
	}
	if res["truncated"] != false || res["id"] != "web" {
		t.Fatalf("logs result = %#v", res)
	}
	wantArgv(t, readArgv(t, logPath), []string{"logs", "--tail", "200", "web"})

	res = wantMap(t, invokeOK(t, svc, "logs", map[string]any{"id": "web", "tail": 5, "timestamps": true}))
	if res["truncated"] != false {
		t.Fatalf("truncated = %v", res["truncated"])
	}
	wantArgv(t, readArgv(t, logPath), []string{"logs", "--tail", "5", "--timestamps", "web"})
}

func TestLogsArgumentValidation(t *testing.T) {
	svc, logPath, _ := fakeService(t, "docker", "printf 'x'\n", Options{})
	cases := []map[string]any{
		{"id": "web", "tail": 0},
		{"id": "web", "tail": 10001},
		{"id": "web", "tail": "5"},
		{"id": "web", "timestamps": "yes"},
		{"id": "-web"},
		{"id": "web", "follow": true},
		{},
	}
	for _, args := range cases {
		_, err := svc.Invoke(testCtx, "logs", args)
		wantCode(t, err, errs.InvalidArgument)
	}
	assertLogAbsent(t, logPath)
}

func TestControlOperationsArgv(t *testing.T) {
	svc, logPath, _ := fakeService(t, "docker", "printf '%s\\n' \"$@\" > {{LOG}}\nexit 0\n", Options{})

	imageRef := "registry.example.com:5000/ns/app:v1@sha256:abcdef0123456789"
	cases := []struct {
		op   string
		args map[string]any
		want []string
	}{
		{"start", map[string]any{"id": "web"}, []string{"start", "web"}},
		{"start", map[string]any{"id": strings.Repeat("a", 64)}, []string{"start", strings.Repeat("a", 64)}},
		{"stop", map[string]any{"id": "web"}, []string{"stop", "web"}},
		{"stop", map[string]any{"id": "web", "timeout": 5}, []string{"stop", "--time", "5", "web"}},
		{"stop", map[string]any{"id": "web", "timeout": 0}, []string{"stop", "--time", "0", "web"}},
		{"restart", map[string]any{"id": "web", "timeout": 12}, []string{"restart", "--time", "12", "web"}},
		{"kill", map[string]any{"id": "web"}, []string{"kill", "web"}},
		{"kill", map[string]any{"id": "web", "timeout": 1}, []string{"kill", "web"}},
		{"remove", map[string]any{"id": "web"}, []string{"rm", "web"}},
		{"remove", map[string]any{"id": "web", "force": true}, []string{"rm", "--force", "web"}},
		{"remove", map[string]any{"id": "web", "volumes": true}, []string{"rm", "--volumes", "web"}},
		{"remove", map[string]any{"id": "web", "force": true, "volumes": true}, []string{"rm", "--force", "--volumes", "web"}},
		{"image_pull", map[string]any{"name": imageRef}, []string{"pull", imageRef}},
		{"image_remove", map[string]any{"name": "alpine:3.20"}, []string{"rmi", "alpine:3.20"}},
		{"image_remove", map[string]any{"name": "alpine:3.20", "force": true}, []string{"rmi", "--force", "alpine:3.20"}},
		{"volume_create", map[string]any{"name": "vol1"}, []string{"volume", "create", "vol1"}},
		{"volume_remove", map[string]any{"name": "vol1"}, []string{"volume", "rm", "vol1"}},
		{"network_create", map[string]any{"name": "net1"}, []string{"network", "create", "net1"}},
		{"network_remove", map[string]any{"name": "net1"}, []string{"network", "rm", "net1"}},
	}
	for _, tc := range cases {
		res := wantMap(t, invokeOK(t, svc, tc.op, tc.args))
		if res["success"] != true || res["action"] != tc.op || res["runtime"] != "docker" {
			t.Fatalf("%s result = %#v", tc.op, res)
		}
		if tc.op == "image_pull" || tc.op == "image_remove" || tc.op == "volume_create" || tc.op == "volume_remove" || tc.op == "network_create" || tc.op == "network_remove" {
			if res["name"] != tc.args["name"] {
				t.Fatalf("%s result = %#v", tc.op, res)
			}
		} else if res["id"] != tc.args["id"] {
			t.Fatalf("%s result = %#v", tc.op, res)
		}
		wantArgv(t, readArgv(t, logPath), tc.want)
	}
}

func TestControlArgumentValidation(t *testing.T) {
	svc, logPath, _ := fakeService(t, "docker", "exit 0\n", Options{})
	cases := []struct {
		op   string
		args map[string]any
	}{
		{"start", map[string]any{"id": "-web"}},
		{"start", map[string]any{"id": "web\n"}},
		{"start", map[string]any{"id": 7}},
		{"start", map[string]any{}},
		{"start", map[string]any{"id": "web", "force": true}},
		{"stop", map[string]any{"id": "web", "timeout": -1}},
		{"stop", map[string]any{"id": "web", "timeout": 86401}},
		{"stop", map[string]any{"id": "web", "timeout": "5"}},
		{"restart", map[string]any{"id": "../bad"}},
		{"kill", map[string]any{"id": "web", "timeout": 1.5}},
		{"remove", map[string]any{"id": "web", "force": "true"}},
		{"remove", map[string]any{"id": "web", "volumes": 1}},
		{"image_pull", map[string]any{"name": "-alpine"}},
		{"image_pull", map[string]any{"name": "alpine with space"}},
		{"image_pull", map[string]any{"name": "alpine:latest", "force": true}},
		{"image_pull", map[string]any{}},
		{"image_remove", map[string]any{"name": "alpine:latest", "force": "yes"}},
		{"image_remove", map[string]any{"name": "alpine;rm"}},
		{"volume_create", map[string]any{"name": "-vol"}},
		{"volume_create", map[string]any{"name": "bad/name"}},
		{"volume_create", map[string]any{"name": ""}},
		{"volume_remove", map[string]any{"name": "vol", "force": true}},
		{"network_create", map[string]any{"name": "net name"}},
		{"network_remove", map[string]any{}},
	}
	for _, tc := range cases {
		_, err := svc.Invoke(testCtx, tc.op, tc.args)
		wantCode(t, err, errs.InvalidArgument)
	}
	assertLogAbsent(t, logPath)
}

func TestUnknownOperation(t *testing.T) {
	svc, logPath, _ := fakeService(t, "docker", "exit 0\n", Options{})
	_, err := svc.Invoke(testCtx, "exec", map[string]any{"id": "web"})
	wantCode(t, err, errs.InvalidArgument)
	_, err = svc.Invoke(testCtx, "", nil)
	wantCode(t, err, errs.InvalidArgument)
	assertLogAbsent(t, logPath)
}

func TestMinimalEnvironmentAndWorkingDir(t *testing.T) {
	t.Setenv("NEXPANEL_TEST_SECRET", "topsecret-value")
	dir := t.TempDir()
	logPath := filepath.Join(dir, "env.log")
	script := "printf 'Docker version 24.0.7, build abc\\n'\n" +
		"printf '%s\\n' \"$(pwd)\" > " + shellQuote(logPath) + "\n" +
		"printf '%s\\n' \"${NEXPANEL_TEST_SECRET:-unset}\" >> " + shellQuote(logPath) + "\n" +
		"printf '%s\\n' \"$PATH\" >> " + shellQuote(logPath) + "\n"
	writeFake(t, dir, "docker", script)
	svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 5 * time.Second})
	invokeOK(t, svc, "status", nil)
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("env log lines = %#v", lines)
	}
	if lines[0] != "/" {
		t.Fatalf("working dir = %q, want /", lines[0])
	}
	if lines[1] != "unset" {
		t.Fatalf("secret env leaked into runtime command: %q", lines[1])
	}
	if lines[2] != fixedToolPath() {
		t.Fatalf("PATH = %q, want fixed %q", lines[2], fixedToolPath())
	}
	if strings.Contains(lines[2], dir) {
		t.Fatalf("tool dir leaked into PATH: %q", lines[2])
	}
}

func TestCreateResourceIsIdempotentWhenAlreadyExists(t *testing.T) {
	script := `echo "$*" >> {{LOG}}
if [ "$2" = create ]; then echo "already exists" >&2; exit 1; fi
if [ "$2" = inspect ]; then echo "[]"; exit 0; fi
exit 1
`
	svc, logPath, _ := fakeService(t, "docker", script, Options{})
	for _, tc := range []struct{ op, name string }{{"volume_create", "vol-existing"}, {"network_create", "net-existing"}} {
		res := wantMap(t, invokeOK(t, svc, tc.op, map[string]any{"name": tc.name}))
		if res["success"] != true || res["existed"] != true || res["name"] != tc.name || res["action"] != tc.op {
			t.Fatalf("%s result = %#v", tc.op, res)
		}
	}
	log := readArgv(t, logPath)
	want := []string{"volume create vol-existing", "volume inspect vol-existing", "network create net-existing", "network inspect net-existing"}
	if len(log) != len(want) {
		t.Fatalf("argv log = %#v, want %#v", log, want)
	}
	for i := range want {
		if log[i] != want[i] {
			t.Fatalf("argv[%d] = %q, want %q", i, log[i], want[i])
		}
	}
}
