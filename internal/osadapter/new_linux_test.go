//go:build linux

package osadapter

import (
	"context"
	"testing"
)

func TestNewOnLinux(t *testing.T) {
	a := New(Options{})
	if a == nil {
		t.Fatal("New returned nil")
	}
	id, e := a.Identity(context.Background())
	if e != nil {
		t.Fatalf("Identity: %v", e)
	}
	if id.OS != "linux" || id.Arch == "" || id.Hostname == "" {
		t.Fatalf("identity = %+v", id)
	}
	rep, e := a.Capabilities(context.Background())
	if e != nil {
		t.Fatalf("Capabilities: %v", e)
	}
	if rep.OS != "linux" || len(rep.Capabilities) == 0 {
		t.Fatalf("capabilities = %+v", rep)
	}
	if _, e := a.Metrics(context.Background()); e != nil {
		t.Fatalf("Metrics: %v", e)
	}
}
