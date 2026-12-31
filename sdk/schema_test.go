package sdk

import (
	"os"
	"strings"
	"testing"
)

func TestSchemaLoads(t *testing.T) {
	s, err := LoadHostAPISchema()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if s.SchemaVersion != 1 || s.APIVersion != "1" {
		t.Fatalf("unexpected schema versions: %d %q", s.SchemaVersion, s.APIVersion)
	}
	if len(s.CallForms) != 8 {
		t.Fatalf("expected 8 host call forms, got %d", len(s.CallForms))
	}
	if len(s.Capabilities) != 62 {
		t.Fatalf("expected 62 capabilities, got %d", len(s.Capabilities))
	}
	wantCalls := []string{
		"panel.core.invoke", "panel.storage.get", "panel.storage.put", "panel.storage.delete",
		"panel.jobs.enqueue", "panel.events.publish", "panel.logs.write", "panel.http.request",
	}
	gotCalls := map[string]bool{}
	for _, c := range s.CallForms {
		gotCalls[c.Name] = true
		if c.Signature == "" || c.Description == "" {
			t.Fatalf("call form %q missing signature/description", c.Name)
		}
	}
	for _, w := range wantCalls {
		if !gotCalls[w] {
			t.Fatalf("missing host call form %q", w)
		}
	}
	wantCaps := []string{
		"system.info.read", "system.capabilities.read", "system.metrics.read", "system.disk.read",
		"system.process.read", "system.process.signal",
		"system.service.read", "system.service.control", "system.network.read", "system.network.apply",
		"system.firewall.read", "system.firewall.apply", "package.query", "package.install",
		"system.scheduler.read", "system.scheduler.apply",
		"filesystem.list", "filesystem.stat", "filesystem.read", "filesystem.write", "filesystem.mkdir",
		"filesystem.delete", "filesystem.rename",
		"filesystem.permissions.read", "filesystem.permissions.write",
		"filesystem.acl.read", "filesystem.acl.write",
		"tasks.read", "tasks.cancel", "logs.read", "ssh.session",
		"market.read", "market.manage", "market.refresh", "plugin.install", "plugin.update",
		"plugin.read", "update.read", "update.apply",
		"container.runtime", "database.client",
		"system.account.read", "system.account.write",
		"filesystem.stream", "filesystem.archive", "filesystem.copy", "filesystem.hash", "filesystem.transfer",
		"container.read", "container.control", "container.create",
		"database.read", "database.manage",
		"system.user.read", "system.user.write", "system.group.read", "system.group.write",
		"backup.stream", "backup.archive", "backup.transfer", "backup.copy", "backup.hash",
	}
	known := s.KnownCapabilityIDs()
	for _, w := range wantCaps {
		if !known[w] {
			t.Fatalf("missing capability %q", w)
		}
	}
}

