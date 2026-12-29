package nexscript

import (
	"encoding/binary"
	"errors"
	"strings"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/plugin/nvm"
)

func mustCompile(t *testing.T, src string) *Result {
	t.Helper()
	res, err := CompileSources([]Source{{Name: "main.nxs", Content: []byte(src)}})
	if err != nil {
		t.Fatalf("compile failed: %v", err)
	}
	if res.Module == nil {
		t.Fatal("nil module")
	}
	return res
}

func function(t *testing.T, m *nvm.Module, name string) nvm.Function {
	t.Helper()
	for _, f := range m.Functions {
		if f.Name == name {
			return f
		}
	}
	t.Fatalf("function %q not found", name)
	return nvm.Function{}
}

func TestArithmetic(t *testing.T) {
	res := mustCompile(t, `
export fn calc(a: int, b: int) -> int {
    let c = a + b * 2;
    return c - 1;
}
`)
	fn := function(t, res.Module, "calc")
	if fn.Args != 2 || fn.Locals != 3 {
		t.Fatalf("args=%d locals=%d, want 2/3", fn.Args, fn.Locals)
	}
	if res.Module.Exports["calc"] != 0 {
		t.Fatalf("calc not exported: %v", res.Module.Exports)
	}
	if code := fn.Code; len(code) == 0 || code[len(code)-1] != nvm.OpRet {
		t.Fatalf("function does not end with RET: %x", fn.Code)
	}
	// Sequence must include LOAD a, LOAD b, I64 2, MUL, ADD, store c, ...
	want := []byte{nvm.OpLoadLocal, 0x00, 0x00, nvm.OpLoadLocal, 0x00, 0x01, nvm.OpConstI64}
	if !containsBytes(fn.Code, want) {
		t.Fatalf("arithmetic prologue missing in %x", fn.Code)
	}
	if !containsBytes(fn.Code, []byte{nvm.OpMul, nvm.OpAdd, nvm.OpStoreLocal, 0x00, 0x02, nvm.OpLoadLocal, 0x00, 0x02, nvm.OpConstI64}) {
		t.Fatalf("arithmetic operations missing in %x", fn.Code)
	}
}

func TestIfElseAndShortCircuit(t *testing.T) {
	res := mustCompile(t, `
export fn check(n: int) -> string {
    if (n > 10 && n < 100) {
        return "big";
    } else if (n == 0) {
        return "zero";
    } else {
        return "small";
    }
}
export fn fallback(a: bool, b: bool) -> bool {
    return a || b;
}
`)
	fn := function(t, res.Module, "check")
	for _, op := range []byte{nvm.OpGt, nvm.OpLt, nvm.OpJumpIfFalse, nvm.OpJump, nvm.OpEq, nvm.OpRet} {
		if !containsBytes(fn.Code, []byte{op}) {
			t.Fatalf("opcode 0x%02x missing in %x", op, fn.Code)
		}
	}
	fb := function(t, res.Module, "fallback")
	for _, op := range []byte{nvm.OpJumpIfTrue, nvm.OpJump, nvm.OpConstBool} {
		if !containsBytes(fb.Code, []byte{op}) {
			t.Fatalf("short-circuit opcode 0x%02x missing in %x", op, fb.Code)
		}
	}
}

func TestWhileBreakContinue(t *testing.T) {
	res := mustCompile(t, `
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
`)
	fn := function(t, res.Module, "sum_until")
	// one backward jump (while) plus break/continue jumps
	jumps := 0
	for pc := 0; pc < len(fn.Code); {
		size, err := nvm.InstructionSize(fn.Code, pc)
		if err != nil {
			t.Fatalf("bad instruction at %d: %v", pc, err)
		}
		if fn.Code[pc] == nvm.OpJump {
			target := binary.BigEndian.Uint32(fn.Code[pc+1 : pc+5])
			if int(target) < len(fn.Code) {
				jumps++
			}
		}
		pc += size
	}
	if jumps < 3 {
		t.Fatalf("expected at least 3 jumps (while, continue, break), got %d", jumps)
	}
}

