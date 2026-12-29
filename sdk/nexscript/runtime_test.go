package nexscript

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/plugin/nvm"
)

func validateModule(t *testing.T, m *nvm.Module) {
	t.Helper()
	if err := nvm.Validate(m); err != nil {
		t.Fatalf("module invalid: %v", err)
	}
}

func runModule(t *testing.T, src, fn string, host nvm.HostCall, args ...nvm.Value) nvm.Value {
	t.Helper()
	mod, err := Compile([]byte(src), "test.nxs")
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	validateModule(t, mod)
	vm, err := nvm.New(mod, nvm.DefaultLimits(), host)
	if err != nil {
		t.Fatalf("new vm: %v", err)
	}
	if args == nil {
		args = nil
	}
	out, verr := vm.Call(context.Background(), fn, args)
	if verr != nil {
		t.Fatalf("call %s: %v", fn, verr)
	}
	return out
}

func TestEncodeDecodeRoundTrip(t *testing.T) {
	m := mustCompile(t, `
export fn f(a: int, b: int) -> int {
    if (a > b) { return a - b; }
    return b - a;
}
`).Module
	validateModule(t, m)
	raw, err := nvm.Encode(m)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	dec, err := nvm.Decode(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if err := nvm.Validate(dec); err != nil {
		t.Fatalf("decoded module invalid: %v", err)
	}
	if !reflect.DeepEqual(m.Functions, dec.Functions) {
		t.Fatalf("functions differ after round trip")
	}
	if len(dec.SourceMap) == 0 || dec.SourceMap[0].File != "main.nxs" {
		t.Fatalf("source map lost in round trip: %+v", dec.SourceMap)
	}
}

func TestRuntimeArithmeticAndControlFlow(t *testing.T) {
	src := `
export fn calc(a: int, b: int) -> int {
    let c = a + b * 2;
    return c - 1;
}
export fn check(n: int) -> string {
    if (n > 10 && n < 100) {
        return "big";
    } else if (n == 0) {
        return "zero";
    } else {
        return "small";
    }
}
export fn sum_until(limit: int) -> int {
    let i = 0;
    let total = 0;
    while (i < limit) {
        i = i + 1;
        if (i == 2) { continue; }
        if (i > 4) { break; }
        total = total + i;
    }
    return total;
}
export fn fact(n: int) -> int {
    if (n <= 1) { return 1; }
    return n * fact(n - 1);
}
export fn logic(a: bool, b: bool) -> bool {
    if (a || b) { return !(false && a); }
    return a && b;
}
`
	cases := []struct {
		fn   string
		args []nvm.Value
		want nvm.Value
	}{
		{"calc", []nvm.Value{nvm.Int(3), nvm.Int(4)}, nvm.Int(10)},
		{"check", []nvm.Value{nvm.Int(50)}, nvm.String("big")},
		{"check", []nvm.Value{nvm.Int(0)}, nvm.String("zero")},
		{"check", []nvm.Value{nvm.Int(5)}, nvm.String("small")},
		{"sum_until", []nvm.Value{nvm.Int(10)}, nvm.Int(8)},
		{"fact", []nvm.Value{nvm.Int(5)}, nvm.Int(120)},
		{"fact", []nvm.Value{nvm.Int(0)}, nvm.Int(1)},
		{"logic", []nvm.Value{nvm.Bool(true), nvm.Bool(false)}, nvm.Bool(true)},
		{"logic", []nvm.Value{nvm.Bool(false), nvm.Bool(false)}, nvm.Bool(false)},
	}
	for _, tc := range cases {
		got := runModule(t, src, tc.fn, nil, tc.args...)
		if got.Kind != tc.want.Kind || got.Int != tc.want.Int || got.Str != tc.want.Str || got.Bool != tc.want.Bool {
			t.Fatalf("%s(%v) = %+v, want %+v", tc.fn, tc.args, got, tc.want)
		}
	}
}

func TestRuntimeContainersAndStrings(t *testing.T) {
	src := `
export fn demo(flag: bool) -> map {
    let items = [1, 2, 3];
    let first = items[0];
    let cfg = {"name": "demo", "enabled": flag};
    let n = cfg.name;
    let s = "hello " + n + "!";
    let ok = len(items) == 3;
    cfg.count = 2;
    items[1] = 20;
    return {"first": first, "label": s, "ok": ok, "cfg": cfg, "items": items, "missing": cfg.nope};
}
export fn upper_len(s: string) -> int {
    return len(s);
}
`
	out := runModule(t, src, "demo", nil, nvm.Bool(true))
	m := out.Map
	if m == nil {
		t.Fatalf("result is not a map: %+v", out)
	}
	if m["first"].Int != 1 || m["label"].Str != "hello demo!" || !m["ok"].Bool {
		t.Fatalf("unexpected result: %+v", out.Interface())
	}
	if m["cfg"].Map["count"].Int != 2 || !m["cfg"].Map["enabled"].Bool {
		t.Fatalf("map assignment failed: %+v", m["cfg"].Interface())
	}
	if len(m["items"].List) != 3 || m["items"].List[1].Int != 20 {
		t.Fatalf("list index assignment failed: %+v", m["items"].Interface())
	}
	if m["missing"].Kind != nvm.KindNull {
		t.Fatalf("missing map key should be null, got %+v", m["missing"])
	}
	if got := runModule(t, src, "upper_len", nil, nvm.String("héllo")); got.Int != 5 {
		t.Fatalf("rune length = %d, want 5", got.Int)
	}
}

func TestRuntimeHostCalls(t *testing.T) {
	src := `
import panel.core

export fn get_dashboard() -> Result {
    let info = panel.core.invoke("system.info.read", "identity", {});
    let metrics = panel.core.invoke("system.metrics.read", "metrics", {});
    let tasks = panel.core.invoke("tasks.read", "list", {"limit": 5});
    let extra = panel.future.thing(7);
    return {"identity": info, "metrics": metrics, "tasks": tasks, "extra": extra};
}
`
	var calls []string
	host := func(ctx context.Context, name string, args []nvm.Value) (nvm.Value, *errs.Error) {
		calls = append(calls, name)
		switch name {
		case "panel.core.invoke":
			switch args[0].Str {
			case "system.info.read":
				return nvm.Map(map[string]nvm.Value{"panel": nvm.String("nexpanel")}), nil
			case "system.metrics.read":
				return nvm.Map(map[string]nvm.Value{"cpu": nvm.Int(3)}), nil
			case "tasks.read":
				return nvm.List([]nvm.Value{nvm.Map(map[string]nvm.Value{"id": nvm.String("job-1")})}), nil
			}
		case "panel.future.thing":
			return nvm.Int(args[0].Int + 1), nil
		}
		return nvm.Null(), errs.New(errs.PluginHostDenied, "denied")
	}
	out := runModule(t, src, "get_dashboard", host)
	if len(calls) != 4 || calls[0] != "panel.core.invoke" || calls[3] != "panel.future.thing" {
		t.Fatalf("unexpected host calls: %v", calls)
	}
	if out.Map["identity"].Map["panel"].Str != "nexpanel" || out.Map["extra"].Int != 8 {
		t.Fatalf("unexpected result: %+v", out.Interface())
	}
}

func TestRuntimeHostErrorPropagates(t *testing.T) {
	src := `
export fn fail() -> any {
    return panel.storage.get("ns", "missing");
}
`
	host := func(ctx context.Context, name string, args []nvm.Value) (nvm.Value, *errs.Error) {
		return nvm.Null(), errs.New(errs.PluginHostDenied, "not approved")
	}
	mod, err := Compile([]byte(src), "test.nxs")
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	vm, err := nvm.New(mod, nvm.DefaultLimits(), host)
	if err != nil {
		t.Fatalf("new vm: %v", err)
	}
	_, verr := vm.Call(context.Background(), "fail", nil)
	if verr == nil {
		t.Fatal("expected host error to propagate")
	}
	var e *errs.Error
	if !errors.As(verr, &e) || e.Code != errs.PluginHostDenied {
		t.Fatalf("unexpected error: %v", verr)
	}
}
