//go:build windows

package osadapter

import (
	"context"
	"testing"
)

func TestNewOnWindows(t *testing.T) {
	a := New(Options{})
	if a == nil {
		t.Fatal("New returned nil")
	}
	id, e := a.Identity(context.Background())
	if e != nil {
		t.Fatalf("Identity: %v", e)
	}
	if id.OS != "windows" {
		t.Fatalf("identity = %+v", id)
	}
	rep, e := a.Capabilities(context.Background())
	if e != nil || rep.Capabilities["filesystem.read"].Supported != true {
		t.Fatalf("capabilities = %+v, %v", rep, e)
	}
}