func TestProviderCapabilities(t *testing.T) {
	s := MustHostAPISchema()
	providerOps := map[string][]string{
		"container.read":     {"status", "list", "inspect", "logs", "images", "volumes", "networks"},
		"container.control":  {"start", "stop", "restart", "kill", "remove", "image_pull", "image_remove", "volume_create", "volume_remove", "network_create", "network_remove", "runtime_install", "runtime_mirrors", "runtime_pull_proxy_get", "runtime_pull_proxy_set", "image_upgrade"},
		"container.create":   {"create", "run"},
		"database.read":      {"engines", "databases", "tables", "users"},
		"database.manage":    {"execute"},
		"system.user.read":   {"list"},
		"system.user.write":  {"apply"},
		"system.group.read":  {"list"},
		"system.group.write": {"apply"},
		"backup.stream":      {"open_read", "read", "close", "open_write", "write"},
		"backup.archive":     {"create", "extract"},
		"backup.transfer":    {"create_download", "create_upload"},
		"backup.copy":        {"copy"},
		"backup.hash":        {"hash"},
	}
	lowRisk := map[string]bool{
		"container.read": true, "database.read": true,
		"system.user.read": true, "system.group.read": true, "backup.hash": true,
	}
	lowLevel := []string{
		"container.runtime", "database.client",
		"system.account.read", "system.account.write",
		"filesystem.stream", "filesystem.archive", "filesystem.copy", "filesystem.hash", "filesystem.transfer",
		"ssh.session",
	}
	providerIDs := s.ProviderCapabilityIDs()
	if len(providerIDs) != len(providerOps) {
		t.Fatalf("ProviderCapabilityIDs returned %d ids, want %d", len(providerIDs), len(providerOps))
	}
	for _, id := range lowLevel {
		c, ok := s.Capability(id)
		if !ok {
			t.Fatalf("missing low-level capability %q", id)
		}
		if c.Provider {
			t.Fatalf("low-level capability %q must not be provider-marked", id)
		}
		if providerIDs[id] {
			t.Fatalf("low-level capability %q in ProviderCapabilityIDs", id)
		}
	}
	for id, wantOps := range providerOps {
		c, ok := s.Capability(id)
		if !ok {
			t.Fatalf("missing provider capability %q", id)
		}
		if !c.Provider || !providerIDs[id] {
			t.Fatalf("provider capability %q is not marked provider", id)
		}
		if len(c.Operations) != len(wantOps) {
			t.Fatalf("%s has %d operations, want %d", id, len(c.Operations), len(wantOps))
		}
		for i, want := range wantOps {
			if c.Operations[i].Name != want {
				t.Fatalf("%s operation %d = %q, want %q", id, i, c.Operations[i].Name, want)
			}
		}
		if lowRisk[id] {
			if c.Risk != "low" || c.RequiresConfirmation {
				t.Fatalf("%s = risk %q confirmation %t, want low risk without confirmation", id, c.Risk, c.RequiresConfirmation)
			}
		} else if c.Risk != "high" || !c.RequiresConfirmation {
			t.Fatalf("%s = risk %q confirmation %t, want high risk with confirmation", id, c.Risk, c.RequiresConfirmation)
		}
	}
}

