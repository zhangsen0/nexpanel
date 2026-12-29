//go:build windows

package windows

import (
	"context"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

func TestWindowsSkeleton(t *testing.T) {
	a := New(Options{})
	if a == nil {
		t.Fatal("New returned nil")
	}
	ctx := context.Background()
	id, e := a.Identity(ctx)
	if e != nil || id.OS != "windows" {
		t.Fatalf("identity = %+v, %v", id, e)
	}
	rep, e := a.Capabilities(ctx)
	if e != nil {
		t.Fatal(e)
	}
	for _, key := range contract.AllCapabilityKeys() {
		if _, ok := rep.Capabilities[key]; !ok {
			t.Errorf("missing capability %q", key)
		}
	}
	if !rep.Capabilities[contract.CapFilesystemRead].Supported {
		t.Error("filesystem.read should be supported")
	}
	if rep.Capabilities[contract.CapProcessList].Supported {
		t.Error("process.list should be unsupported")
	}
	if _, e := a.Metrics(ctx); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("metrics = %v", e)
	}
}
