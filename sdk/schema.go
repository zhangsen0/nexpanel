// Package sdk exposes the official NexPanel Host API schema and small helpers
// shared by the developer tooling. The schema file next to this package is the
// single machine-readable description of Host API capabilities and operations.
package sdk

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
)

// HostAPISchemaJSON is the embedded contents of host-api.schema.json.
//
//go:embed host-api.schema.json
var HostAPISchemaJSON []byte

// HostAPISchema is the parsed form of host-api.schema.json.
type HostAPISchema struct {
	SchemaVersion int          `json:"schema_version"`
	APIVersion    string       `json:"api_version"`
	Title         string       `json:"title"`
	Description   string       `json:"description"`
	CallForms     []HostCall   `json:"call_forms"`
	Permissions   Permissions  `json:"permissions"`
	Capabilities  []Capability `json:"capabilities"`
}

// HostCall describes one host-call form such as panel.core.invoke.
type HostCall struct {
	Name        string `json:"name"`
	Signature   string `json:"signature"`
	Description string `json:"description"`
}

// Permissions documents how capability grants work.
type Permissions struct {
	Model      string            `json:"model"`
	Note       string            `json:"note"`
	RiskLevels map[string]string `json:"risk_levels"`
}

// Capability is one capability in the schema.
type Capability struct {
	ID                   string   `json:"id"`
	Title                string   `json:"title"`
	Description          string   `json:"description"`
	Risk                 string   `json:"risk"`
	Platforms            []string `json:"platforms"`
	RequiresConfirmation bool     `json:"requires_confirmation"`
	// Provider marks capabilities that are implemented by a provider plugin
	// (declared through the manifest's provides field) rather than by core.
	// Core still owns their permission names, schema and approval checks.
	Provider   bool        `json:"provider,omitempty"`
	Operations []Operation `json:"operations"`
	Examples   []string    `json:"examples"`
}

// Operation is one structured operation of a capability.
type Operation struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	ArgsSchema  json.RawMessage `json:"args_schema"`
	Returns     string          `json:"returns"`
	ExampleArgs json.RawMessage `json:"example_args"`
	Errors      []string        `json:"errors"`
}

// LoadHostAPISchema parses and sanity checks the embedded schema.
func LoadHostAPISchema() (*HostAPISchema, error) {
	var s HostAPISchema
	if err := json.Unmarshal(HostAPISchemaJSON, &s); err != nil {
		return nil, fmt.Errorf("host-api.schema.json: %w", err)
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return &s, nil
}

// MustHostAPISchema returns the parsed embedded schema and panics on a broken
// schema. It is intended for CLI startup where a broken embedded asset is a
// build defect.
func MustHostAPISchema() *HostAPISchema {
	s, err := LoadHostAPISchema()
	if err != nil {
		panic(err)
	}
	return s
}

// Validate checks the structural invariants used by the developer CLI.
func (s *HostAPISchema) Validate() error {
	if s.SchemaVersion != 1 {
		return fmt.Errorf("host-api.schema.json: unsupported schema_version %d", s.SchemaVersion)
	}
	if s.APIVersion == "" {
		return fmt.Errorf("host-api.schema.json: missing api_version")
	}
	seen := map[string]bool{}
	for _, c := range s.Capabilities {
		if c.ID == "" {
			return fmt.Errorf("host-api.schema.json: capability with empty id")
		}
		if seen[c.ID] {
			return fmt.Errorf("host-api.schema.json: duplicate capability %q", c.ID)
		}
		seen[c.ID] = true
		switch c.Risk {
		case "low", "medium", "high":
		default:
			return fmt.Errorf("host-api.schema.json: capability %q has invalid risk %q", c.ID, c.Risk)
		}
		if len(c.Platforms) == 0 {
			return fmt.Errorf("host-api.schema.json: capability %q declares no platforms", c.ID)
		}
		if len(c.Operations) == 0 {
			return fmt.Errorf("host-api.schema.json: capability %q declares no operations", c.ID)
		}
		opSeen := map[string]bool{}
		for _, op := range c.Operations {
			if op.Name == "" {
				return fmt.Errorf("host-api.schema.json: capability %q has an unnamed operation", c.ID)
			}
			if opSeen[op.Name] {
				return fmt.Errorf("host-api.schema.json: capability %q has duplicate operation %q", c.ID, op.Name)
			}
			opSeen[op.Name] = true
		}
	}
	return nil
}

// KnownCapabilityIDs returns the set of capability ids in the schema.
func (s *HostAPISchema) KnownCapabilityIDs() map[string]bool {
	out := make(map[string]bool, len(s.Capabilities))
	for _, c := range s.Capabilities {
		out[c.ID] = true
	}
	return out
}

// ProviderCapabilityIDs returns the set of capability ids that may be
// provided by a provider plugin (those marked provider: true in the schema).
func (s *HostAPISchema) ProviderCapabilityIDs() map[string]bool {
	out := map[string]bool{}
	for _, c := range s.Capabilities {
		if c.Provider {
			out[c.ID] = true
		}
	}
	return out
}

// Capability looks up one capability by id.
func (s *HostAPISchema) Capability(id string) (*Capability, bool) {
	for i := range s.Capabilities {
		if s.Capabilities[i].ID == id {
			return &s.Capabilities[i], true
		}
	}
	return nil, false
}

// HostCallNames returns the set of documented host call names.
func (s *HostAPISchema) HostCallNames() map[string]bool {
	out := make(map[string]bool, len(s.CallForms))
	for _, c := range s.CallForms {
		out[c.Name] = true
	}
	return out
}

// CapabilityIDs returns all capability ids in stable sorted order.
func (s *HostAPISchema) CapabilityIDs() []string {
	ids := make([]string, 0, len(s.Capabilities))
	for _, c := range s.Capabilities {
		ids = append(ids, c.ID)
	}
	sort.Strings(ids)
	return ids
}
