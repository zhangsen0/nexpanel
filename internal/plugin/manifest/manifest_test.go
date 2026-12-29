package manifest

import (
	"encoding/json"
	"testing"
)

func validManifest() Manifest {
	return Manifest{
		SchemaVersion: 1, ID: "example.test-plugin", Name: "Test", Version: "1.0.0",
		Description: "test", Vendor: "example", APIVersion: "1", MinCoreVersion: "0.1.0",
		Platforms:    []string{"linux/amd64", "linux/arm64", "windows/amd64"},
		Entrypoints:  map[string]string{"api": "handle"},
		Capabilities: []string{"system.info.read"},
		UI: &UISpec{
			Entry: "ui/index.html",
			Navigation: &Navigation{GroupID: "system", Items: []NavItem{
				{ID: "page", Title: "Page", Icon: "activity", Route: "page", Order: 10, RequiredCapabilities: []string{"system.info.read"}},
			}},
			Routes: []string{"page"},
		},
	}
}

func TestValidManifest(t *testing.T) {
	m := validManifest()
	raw, _ := json.Marshal(m)
	got, issues := Validate(raw, ValidateOptions{CoreVersion: "0.1.0", Platform: "linux/amd64", KnownCapabilities: map[string]bool{"system.info.read": true}})
	if len(issues) != 0 {
		t.Fatalf("unexpected issues: %v", issues)
	}
	if got.ID != m.ID {
		t.Fatal("decoded wrong manifest")
	}
}

func TestManifestSecurityRules(t *testing.T) {
	m := validManifest()
	m.ID = "core.fake"
	if issues := m.Validate(ValidateOptions{CoreVersion: "0.1.0"}); len(issues) == 0 {
		t.Fatal("non-builtin core namespace accepted")
	}
	m = validManifest()
	m.UI.Navigation.GroupID = "plugin.fake"
	if issues := m.Validate(ValidateOptions{CoreVersion: "0.1.0"}); len(issues) == 0 {
		t.Fatal("unknown official group accepted")
	}
	m = validManifest()
	m.UI.Navigation.Items[0].Route = "../escape"
	if issues := m.Validate(ValidateOptions{CoreVersion: "0.1.0"}); len(issues) == 0 {
		t.Fatal("path traversal route accepted")
	}
	m = validManifest()
	m.Entrypoints = map[string]string{"api": "bad function"}
	if issues := m.Validate(ValidateOptions{CoreVersion: "0.1.0"}); len(issues) == 0 {
		t.Fatal("invalid entrypoint accepted")
	}
	m = validManifest()
	if issues := m.Validate(ValidateOptions{CoreVersion: "9.0.0", KnownCapabilities: map[string]bool{}}); len(issues) == 0 {
		t.Fatal("unknown capability accepted")
	}
}

func TestCompareSemver(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.0.0", "1.0.0", 0}, {"1.1.0", "1.0.0", 1}, {"1.0.0", "1.0.1", -1},
		{"1.0.0-alpha", "1.0.0", -1}, {"1.0.0-alpha.2", "1.0.0-alpha.10", -1},
		{"2.0.0", "10.0.0", -1}, {"1.0.0-beta", "1.0.0-alpha", 1},
	}
	for _, c := range cases {
		if got := CompareSemver(c.a, c.b); got != c.want {
			t.Errorf("CompareSemver(%q,%q)=%d want %d", c.a, c.b, got, c.want)
		}
	}
}
