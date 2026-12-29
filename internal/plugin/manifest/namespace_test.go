package manifest

import "testing"

func baseCoreManifest() string {
	return `{
  "schema_version": 1,
  "id": "core.test",
  "name": "Core test",
  "version": "1.0.0",
  "description": "core namespace test",
  "vendor": "NexPanel",
  "api_version": "1",
  "min_core_version": "0.1.0",
  "platforms": ["linux/amd64"],
  "entrypoints": {"run": "run"},
  "capabilities": []
}`
}

func TestCoreNamespaceRequiresOfficialOrBuiltin(t *testing.T) {
	raw := []byte(baseCoreManifest())
	opts := ValidateOptions{CoreVersion: "0.1.0", Platform: "linux/amd64", KnownCapabilities: map[string]bool{}}
	if _, issues := Validate(raw, opts); len(issues) == 0 {
		t.Fatal("core.* must be rejected for a normal third-party package")
	}
	opts.AllowCoreNamespace = true
	if _, issues := Validate(raw, opts); len(issues) != 0 {
		t.Fatalf("official core.* should validate with AllowCoreNamespace: %v", issues)
	}
	opts = ValidateOptions{CoreVersion: "0.1.0", Platform: "linux/amd64", KnownCapabilities: map[string]bool{}, Builtin: true}
	if _, issues := Validate(raw, opts); len(issues) != 0 {
		t.Fatalf("builtin fixture core.* should validate: %v", issues)
	}
}