func TestSchemaOperationsAndPermissions(t *testing.T) {
	s := MustHostAPISchema()
	// Every capability must document risk, platforms, examples and at least one
	// operation; high-risk operations need explicit confirmation metadata.
	for _, c := range s.Capabilities {
		if c.Description == "" || c.Title == "" {
			t.Fatalf("capability %q lacks title/description", c.ID)
		}
		if len(c.Examples) == 0 {
			t.Fatalf("capability %q lacks examples", c.ID)
		}
		for _, op := range c.Operations {
			if len(op.ArgsSchema) == 0 {
				t.Fatalf("capability %q operation %q lacks args_schema", c.ID, op.Name)
			}
			if len(op.ExampleArgs) == 0 {
				t.Fatalf("capability %q operation %q lacks example_args", c.ID, op.Name)
			}
			if len(op.Errors) == 0 {
				t.Fatalf("capability %q operation %q lacks errors", c.ID, op.Name)
			}
		}
	}
	// Spot checks from docs/interfaces.md table 3.
	fm, ok := s.Capability("filesystem.write")
	if !ok {
		t.Fatal("filesystem.write missing")
	}
	if fm.Risk != "high" || !fm.RequiresConfirmation {
		t.Fatalf("filesystem.write should be high risk with confirmation: %+v", fm)
	}
	ops := map[string]bool{}
	for _, op := range fm.Operations {
		ops[op.Name] = true
	}
	if !ops["write"] {
		t.Fatal("filesystem.write missing write operation")
	}
	tasks, _ := s.Capability("tasks.read")
	taskOps := map[string]bool{}
	for _, op := range tasks.Operations {
		taskOps[op.Name] = true
	}
	for _, want := range []string{"list", "get", "logs"} {
		if !taskOps[want] {
			t.Fatalf("tasks.read missing operation %q", want)
		}
	}
	pc, _ := s.Capability("plugin.update")
	pcOps := map[string]bool{}
	for _, op := range pc.Operations {
		pcOps[op.Name] = true
	}
	for _, want := range []string{"update", "rollback", "uninstall"} {
		if !pcOps[want] {
			t.Fatalf("plugin.update missing operation %q", want)
		}
	}
	for _, id := range []string{"system.network.apply", "system.firewall.apply"} {
		c, ok := s.Capability(id)
		if !ok {
			t.Fatalf("%s missing", id)
		}
		ops := map[string]bool{}
		for _, op := range c.Operations {
			ops[op.Name] = true
		}
		for _, want := range []string{"apply", "confirm", "rollback"} {
			if !ops[want] {
				t.Fatalf("%s missing operation %q", id, want)
			}
		}
	}
	disk, ok := s.Capability("system.disk.read")
	if !ok || disk.Risk != "low" || disk.RequiresConfirmation {
		t.Fatalf("system.disk.read = %+v, want low risk without confirmation", disk)
	}
	schedRead, ok := s.Capability("system.scheduler.read")
	if !ok || schedRead.Risk != "low" || schedRead.RequiresConfirmation {
		t.Fatalf("system.scheduler.read = %+v, want low risk without confirmation", schedRead)
	}
	schedApply, ok := s.Capability("system.scheduler.apply")
	if !ok || schedApply.Risk != "high" || !schedApply.RequiresConfirmation {
		t.Fatalf("system.scheduler.apply = %+v, want high risk with confirmation", schedApply)
	}
	for _, id := range []string{"filesystem.permissions.read", "filesystem.acl.read"} {
		c, ok := s.Capability(id)
		if !ok || c.Risk != "low" || c.RequiresConfirmation {
			t.Fatalf("%s = %+v, want low risk without confirmation", id, c)
		}
	}
	for _, id := range []string{"filesystem.permissions.write", "filesystem.acl.write"} {
		c, ok := s.Capability(id)
		if !ok || c.Risk != "high" || !c.RequiresConfirmation {
			t.Fatalf("%s = %+v, want high risk with confirmation", id, c)
		}
	}
	aclWrite, _ := s.Capability("filesystem.acl.write")
	if len(aclWrite.Operations) != 1 || aclWrite.Operations[0].Name != "write" {
		t.Fatalf("filesystem.acl.write operations = %+v", aclWrite.Operations)
	}
	capsRead, ok := s.Capability("system.capabilities.read")
	if !ok || capsRead.Risk != "low" || capsRead.RequiresConfirmation {
		t.Fatalf("system.capabilities.read = %+v, want low risk without confirmation", capsRead)
	}
	capsOps := map[string]bool{}
	for _, op := range capsRead.Operations {
		capsOps[op.Name] = true
	}
	if !capsOps["list"] {
		t.Fatalf("system.capabilities.read missing list operation: %+v", capsRead.Operations)
	}
	stat, ok := s.Capability("filesystem.stat")
	if !ok || stat.Risk != "low" || stat.RequiresConfirmation {
		t.Fatalf("filesystem.stat = %+v, want low risk without confirmation", stat)
	}
	if len(stat.Operations) != 1 || stat.Operations[0].Name != "stat" {
		t.Fatalf("filesystem.stat operations = %+v", stat.Operations)
	}
	pkgQuery, ok := s.Capability("package.query")
	if !ok {
		t.Fatal("package.query missing")
	}
	pkgOps := map[string]bool{}
	for _, op := range pkgQuery.Operations {
		pkgOps[op.Name] = true
	}
	for _, want := range []string{"query", "managers"} {
		if !pkgOps[want] {
			t.Fatalf("package.query missing operation %q", want)
		}
	}
}

func TestEmbeddedSchemaMatchesFile(t *testing.T) {
	onDisk, err := os.ReadFile("host-api.schema.json")
	if err != nil {
		t.Fatalf("read schema: %v", err)
	}
	if string(onDisk) != string(HostAPISchemaJSON) {
		t.Fatal("embedded schema differs from sdk/host-api.schema.json")
	}
}

func TestHostAPIDocInSync(t *testing.T) {
	s := MustHostAPISchema()
	doc, err := os.ReadFile("host_api.md")
	if err != nil {
		t.Fatalf("read host_api.md: %v", err)
	}
	text := string(doc)
	rendered := RenderHostAPIDoc()
	if text != rendered {
		t.Fatal("sdk/host_api.md is stale; regenerate it from RenderHostAPIDoc")
	}
	for _, c := range s.Capabilities {
		if !strings.Contains(text, "`"+c.ID+"`") {
			t.Fatalf("host_api.md missing capability %q", c.ID)
		}
		if c.Provider && !strings.Contains(text, "Provided by: plugin") {
			t.Fatal("host_api.md does not mark provider capabilities")
		}
		for _, op := range c.Operations {
			if !strings.Contains(text, "`"+op.Name+"`") {
				t.Fatalf("host_api.md missing operation %q of %q", op.Name, c.ID)
			}
		}
	}
}