func TestRecursion(t *testing.T) {
	res := mustCompile(t, `
export fn fact(n: int) -> int {
    if (n <= 1) {
        return 1;
    }
    return n * fact(n - 1);
}
`)
	fn := function(t, res.Module, "fact")
	if !containsBytes(fn.Code, []byte{nvm.OpCall, 0x00, 0x00}) {
		t.Fatalf("missing recursive CALL: %x", fn.Code)
	}
	if res.Module.Exports["fact"] != 0 {
		t.Fatal("fact not exported")
	}
}

func TestMapsListsAndStrings(t *testing.T) {
	res := mustCompile(t, `
export fn demo(flag: bool) -> map {
    let items = [1, 2, 3];
    let first = items[0];
    let cfg = {"name": "demo", "enabled": flag};
    let n = cfg.name;
    let s = "hello " + n + "!";
    let ok = len(items) == 3;
    cfg.count = 2;
    return {"first": first, "label": s, "ok": ok, "cfg": cfg};
}
`)
	fn := function(t, res.Module, "demo")
	for _, op := range []byte{nvm.OpListNew, nvm.OpMapNew, nvm.OpIndex, nvm.OpSetIndex, nvm.OpConcat, nvm.OpLen, nvm.OpEq} {
		if !containsBytes(fn.Code, []byte{op}) {
			t.Fatalf("opcode 0x%02x missing in %x", op, fn.Code)
		}
	}
	found := false
	for _, c := range res.Module.Constants {
		if c.Kind == nvm.KindString && c.Str == "hello " {
			found = true
		}
	}
	if !found {
		t.Fatal("string constant missing")
	}
}

func TestHostCalls(t *testing.T) {
	res := mustCompile(t, `
import panel.core
import panel.storage

export fn get_dashboard() -> Result {
    let info = panel.core.invoke("system.info.read", "identity", {});
    let metrics = panel.core.invoke("system.metrics.read", "metrics", {});
    return {"identity": info, "metrics": metrics};
}
export fn remember(key: string) -> Result {
    return panel.storage.put("prefs", key, {"v": 1});
}
export fn unknown_host(x: int) -> map {
    return panel.future.thing(x);
}
`)
	if len(res.HostCalls) != 4 {
		t.Fatalf("expected 4 host calls, got %d: %+v", len(res.HostCalls), res.HostCalls)
	}
	if res.HostCalls[0].Name != "panel.core.invoke" || res.HostCalls[0].Capability != "system.info.read" || res.HostCalls[0].Operation != "identity" {
		t.Fatalf("unexpected host call: %+v", res.HostCalls[0])
	}
	if len(res.Capabilities) != 2 || res.Capabilities[0] != "system.info.read" || res.Capabilities[1] != "system.metrics.read" {
		t.Fatalf("unexpected capabilities: %v", res.Capabilities)
	}
	fn := function(t, res.Module, "get_dashboard")
	if !containsBytes(fn.Code, []byte{nvm.OpCallHost, 0x00}) {
		t.Fatalf("missing CALL_HOST in %x", fn.Code)
	}
	// The module must contain the dotted host names as string constants.
	names := map[string]bool{}
	for _, c := range res.Module.Constants {
		if c.Kind == nvm.KindString {
			names[c.Str] = true
		}
	}
	for _, n := range []string{"panel.core.invoke", "panel.storage.put", "panel.future.thing"} {
		if !names[n] {
			t.Fatalf("host name %q not in constants", n)
		}
	}
}

