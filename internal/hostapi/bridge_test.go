package hostapi

import "testing"

func TestHostAllowedWildcard(t *testing.T) {
	if !hostAllowed("anything.example.com", []string{"*"}) {
		t.Fatal("wildcard allowed_hosts should allow any host")
	}
	if !hostAllowed("sub.example.com", []string{"*.example.com"}) {
		t.Fatal("subdomain wildcard should match subdomains")
	}
	if hostAllowed("example.com", []string{"*.example.com"}) {
		t.Fatal("subdomain wildcard should not match the bare domain")
	}
	if hostAllowed("evil.example.org", []string{"*.example.com"}) {
		t.Fatal("unrelated host must be rejected")
	}
	if !hostAllowed("api.example.com", []string{"api.example.com."}) {
		t.Fatal("trailing dot should match")
	}
}
