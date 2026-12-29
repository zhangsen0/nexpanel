package manifest

import (
	"encoding/json"
	"strings"
	"testing"
)

func providerManifest() Manifest {
	m := validManifest()
	m.ID = "example.provider"
	m.Entrypoints = map[string]string{"api": "handle", "provide": "provide"}
	m.Provides = []ProvidedCapability{{
		Capability: "container.read", Version: "1.0.0", Entrypoint: "provide",
		Operations: []string{"status", "list"},
	}}
	return m
}

func consumerManifest() Manifest {
	m := validManifest()
	m.ID = "example.consumer"
	m.Capabilities = []string{"system.info.read", "container.read"}
	m.Requires = []CapabilityRequirement{{Capability: "container.read", Version: "1.0.0"}}
	return m
}

func providerValidateOptions() ValidateOptions {
	return ValidateOptions{
		CoreVersion: "0.1.0", Platform: "linux/amd64",
		KnownCapabilities: map[string]bool{
			"system.info.read": true, "container.read": true, "container.control": true,
		},
		ProviderCapabilities: map[string]bool{"container.read": true, "container.control": true},
	}
}

func TestValidProvidesAndRequires(t *testing.T) {
	for _, m := range []Manifest{providerManifest(), consumerManifest()} {
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		got, issues := Validate(raw, providerValidateOptions())
		if len(issues) != 0 {
			t.Fatalf("%s: unexpected issues: %v", m.ID, issues)
		}
		if len(m.Provides) > 0 {
			if len(got.Provides) != 1 || got.Provides[0].Entrypoint != "provide" {
				t.Fatalf("provides did not round-trip: %+v", got.Provides)
			}
			if p, ok := got.Provided("container.read"); !ok || p.Version != "1.0.0" {
				t.Fatalf("Provided helper = %+v, %v", p, ok)
			}
		}
		if len(m.Requires) > 0 {
			if len(got.Requires) != 1 || got.Requires[0].Version != "1.0.0" {
				t.Fatalf("requires did not round-trip: %+v", got.Requires)
			}
		}
	}
}

func TestProvidesValidation(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*ProvidedCapability)
	}{
		{"bad capability", func(p *ProvidedCapability) { p.Capability = "BadCap" }},
		{"bad version", func(p *ProvidedCapability) { p.Version = "1.0" }},
		{"empty entrypoint", func(p *ProvidedCapability) { p.Entrypoint = "" }},
		{"unknown entrypoint", func(p *ProvidedCapability) { p.Entrypoint = "missing" }},
		{"empty operations", func(p *ProvidedCapability) { p.Operations = nil }},
		{"bad operation", func(p *ProvidedCapability) { p.Operations = []string{"Status"} }},
		{"duplicate operation", func(p *ProvidedCapability) { p.Operations = []string{"status", "status"} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := providerManifest()
			tc.mutate(&m.Provides[0])
			if issues := m.Validate(providerValidateOptions()); len(issues) == 0 {
				t.Fatalf("accepted invalid provides: %+v", m.Provides[0])
			}
		})
	}
}

func TestProvidesMembershipAndDuplicates(t *testing.T) {
	m := providerManifest()
	m.Provides[0].Capability = "container.control"
	opts := providerValidateOptions()
	opts.ProviderCapabilities = map[string]bool{"container.read": true}
	if issues := m.Validate(opts); len(issues) == 0 {
		t.Fatal("accepted provided capability outside provider set")
	}

	m = providerManifest()
	m.Provides = append(m.Provides, m.Provides[0])
	if issues := m.Validate(providerValidateOptions()); len(issues) == 0 {
		t.Fatal("accepted duplicate provided capability")
	}

	// Provider manifests must not list their own provided capability as an
	// approved capability without a matching requirement, and self-requires
	// are rejected.
	m = providerManifest()
	m.Capabilities = append(m.Capabilities, "container.read")
	if issues := m.Validate(providerValidateOptions()); len(issues) == 0 {
		t.Fatal("accepted provided capability in capabilities without requires")
	}
	m.Requires = []CapabilityRequirement{{Capability: "container.read", Version: "1.0.0"}}
	if issues := m.Validate(providerValidateOptions()); len(issues) == 0 {
		t.Fatal("accepted self-require")
	}
}

func TestRequiresValidation(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Manifest)
	}{
		{"bad capability", func(m *Manifest) { m.Requires[0].Capability = "Bad" }},
		{"empty version", func(m *Manifest) { m.Requires[0].Version = "" }},
		{"bad version", func(m *Manifest) { m.Requires[0].Version = "1.0" }},
		{"missing approval", func(m *Manifest) {
			m.Capabilities = []string{"system.info.read"}
		}},
		{"duplicate", func(m *Manifest) {
			m.Requires = append(m.Requires, m.Requires[0])
		}},
		{"not a provider capability", func(m *Manifest) {
			m.Requires = append(m.Requires, CapabilityRequirement{
				Capability: "system.info.read", Version: "1.0.0",
			})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := consumerManifest()
			tc.mutate(&m)
			if issues := m.Validate(providerValidateOptions()); len(issues) == 0 {
				t.Fatalf("accepted invalid requires: %+v", m.Requires)
			}
		})
	}
}

func TestProviderCapabilityNeedsRequires(t *testing.T) {
	m := consumerManifest()
	m.Requires = nil
	issues := m.Validate(providerValidateOptions())
	if len(issues) == 0 {
		t.Fatal("accepted provider capability in capabilities without requires")
	}
	if !strings.Contains(issues.Error(), "requires") {
		t.Fatalf("unexpected issue message: %v", issues)
	}
}

func TestProviderFieldsBackwardCompatible(t *testing.T) {
	m := validManifest()
	if issues := m.Validate(providerValidateOptions()); len(issues) != 0 {
		t.Fatalf("existing manifest rejected with provider set: %v", issues)
	}
	if issues := m.Validate(ValidateOptions{CoreVersion: "0.1.0"}); len(issues) != 0 {
		t.Fatalf("existing manifest rejected without provider set: %v", issues)
	}
	// Nil ProviderCapabilities skips only the provider-set membership checks;
	// provides/requires shape checks still run.
	m = providerManifest()
	m.Provides[0].Operations = nil
	if issues := m.Validate(ValidateOptions{CoreVersion: "0.1.0"}); len(issues) == 0 {
		t.Fatal("accepted malformed provides with nil provider set")
	}
}

func TestCapabilitySatisfies(t *testing.T) {
	cases := []struct {
		provider, required string
		want               bool
	}{
		{"1.0.0", "", true},
		{"1.0.0", "1.0.0", true},
		{"1.1.0", "1.0.0", true},
		{"2.0.0", "1.9.9", true},
		{"1.0.0", "1.0.1", false},
		{"1.0.0-alpha", "1.0.0", false},
		{"1.0.0", "1.0.0-alpha", true},
		{"", "1.0.0", false},
		{"1.0.0", "1.0", false},
	}
	for _, c := range cases {
		if got := CapabilitySatisfies(c.provider, c.required); got != c.want {
			t.Errorf("CapabilitySatisfies(%q,%q)=%v want %v", c.provider, c.required, got, c.want)
		}
	}
}
