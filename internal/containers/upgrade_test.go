package containers

import (
	"encoding/json"
	"testing"
)

func TestSpecFromInspect(t *testing.T) {
	raw := `[{
		"Id":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"Image":"sha256:oldimage",
		"Name":"/moontv-core",
		"State":{"Running":true},
		"Config":{
			"Image":"ghcr.io/mtvpls/moontvplus:latest",
			"Hostname":"0123456789ab",
			"Env":["USERNAME=admin","PASSWORD=secret","KVROCKS_URL=redis://moontv-kvrocks:6666"],
			"Cmd":["node","server.js"],
			"Labels":{"com.example.app":"moontv"},
			"User":"1000:1000",
			"WorkingDir":"/app"
		},
		"HostConfig":{
			"Binds":["moontv-kvrocks-data:/var/lib/kvrocks/data:rw","/host/conf:/etc/app:ro"],
			"PortBindings":{"3000/tcp":[{"HostIp":"","HostPort":"3000"}]},
			"RestartPolicy":{"Name":"on-failure","MaximumRetryCount":3},
			"NetworkMode":"moontv-net",
			"Memory":268435456,
			"NanoCpus":500000000
		}
	}]`
	var objs []inspectContainer
	if err := json.Unmarshal([]byte(raw), &objs); err != nil {
		t.Fatal(err)
	}
	spec, running := specFromInspect(objs[0], "v4.gh-proxy.org/docker/nginx:latest")
	if !running || spec.name != "moontv-core" || spec.image != "v4.gh-proxy.org/docker/nginx:latest" {
		t.Fatalf("spec = %#v running=%v", spec, running)
	}
	if spec.env["USERNAME"] != "admin" || spec.env["PASSWORD"] != "secret" || len(spec.env) != 3 {
		t.Fatalf("env = %#v", spec.env)
	}
	if len(spec.command) != 2 || spec.command[0] != "node" {
		t.Fatalf("command = %#v", spec.command)
	}
	if len(spec.ports) != 1 || spec.ports[0].host != 3000 || spec.ports[0].container != 3000 {
		t.Fatalf("ports = %#v", spec.ports)
	}
	if len(spec.volumes) != 2 || spec.volumes[0].source != "moontv-kvrocks-data" || !spec.volumes[1].readOnly {
		t.Fatalf("volumes = %#v", spec.volumes)
	}
	if spec.network != "moontv-net" || spec.restart != "on-failure:3" || spec.memoryMB != 256 || spec.cpus != 0.5 {
		t.Fatalf("host config = %#v", spec)
	}
	if spec.hostname != "" {
		t.Fatalf("auto-generated hostname should be omitted, got %q", spec.hostname)
	}
	if spec.user != "1000:1000" || spec.workDir != "/app" || spec.labels["com.example.app"] != "moontv" {
		t.Fatalf("config fields = %#v", spec)
	}
}
