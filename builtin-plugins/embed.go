// Package builtin embeds the signed-in-core plugins. They are ordinary
// manifest + NVM packages and go through the same verifier, VM and Host API
// as market plugins; the only difference is that their code is trusted and
// cannot be uninstalled.
package builtin

import (
	"embed"
	"encoding/json"
	"io/fs"
	"sort"

	"github.com/zhangsen0/nexpanel/internal/plugin/manager"
	"github.com/zhangsen0/nexpanel/internal/plugin/manifest"
	"github.com/zhangsen0/nexpanel/internal/rbac"
)

//go:embed backup-service container-service dashboard database-service file-manager plugin-center process-manager task-center user-service
var content embed.FS

// Provider supplies the builtin plugin packages to the plugin manager.
type Provider struct {
	CoreVersion string
	Platform    string
	KnownCaps   map[string]bool
}

var ids = []string{
	"backup-service", "container-service", "dashboard", "database-service",
	"file-manager", "plugin-center", "process-manager", "task-center", "user-service",
}

func (p Provider) Builtins() ([]manager.Builtin, error) {
	out := make([]manager.Builtin, 0, len(ids))
	for _, dir := range ids {
		sub, err := fs.Sub(content, dir)
		if err != nil {
			return nil, err
		}
		raw, err := fs.ReadFile(sub, "plugin.json")
		if err != nil {
			return nil, err
		}
		m, issues := manifest.Validate(raw, manifest.ValidateOptions{
			CoreVersion: p.CoreVersion, Platform: p.Platform,
			KnownCapabilities:    p.KnownCaps,
			ProviderCapabilities: rbac.ProviderSet(),
			Builtin:              true,
		})
		if len(issues) > 0 {
			return nil, issues
		}
		mod, err := fs.ReadFile(sub, "module.nvm")
		if err != nil {
			return nil, err
		}
		out = append(out, manager.Builtin{Manifest: *m, Module: mod, FS: sub})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Manifest.ID < out[j].Manifest.ID })
	return out, nil
}

// JSON is a small helper used by tests to inspect embedded package metadata.
func JSON(id string) (json.RawMessage, error) {
	sub, err := fs.Sub(content, id)
	if err != nil {
		return nil, err
	}
	return fs.ReadFile(sub, "plugin.json")
}
