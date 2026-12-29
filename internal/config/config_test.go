package config

import "testing"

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
