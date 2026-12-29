// Package bootstrap prepares directories, the config file and the single
// instance lock before the core starts.
package bootstrap

import (
	"os"
	"path/filepath"
	"runtime"

	"github.com/zhangsen0/nexpanel/internal/config"
)

// DefaultConfigPath returns the platform default config file path.
func DefaultConfigPath() string {
	if runtime.GOOS == "windows" {
		base := os.Getenv("ProgramData")
		if base == "" {
			base = `C:\ProgramData`
		}
		return filepath.Join(base, "NexPanel", "config", "paneld.json")
	}
	return "/etc/nexpanel/paneld.json"
}

// Prepare ensures config/data/log directories exist with private permissions
// and writes a default config file if none exists.
func Prepare(cfgPath string, c *config.Config) (createdConfig bool, err error) {
	if cfgPath == "" {
		cfgPath = DefaultConfigPath()
	}
	if c.ConfigDir == "" {
		c.ConfigDir = filepath.Dir(cfgPath)
	}
	c.Normalize()
	for _, dir := range []string{c.ConfigDir, c.DataDir, c.LogDir,
		filepath.Join(c.DataDir, "plugins"), filepath.Join(c.DataDir, "updates"),
		filepath.Join(c.DataDir, "jobs"), filepath.Join(c.DataDir, "market"),
		filepath.Join(c.DataDir, "tmp")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return false, err
		}
	}
	created, err := config.WriteDefault(cfgPath, *c)
	return created, err
}
