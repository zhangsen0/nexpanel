// Package config loads the small JSON configuration file and resolves data
// directories. It deliberately has no third-party config dependency.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	ProductName   = "NexPanel"
	DefaultListen = "127.0.0.1:7800"
)

// Version is the running NexPanel core version. Release builds override it
// with -ldflags "-X github.com/zhangsen0/nexpanel/internal/config.Version=<tag>".
var Version = "0.1.0"

type Proxy struct {
	ID       string `json:"id"`
	Prefix   string `json:"prefix"`
	Enabled  bool   `json:"enabled"`
	Priority int    `json:"priority"`
	// Hosts optionally restricts this prefix proxy to matching hosts (exact
	// or subdomain suffix). Empty means all hosts.
	Hosts []string `json:"hosts,omitempty"`
	// Optional Basic auth credentials for the prefix proxy.
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}

// DefaultDownloadProxyPrefix is the built-in GitHub download accelerator.
const DefaultDownloadProxyPrefix = "https://v4.gh-proxy.org/${url}"

type Download struct {
	MaxConcurrent       int     `json:"max_concurrent"`
	TimeoutSeconds      int     `json:"timeout_seconds"`
	MaxRedirects        int     `json:"max_redirects"`
	MaxPackageBytes     int64   `json:"max_package_bytes"`
	AllowDirectFallback bool    `json:"allow_direct_fallback"`
	Proxies             []Proxy `json:"proxies"`
	// AllowedHosts/TrustedHosts are explicit exception lists for enterprise
	// or self-hosted mirrors. TrustedHosts may resolve to private addresses.
	AllowedHosts []string `json:"allowed_hosts,omitempty"`
	TrustedHosts []string `json:"trusted_hosts,omitempty"`
	// CAFile optionally adds a private CA bundle for internal mirrors. System
	// roots are still used; certificate verification can never be disabled.
	CAFile string `json:"ca_file,omitempty"`
	// HTTPProxy is an explicit standard HTTP CONNECT proxy for network
	// acceleration. Environment proxy variables are ignored.
	HTTPProxy string `json:"http_proxy,omitempty"`
}

