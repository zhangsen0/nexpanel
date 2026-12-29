package osadapter

import (
	"context"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/osadapter/mock"
)

// The mock implementation must satisfy the frozen adapter contract directly.
var _ Adapter = (*mock.Adapter)(nil)

func TestMockSatisfiesFrozenAdapter(t *testing.T) {
	a := mock.New(mock.Options{Profile: "linux-debian"})
	defer a.Close()
	id, e := a.Identity(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	if id.Distro != "debian" {
		t.Fatalf("distro = %q", id.Distro)
	}
	var asAdapter Adapter = a
	rep, e := asAdapter.Capabilities(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	if rep.Capabilities["system.metrics"].Supported != true {
		t.Fatalf("mock capabilities = %+v", rep.Capabilities["system.metrics"])
	}
}
