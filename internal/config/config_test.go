package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSecurityDefaults(t *testing.T) {
	c := Default()
	if c.Listen != "127.0.0.1:7800" {
		t.Fatalf("default listen = %q", c.Listen)
	}
	if err := c.ValidateSecurity(); err != nil {
		t.Fatalf("loopback default rejected: %v", err)
	}
	c.Listen = "0.0.0.0:7800"
	if err := c.ValidateSecurity(); err == nil {
		t.Fatal("remote without TLS must be rejected")
	}
	c.TLSCert, c.TLSKey = "cert.pem", "key.pem"
	if err := c.ValidateSecurity(); err != nil {
		t.Fatalf("remote with TLS rejected: %v", err)
	}
	c.Listen = "127.0.0.1:7800"
	c.TLSKey = ""
	if err := c.ValidateSecurity(); err == nil {
		t.Fatal("cert without key must be rejected")
	}
}

func TestAllowPackageInstallDefaultAndExplicitFalse(t *testing.T) {
	if c := Default(); !c.AllowPackageInstall {
		t.Fatal("package install should be enabled by default")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "paneld.json")
	if err := os.WriteFile(path, []byte(`{"allow_package_install":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, created, err := Load(path)
	if err != nil || !created {
		t.Fatalf("load explicit false: created=%v err=%v", created, err)
	}
	if c.AllowPackageInstall {
		t.Fatal("explicit allow_package_install=false must be preserved")
	}
}

func TestNormalizeMigratesLegacyDefaultMirror(t *testing.T) {
	c := Default()
	c.Download.Proxies = []Proxy{{ID: "install-mirror", Prefix: "https://gh-proxy.org/", Enabled: true, Priority: 100}}
	c.Normalize()
	if len(c.Download.Proxies) != 1 || c.Download.Proxies[0].Prefix != DefaultDownloadProxyPrefix {
		t.Fatalf("legacy default mirror not migrated: %+v", c.Download.Proxies)
	}
	if len(c.Download.Proxies[0].Hosts) == 0 {
		t.Fatal("expected default github host scope after migration")
	}
	custom := Default()
	custom.Download.Proxies = []Proxy{{ID: "x", Prefix: "https://mirror.example.com/", Enabled: true, Priority: 1}}
	custom.Normalize()
	if custom.Download.Proxies[0].Prefix != "https://mirror.example.com/" {
		t.Fatal("custom mirror prefix must not be modified")
	}
}