// HTTPProfile is an administrator-granted outbound HTTP profile for plugins.
// Plugins can only use a profile that explicitly lists their plugin id.
type HTTPProfile struct {
	AllowedPlugins []string `json:"allowed_plugins"`
	AllowedHosts   []string `json:"allowed_hosts"`
	MaxBytes       int64    `json:"max_bytes,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
	AllowPrivate   bool     `json:"allow_private,omitempty"`
}

// HTTPProfiles is a named collection of outbound HTTP profiles.
type HTTPProfiles = map[string]HTTPProfile

type Config struct {
	// ConfigPath records where this config was loaded from (not serialized).
	ConfigPath     string   `json:"-"`
	Listen         string   `json:"listen"`
	TLSCert        string   `json:"tls_cert,omitempty"`
	TLSKey         string   `json:"tls_key,omitempty"`
	ConfigDir      string   `json:"config_dir,omitempty"`
	DataDir        string   `json:"data_dir,omitempty"`
	LogDir         string   `json:"log_dir,omitempty"`
	AllowedOrigins []string `json:"allowed_origins,omitempty"`
	TrustedProxies []string `json:"trusted_proxies,omitempty"`
	// FileRoots are roots the builtin file manager may access. Other plugins
	// get access only when explicitly listed in PluginFileRoots.
	FileRoots       []string            `json:"file_roots,omitempty"`
	PluginFileRoots map[string][]string `json:"plugin_file_roots,omitempty"`
	// AllowPackageInstall enables the package.install capability used by
	// plugins such as the PHP package installer. Enabled by default so the
	// plugin UI works out of the box; administrators can set it to false in
	// paneld.json to disable package installation.
	AllowPackageInstall bool                   `json:"allow_package_install"`
	Download            Download               `json:"download"`
	HTTPProfiles        map[string]HTTPProfile `json:"http_profiles,omitempty"`
	// MarketSources are seed sources used on first run. The official source is
	// added automatically when this is empty.
	MarketSources      []json.RawMessage `json:"market_sources,omitempty"`
	SessionIdleMinutes int               `json:"session_idle_minutes,omitempty"`
	MaxJSONBodyBytes   int64             `json:"max_json_body_bytes,omitempty"`
	AuditMemoryLimit   int               `json:"audit_memory_limit,omitempty"`
	JobLogLimitBytes   int64             `json:"job_log_limit_bytes,omitempty"`
	// MemoryLimitBytes is a soft Go runtime memory limit. It is not a security
	// boundary and does not replace per-call NVM quotas.
	MemoryLimitBytes int64 `json:"memory_limit_bytes,omitempty"`
	// OfficialMarketURL and keys are build defaults. The release pipeline can
	// set them with -ldflags; the default points at the public repository.
	OfficialMarketRepo string `json:"official_market_repo,omitempty"`
	OfficialMarketRef  string `json:"official_market_ref,omitempty"`
	OfficialTrustKeyID string `json:"official_trust_key_id,omitempty"`
	OfficialPublicKey  string `json:"official_public_key,omitempty"`
	// UpdateMetadataURL points at the signed update metadata JSON. It uses
	// the same GitHub raw source strategy as the plugin market.
	UpdateMetadataURL string `json:"update_metadata_url,omitempty"`
	UpdateChannel     string `json:"update_channel,omitempty"`
	UpdateTrustKeyID  string `json:"update_trust_key_id,omitempty"`
	UpdatePublicKey   string `json:"update_public_key,omitempty"`
}

// Default returns platform appropriate default paths.
func Default() Config {
	c := Config{
		Listen: DefaultListen,
		Download: Download{
			MaxConcurrent: 1, TimeoutSeconds: 180, MaxRedirects: 5,
			MaxPackageBytes: 512 * 1024 * 1024, AllowDirectFallback: true,
			Proxies: []Proxy{{
				ID: "gh-proxy", Prefix: DefaultDownloadProxyPrefix,
				Enabled: true, Priority: 10,
				Hosts: []string{"github.com", "githubusercontent.com"},
			}},
		},
		AllowPackageInstall: true,
		SessionIdleMinutes:  30,
		MaxJSONBodyBytes:    4 * 1024 * 1024,
		AuditMemoryLimit:    2000,
		JobLogLimitBytes:    8 * 1024 * 1024,
		MemoryLimitBytes:    64 * 1024 * 1024,
		OfficialMarketRepo:  "https://github.com/zhangsen0/nexpanel-plugins",
		OfficialMarketRef:   "main",
		OfficialTrustKeyID:  "nexpanel-2026",
		// Public half of the release signing key. The private key never ships
		// in the repository or binary. Replace with the production key in the
		// release pipeline via -ldflags or config.
		OfficialPublicKey: "cjlvnljOCotcA+TssG0NvIX16D+CKbK4o8xNyWoBUwU=",
		UpdateMetadataURL: "https://raw.githubusercontent.com/zhangsen0/nexpanel/main/updates/stable.json",
		UpdateChannel:     "stable",
		UpdateTrustKeyID:  "nexpanel-2026",
		UpdatePublicKey:   "cjlvnljOCotcA+TssG0NvIX16D+CKbK4o8xNyWoBUwU=",
	}
	if runtime.GOOS == "windows" {
		base := os.Getenv("ProgramData")
		if base == "" {
			base = `C:\ProgramData`
		}
		c.ConfigDir = filepath.Join(base, "NexPanel", "config")
		c.DataDir = filepath.Join(base, "NexPanel", "data")
		c.LogDir = filepath.Join(base, "NexPanel", "logs")
		c.FileRoots = []string{`C:\`}
	} else {
		c.ConfigDir = "/etc/nexpanel"
		c.DataDir = "/var/lib/nexpanel"
		c.LogDir = "/var/log/nexpanel"
		c.FileRoots = []string{"/"}
	}
	return c
}

// Load reads a JSON config file. A missing file returns defaults and
// created=false; the caller may choose to write a default file.
func Load(path string) (c Config, created bool, err error) {
	c = Default()
	c.ConfigPath = path
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, false, fmt.Errorf("parse config: %w", err)
	}
	// Unless explicitly set, the config directory is where the config file
	// lives. This keeps non-root/test deployments self-contained.
	var keys map[string]json.RawMessage
	if json.Unmarshal(b, &keys) == nil {
		if _, ok := keys["config_dir"]; !ok {
			c.ConfigDir = filepath.Dir(path)
		}
	}
	c.Normalize()
	return c, true, nil
}

// Save writes the config atomically with 0600 permissions.
func Save(path string, c Config) error {
	if path == "" {
		return fmt.Errorf("config path is empty")
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".paneld.json.*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// Normalize fills zero values. It never lowers explicit security settings.
func (c *Config) Normalize() {
	if c.Listen == "" {
		c.Listen = DefaultListen
	}
	if c.ConfigDir == "" || c.DataDir == "" || c.LogDir == "" {
		d := Default()
		if c.ConfigDir == "" {
			c.ConfigDir = d.ConfigDir
		}
		if c.DataDir == "" {
			c.DataDir = d.DataDir
		}
		if c.LogDir == "" {
			c.LogDir = d.LogDir
		}
	}
	if c.Download.Proxies == nil {
		c.Download.Proxies = []Proxy{{
			ID: "gh-proxy", Prefix: DefaultDownloadProxyPrefix,
			Enabled: true, Priority: 10,
			Hosts: []string{"github.com", "githubusercontent.com"},
		}}
	}
	// Migrate the legacy default mirror prefix (gh-proxy.org) to the new
	// default v4.gh-proxy.org/${url} form while leaving custom prefixes alone.
	for i := range c.Download.Proxies {
		pr := &c.Download.Proxies[i]
		trimmed := strings.TrimSuffix(strings.TrimSpace(pr.Prefix), "/")
		if trimmed == "https://gh-proxy.org" {
			pr.Prefix = DefaultDownloadProxyPrefix
			if len(pr.Hosts) == 0 {
				pr.Hosts = []string{"github.com", "githubusercontent.com"}
			}
		}
	}
	if c.Download.MaxConcurrent <= 0 {
		c.Download.MaxConcurrent = 1
	}
	if c.Download.MaxConcurrent > 4 {
		c.Download.MaxConcurrent = 4
	}
	if c.Download.TimeoutSeconds <= 0 {
		c.Download.TimeoutSeconds = 180
	}
	if c.Download.MaxRedirects <= 0 {
		c.Download.MaxRedirects = 5
	}
	if c.Download.MaxPackageBytes <= 0 || c.Download.MaxPackageBytes > 512*1024*1024 {
		c.Download.MaxPackageBytes = 512 * 1024 * 1024
	}
	if c.SessionIdleMinutes <= 0 {
		c.SessionIdleMinutes = 30
	}
	if c.MaxJSONBodyBytes <= 0 || c.MaxJSONBodyBytes > 4*1024*1024 {
		c.MaxJSONBodyBytes = 4 * 1024 * 1024
	}
	if c.AuditMemoryLimit <= 0 {
		c.AuditMemoryLimit = 2000
	}
	if c.JobLogLimitBytes <= 0 {
		c.JobLogLimitBytes = 8 * 1024 * 1024
	}
	if c.MemoryLimitBytes < 16*1024*1024 {
		c.MemoryLimitBytes = 64 * 1024 * 1024
	}
	if c.OfficialMarketRef == "" {
		c.OfficialMarketRef = "main"
	}
	if c.UpdateChannel == "" {
		c.UpdateChannel = "stable"
	}
}

// WriteDefault writes a config file if it does not exist, with 0600 perms.
func WriteDefault(path string, c Config) (bool, error) {
	if _, err := os.Stat(path); err == nil {
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return false, err
	}
	b = append(b, '\n')
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return false, nil
		}
		return false, err
	}
	defer f.Close()
	if _, err := f.Write(b); err != nil {
		return false, err
	}
	return true, f.Sync()
}

// ValidateSecurity enforces the default loopback rule and HTTPS requirement
// for remote listeners.
func (c Config) ValidateSecurity() error {
	host := c.Listen
	if h, _, ok := splitHostPort(c.Listen); ok {
		host = h
	}
	loopback := host == "127.0.0.1" || host == "::1" || host == "localhost"
	if !loopback {
		if c.TLSCert == "" || c.TLSKey == "" {
			return fmt.Errorf("refusing to listen on non-loopback %q without tls_cert and tls_key", host)
		}
	}
	if (c.TLSCert == "") != (c.TLSKey == "") {
		return fmt.Errorf("tls_cert and tls_key must be set together")
	}
	return nil
}

func splitHostPort(s string) (host, port string, ok bool) {
	i := strings.LastIndex(s, ":")
	if i < 0 {
		return s, "", false
	}
	return strings.Trim(s[:i], "[]"), s[i+1:], true
}