func TestSourceMapAndErrors(t *testing.T) {
	src := `import panel.core
export fn f(a: int) -> int {
    let b = a + 1;
    return b;
}
`
	res := mustCompile(t, src)
	if len(res.Module.SourceMap) == 0 {
		t.Fatal("empty source map")
	}
	// Every instruction of every function must have a source line.
	seen := map[uint32]bool{}
	for _, sm := range res.Module.SourceMap {
		if sm.File != "main.nxs" || sm.Line == 0 {
			t.Fatalf("bad source entry: %+v", sm)
		}
		seen[sm.PC] = true
	}
	// line 3 contains "let b = a + 1;" and must map to a low PC.
	minPC := uint32(1 << 30)
	minLine := uint32(0)
	for _, sm := range res.Module.SourceMap {
		if sm.PC < minPC {
			minPC = sm.PC
			minLine = sm.Line
		}
	}
	if minLine != 3 {
		t.Fatalf("first instruction should map to the first body statement on line 3, got %d", minLine)
	}

	cases := []struct {
		name string
		src  string
		want string
	}{
		{"undefined local", "export fn f() -> int { return x; }", "undefined variable"},
		{"undefined function", "export fn f() { missing(); }", "undefined function"},
		{"duplicate param", "export fn f(a: int, a: int) { return a; }", "duplicate parameter"},
		{"duplicate function", "fn f() { return 1; } fn f() { return 2; }", "duplicate function"},
		{"duplicate local", "fn f() { let a = 1; let a = 2; return a; }", "duplicate local"},
		{"break outside loop", "fn f() { break; }", "break outside loop"},
		{"continue outside loop", "fn f() { continue; }", "continue outside loop"},
		{"bad import", "import os.exec\nfn f() { return 1; }", "panel.*"},
		{"missing semicolon", "fn f() { let x = 1 }", `expected ";"`},
		{"unterminated string", "fn f() { return \"abc; }", "unterminated string"},
		{"arity", "fn g(a: int) { return a; } fn f() { return g(); }", "expects 1 argument"},
		{"reserved field call", "fn f(a: map) { return a.b(); }", "unsupported call target"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Compile([]byte(tc.src), "bad.nxs")
			if err == nil {
				t.Fatalf("expected error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err, tc.want)
			}
			var ce *Error
			if !errors.As(err, &ce) {
				t.Fatalf("error is not *Error: %T", err)
			}
			if ce.File != "bad.nxs" || ce.Line == 0 || ce.Col == 0 {
				t.Fatalf("error lacks file/line/col: %+v", ce)
			}
			if !strings.HasPrefix(FormatError(err), "bad.nxs:") {
				t.Fatalf("FormatError = %q", FormatError(err))
			}
		})
	}
}

func TestNonExportAndImports(t *testing.T) {
	res := mustCompile(t, `
import panel.system.metrics
import "panel.core"

fn helper(x: int) -> int {
    return x * 2;
}
export fn api() -> int {
    return helper(21);
}
`)
	if _, ok := res.Module.Exports["helper"]; ok {
		t.Fatal("helper must not be exported")
	}
	if res.Module.Exports["api"] != 1 {
		t.Fatalf("api export index = %d, want 1", res.Module.Exports["api"])
	}
	if res.Module.Name != "main" {
		t.Fatalf("module name = %q", res.Module.Name)
	}
}

func TestCompileMultipleSources(t *testing.T) {
	res, err := CompileSources([]Source{
		{Name: "lib.nxs", Content: []byte("fn twice(x: int) -> int { return x * 2; }\n")},
		{Name: "main.nxs", Content: []byte("export fn api() -> int { return twice(3); }\n")},
	})
	if err != nil {
		t.Fatalf("compile failed: %v", err)
	}
	if len(res.Module.Functions) != 2 {
		t.Fatalf("expected 2 functions, got %d", len(res.Module.Functions))
	}
	fn := function(t, res.Module, "api")
	if !containsBytes(fn.Code, []byte{nvm.OpCall, 0x00, 0x00}) {
		t.Fatalf("cross-file call missing: %x", fn.Code)
	}
}

func containsBytes(haystack, needle []byte) bool {
	if len(needle) == 0 {
		return true
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		match := true
		for j := range needle {
			if haystack[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
