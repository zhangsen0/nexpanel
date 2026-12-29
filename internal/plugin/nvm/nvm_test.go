package nvm

import (
	"bytes"
	"context"
	"encoding/binary"
	"go/parser"
	"go/token"
	"math"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

// --- helpers -------------------------------------------------------------

func assemble(t *testing.T, a *Assembler) []byte {
	t.Helper()
	code, err := a.Resolve()
	if err != nil {
		t.Fatalf("assembler: %v", err)
	}
	return code
}

func singleModule(name string, fn Function, consts []Value) *Module {
	if fn.Name == "" {
		fn.Name = "main"
	}
	return &Module{
		Name:      name,
		Version:   FormatVersion,
		Constants: consts,
		Functions: []Function{fn},
		Exports:   map[string]uint16{"main": 0},
	}
}

func compile(t *testing.T, m *Module, limits Limits, host HostCall) *VM {
	t.Helper()
	if err := Validate(m); err != nil {
		t.Fatalf("validate: %v", err)
	}
	raw, err := Encode(m)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	decoded, err := Decode(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	vm, err := New(decoded, limits, host)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	return vm
}

func call(t *testing.T, vm *VM, fn string, args ...Value) Value {
	t.Helper()
	v, e := vm.Call(context.Background(), fn, args)
	if e != nil {
		t.Fatalf("Call(%q): %v", fn, e)
	}
	return v
}

func callErr(t *testing.T, vm *VM, fn string, args ...Value) *errs.Error {
	t.Helper()
	v, e := vm.Call(context.Background(), fn, args)
	if e == nil {
		t.Fatalf("Call(%q) unexpectedly succeeded with %+v", fn, v)
	}
	return e
}

func wantCode(t *testing.T, e *errs.Error, code string) {
	t.Helper()
	if e.Code != code {
		t.Fatalf("error code = %q (%s), want %q", e.Code, e.Message, code)
	}
}

func tinyCode(t *testing.T) []byte {
	t.Helper()
	a := NewAssembler()
	a.ConstI64(0).Op(OpRet)
	return assemble(t, a)
}

func baseModule(t *testing.T, fn Function) *Module {
	t.Helper()
	if fn.Name == "" {
		fn.Name = "main"
	}
	if len(fn.Code) == 0 {
		fn.Code = tinyCode(t)
	}
	return &Module{
		Name:      "m",
		Version:   FormatVersion,
		Functions: []Function{fn},
		Exports:   map[string]uint16{"main": 0},
	}
}

// --- format --------------------------------------------------------------

func TestEncodeDecodeRoundTripAllConstants(t *testing.T) {
	consts := []Value{
		Null(),
		Bool(false),
		Bool(true),
		Int(-42),
		Int(math.MinInt64),
		Int(math.MaxInt64),
		String("hello"),
		String(""),
		Bytes([]byte{0x00, 0x01, 0x7f, 0xff}),
		Bytes([]byte{}),
		List([]Value{Int(1), String("two"), List([]Value{Null(), Bool(true)})}),
		List([]Value{}),
		Map(map[string]Value{
			"a": Int(1),
			"b": List([]Value{String("x")}),
			"c": Map(map[string]Value{"k": Null()}),
		}),
		Map(map[string]Value{}),
	}
	a := NewAssembler()
	a.ConstStr(6) // "hello"
	a.Op(OpRet)
	b := NewAssembler()
	b.LoadLocal(0)
	b.ConstI64(1)
	b.Op(OpAdd)
	b.Op(OpRet)
	m := &Module{
		Name:      "demo",
		Version:   FormatVersion,
		Constants: consts,
		Functions: []Function{
			{Name: "main", Args: 0, Locals: 0, Code: assemble(t, a)},
			{Name: "inc", Args: 1, Locals: 1, Code: assemble(t, b)},
		},
		Exports: map[string]uint16{"main": 0, "inc": 1, "alias": 0},
		SourceMap: []SourceEntry{
			{Func: 0, PC: 0, File: "main.nxs", Line: 1},
			{Func: 1, PC: 0, File: "main.nxs", Line: 10},
		},
	}
	if err := Validate(m); err != nil {
		t.Fatalf("validate: %v", err)
	}
	raw1, err := Encode(m)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	// Encoding must be deterministic even though maps iterate randomly.
	for i := 0; i < 10; i++ {
		raw, err := Encode(m)
		if err != nil {
			t.Fatalf("encode again: %v", err)
		}
		if !bytes.Equal(raw, raw1) {
			t.Fatalf("encoding is not deterministic")
		}
	}
	if len(raw1) != int(moduleEncodedSize(m)) {
		t.Fatalf("encoded size %d != estimated %d", len(raw1), moduleEncodedSize(m))
	}
	decoded, err := Decode(raw1)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !reflect.DeepEqual(m, decoded) {
		t.Fatalf("roundtrip mismatch:\n got %#v\nwant %#v", decoded, m)
	}
	// Decoded code, bytes and strings must not alias the input buffer.
	for i := range raw1 {
		raw1[i] = 0
	}
	if decoded.Functions[0].Code[0] != OpConstStr {
		t.Fatalf("decoded code aliases input")
	}
	if decoded.Constants[8].Bytes[0] != 0x00 || decoded.Constants[8].Bytes[3] != 0xff {
		t.Fatalf("decoded bytes alias input")
	}
	if decoded.Name != "demo" {
		t.Fatalf("decoded name aliases input")
	}
}

func TestDecodeRejectsMalformed(t *testing.T) {
	fn := Function{Name: "main", Code: tinyCode(t)}
	valid := baseModule(t, fn)
	raw, err := Encode(valid)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	t.Run("bad magic", func(t *testing.T) {
		bad := append([]byte(nil), raw...)
		bad[0] = 'X'
		if _, err := Decode(bad); err == nil {
			t.Fatal("accepted bad magic")
		}
	})
	t.Run("bad version", func(t *testing.T) {
		bad := append([]byte(nil), raw...)
		binary.BigEndian.PutUint16(bad[4:6], 2)
		if _, err := Decode(bad); err == nil {
			t.Fatal("accepted bad version")
		}
	})
	t.Run("bad flags", func(t *testing.T) {
		bad := append([]byte(nil), raw...)
		binary.BigEndian.PutUint16(bad[6:8], 1)
		if _, err := Decode(bad); err == nil {
			t.Fatal("accepted bad flags")
		}
	})
	t.Run("truncated", func(t *testing.T) {
		for i := 0; i < len(raw); i++ {
			if _, err := Decode(raw[:i]); err == nil {
				t.Fatalf("accepted prefix of length %d", i)
			}
		}
	})
	t.Run("trailing", func(t *testing.T) {
		bad := append(append([]byte(nil), raw...), 0)
		if _, err := Decode(bad); err == nil {
			t.Fatal("accepted trailing byte")
		}
	})
	t.Run("oversized", func(t *testing.T) {
		bad := make([]byte, MaxModuleBytes+1)
		if _, err := Decode(bad); err == nil {
			t.Fatal("accepted oversized input")
		}
	})
	t.Run("too many constants", func(t *testing.T) {
		bad := append([]byte(nil), raw...)
		// magic(4) version(2) flags(2) + name string(2+len("m")).
		off := 8 + 2 + len(valid.Name)
		binary.BigEndian.PutUint32(bad[off:off+4], MaxConsts+1)
		if _, err := Decode(bad); err == nil {
			t.Fatal("accepted too many constants")
		}
	})
	t.Run("bad constant kind", func(t *testing.T) {
		m := baseModule(t, fn)
		m.Constants = []Value{Null()}
		raw, err := Encode(m)
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		off := 8 + 2 + len(m.Name) + 4 // after constant count
		raw[off] = 9                   // unknown value kind
		if _, err := Decode(raw); err == nil {
			t.Fatal("accepted unknown constant kind")
		}
	})
	t.Run("bad jump", func(t *testing.T) {
		a := NewAssembler()
		a.ConstI64(1)
		a.JumpIfFalse("end")
		a.ConstI64(2).Op(OpRet)
		a.Label("end")
		a.ConstI64(3).Op(OpRet)
		code := assemble(t, a)
		m := baseModule(t, Function{Name: "main", Code: code})
		raw, err := Encode(m)
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		idx := bytes.Index(raw, code)
		if idx < 0 {
			t.Fatal("could not find code in module")
		}
		// The JUMP_IF_FALSE sits at code offset 9, target operand at 10.
		binary.BigEndian.PutUint32(raw[idx+10:idx+14], 1) // mid-instruction target
		if _, err := Decode(raw); err == nil {
			t.Fatal("Decode accepted bad jump target")
		}
	})
}

func TestValidateRejectsMalformed(t *testing.T) {
	tests := []struct {
		name string
		make func(t *testing.T) *Module
	}{
		{"nil", func(t *testing.T) *Module { return nil }},
		{"version", func(t *testing.T) *Module {
			m := baseModule(t, Function{})
			m.Version = 2
			return m
		}},
		{"name too long", func(t *testing.T) *Module {
			m := baseModule(t, Function{})
			m.Name = strings.Repeat("a", math.MaxUint16+1)
			return m
		}},
		{"too many constants", func(t *testing.T) *Module {
			m := baseModule(t, Function{})
			m.Constants = make([]Value, MaxConsts+1)
			return m
		}},
		{"constant string too long", func(t *testing.T) *Module {
			m := baseModule(t, Function{})
			m.Constants = []Value{String(strings.Repeat("a", math.MaxUint16+1))}
			return m
		}},
		{"constant nesting", func(t *testing.T) *Module {
			v := Null()
			for i := 0; i < maxValueDepth+2; i++ {
				v = List([]Value{v})
			}
			m := baseModule(t, Function{})
			m.Constants = []Value{v}
			return m
		}},
		{"too many functions", func(t *testing.T) *Module {
			code := tinyCode(t)
			fns := make([]Function, MaxFuncs+1)
			for i := range fns {
				fns[i] = Function{Name: "f", Code: code}
			}
			return &Module{Name: "m", Version: FormatVersion, Functions: fns}
		}},
		{"args exceed locals", func(t *testing.T) *Module {
			return baseModule(t, Function{Args: 2, Locals: 1})
		}},
		{"locals exceed max", func(t *testing.T) *Module {
			return baseModule(t, Function{Locals: MaxLocals + 1})
		}},
		{"empty code", func(t *testing.T) *Module {
			m := baseModule(t, Function{})
			m.Functions[0].Code = nil
			return m
		}},
		{"no ret", func(t *testing.T) *Module {
			return baseModule(t, Function{Code: []byte{OpNop}})
		}},
		{"last byte is not ret instruction", func(t *testing.T) *Module {
			return baseModule(t, Function{Code: []byte{OpConstI64, 0, 0, 0, 0, 0, 0, 0, 0x45}})
		}},
		{"unknown opcode", func(t *testing.T) *Module {
			return baseModule(t, Function{Code: []byte{0xff, OpRet}})
		}},
		{"truncated instruction", func(t *testing.T) *Module {
			return baseModule(t, Function{Code: []byte{OpConstI64, 1, 2}})
		}},
		{"bool operand", func(t *testing.T) *Module {
			return baseModule(t, Function{Code: []byte{OpConstBool, 2, OpRet}})
		}},
		{"jump mid instruction", func(t *testing.T) *Module {
			return baseModule(t, Function{Code: []byte{OpJump, 0, 0, 0, 1, OpRet}})
		}},
		{"jump out of range", func(t *testing.T) *Module {
			return baseModule(t, Function{Code: []byte{OpJump, 0, 0, 0, 6, OpRet}})
		}},
		{"bad local", func(t *testing.T) *Module {
			return baseModule(t, Function{Locals: 1, Code: []byte{OpLoadLocal, 0, 5, OpRet}})
		}},
		{"bad function index", func(t *testing.T) *Module {
			return baseModule(t, Function{Code: []byte{OpCall, 0, 1, OpRet}})
		}},
		{"const index out of range", func(t *testing.T) *Module {
			return baseModule(t, Function{Code: []byte{OpConstStr, 0, 0, 0, 5, OpRet}})
		}},
		{"const kind mismatch", func(t *testing.T) *Module {
			m := baseModule(t, Function{Code: []byte{OpConstStr, 0, 0, 0, 0, OpRet}})
			m.Constants = []Value{Int(1)}
			return m
		}},
		{"host name not string", func(t *testing.T) *Module {
			m := baseModule(t, Function{Code: []byte{OpCallHost, 0, 0, 0, 0, OpRet}})
			m.Constants = []Value{Int(1)}
			return m
		}},
		{"host argc exceeds stack", func(t *testing.T) *Module {
			a := NewAssembler()
			a.CallHost(0, MaxStack+1).Op(OpRet)
			m := baseModule(t, Function{Code: assemble(t, a)})
			m.Constants = []Value{String("host")}
			return m
		}},
		{"list new count exceeds stack", func(t *testing.T) *Module {
			a := NewAssembler()
			a.ListNew(MaxStack + 1).Op(OpRet)
			return baseModule(t, Function{Code: assemble(t, a)})
		}},
		{"map new count exceeds stack", func(t *testing.T) *Module {
			a := NewAssembler()
			a.MapNew(MaxStack/2 + 1).Op(OpRet)
			return baseModule(t, Function{Code: assemble(t, a)})
		}},
		{"stack underflow", func(t *testing.T) *Module {
			return baseModule(t, Function{Code: []byte{OpAdd, OpRet}})
		}},
		{"stack overflow", func(t *testing.T) *Module {
			a := NewAssembler()
			for i := 0; i < MaxStack+1; i++ {
				a.ConstNull()
			}
			a.Op(OpRet)
			return baseModule(t, Function{Code: assemble(t, a)})
		}},
		{"inconsistent stack heights", func(t *testing.T) *Module {
			a := NewAssembler()
			a.ConstI64(1)
			a.JumpIfFalse("join")
			a.ConstNull()
			a.Label("join")
			a.Op(OpRet)
			return baseModule(t, Function{Code: assemble(t, a)})
		}},
		{"invalid export index", func(t *testing.T) *Module {
			m := baseModule(t, Function{})
			m.Exports["broken"] = 5
			return m
		}},
		{"source pc not boundary", func(t *testing.T) *Module {
			m := baseModule(t, Function{})
			m.SourceMap = []SourceEntry{{Func: 0, PC: 1, File: "a.nxs", Line: 1}}
			return m
		}},
		{"source func missing", func(t *testing.T) *Module {
			m := baseModule(t, Function{})
			m.SourceMap = []SourceEntry{{Func: 5, PC: 0, File: "a.nxs", Line: 1}}
			return m
		}},
		{"source file too long", func(t *testing.T) *Module {
			m := baseModule(t, Function{})
			m.SourceMap = []SourceEntry{{Func: 0, PC: 0, File: strings.Repeat("a", math.MaxUint16+1), Line: 1}}
			return m
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := tc.make(t)
			err := Validate(m)
			if err == nil {
				t.Fatal("Validate accepted malformed module")
			}
			wantCode(t, err, errs.PluginInvalid)
		})
	}
}

func TestValidateAcceptsValidModule(t *testing.T) {
	a := NewAssembler()
	a.ConstI64(1)
	a.JumpIfFalse("end")
	a.ConstI64(2).Op(OpRet)
	a.Label("end")
	a.ConstI64(3).Op(OpRet)
	m := baseModule(t, Function{Code: assemble(t, a)})
	if err := Validate(m); err != nil {
		t.Fatalf("valid module rejected: %v", err)
	}
}

// --- assembler -----------------------------------------------------------

func TestAssemblerLabelsAndResolution(t *testing.T) {
	a := NewAssembler()
	a.Label("start")
	a.ConstI64(1)
	a.JumpIfFalse("end")
	a.ConstI64(2).Op(OpRet)
	a.Label("end")
	a.ConstI64(3).Op(OpRet)
	code := assemble(t, a)
	m := baseModule(t, Function{Code: code})
	if err := Validate(m); err != nil {
		t.Fatalf("assembled module rejected: %v", err)
	}
	// JUMP_IF_FALSE: opcode at 9, operand at 10. "end" starts at 24.
	if code[9] != OpJumpIfFalse {
		t.Fatalf("expected jump at offset 9, got 0x%02x", code[9])
	}
	if got := binary.BigEndian.Uint32(code[10:14]); got != 24 {
		t.Fatalf("jump target = %d, want 24", got)
	}
	if a.Len() != len(code) {
		t.Fatalf("Len() = %d, want %d", a.Len(), len(code))
	}

	// Resolve returns a copy.
	code[0] = 0xff
	code2, err := a.Resolve()
	if err != nil {
		t.Fatalf("resolve again: %v", err)
	}
	if code2[0] == 0xff {
		t.Fatal("Resolve returned an aliased slice")
	}

	if _, err := NewAssembler().Jump("missing").Resolve(); err == nil {
		t.Fatal("unknown label accepted")
	}
	if _, err := NewAssembler().Label("x").Label("x").Resolve(); err == nil {
		t.Fatal("duplicate label accepted")
	}
	if _, err := NewAssembler().Label("").Resolve(); err == nil {
		t.Fatal("empty label accepted")
	}
	if _, err := NewAssembler().Op(OpLoadLocal).Resolve(); err == nil {
		t.Fatal("Op with operand opcode accepted")
	}
	assertPanics := func(f func()) (panicked bool) {
		defer func() {
			if recover() != nil {
				panicked = true
			}
		}()
		f()
		return false
	}
	if assertPanics(func() { _, _ = NewAssembler().ConstI64(1).Op(OpRet).Resolve() }) {
		t.Fatal("Resolve panicked")
	}
}

// --- interpreter: arithmetic, control flow, loops ------------------------

func TestArithmeticAndControlFlow(t *testing.T) {
	a := NewAssembler()
	a.LoadLocal(0).LoadLocal(1).Op(OpAdd)
	a.ConstI64(3).Op(OpMul)
	a.ConstI64(7).Op(OpSub)
	a.ConstI64(2).Op(OpDiv)
	a.Op(OpRet)
	m := singleModule("arith", Function{Name: "arith", Args: 2, Locals: 2, Code: assemble(t, a)}, nil)
	vm := compile(t, m, DefaultLimits(), nil)
	if got := call(t, vm, "main", Int(2), Int(3)); got.Int != 4 || got.Kind != KindInt {
		t.Fatalf("got %+v, want int 4", got)
	}
	if got := call(t, vm, "arith", Int(4), Int(1)); got.Int != 4 {
		t.Fatalf("got %+v, want 4", got)
	}
	wantCode(t, callErr(t, vm, "main", Int(1)), errs.InvalidArgument)
	wantCode(t, callErr(t, vm, "nope", Int(1), Int(2)), errs.NotFound)
	if len(vm.Module().Functions[0].Code) == 0 {
		t.Fatal("module not attached")
	}
}

func TestBinaryOps(t *testing.T) {
	cmp := func(t *testing.T, op byte, args ...Value) Value {
		t.Helper()
		a := NewAssembler()
		a.LoadLocal(0).LoadLocal(1).Op(op).Op(OpRet)
		var consts []Value
		m := singleModule("bin", Function{Name: "bin", Args: 2, Locals: 2, Code: assemble(t, a)}, consts)
		vm := compile(t, m, DefaultLimits(), nil)
		return call(t, vm, "main", args...)
	}
	if got := cmp(t, OpSub, Int(10), Int(3)); got.Int != 7 {
		t.Fatalf("SUB = %+v", got)
	}
	if got := cmp(t, OpMul, Int(6), Int(7)); got.Int != 42 {
		t.Fatalf("MUL = %+v", got)
	}
	if got := cmp(t, OpDiv, Int(7), Int(2)); got.Int != 3 {
		t.Fatalf("DIV = %+v", got)
	}
	if got := cmp(t, OpMod, Int(-7), Int(2)); got.Int != -1 {
		t.Fatalf("MOD = %+v", got)
	}
	if got := cmp(t, OpAdd, String("a"), String("b")); got.Str != "ab" {
		t.Fatalf("ADD strings = %+v", got)
	}
	if got := cmp(t, OpConcat, Bytes([]byte{1, 2}), Bytes([]byte{3})); !bytes.Equal(got.Bytes, []byte{1, 2, 3}) {
		t.Fatalf("CONCAT bytes = %+v", got)
	}
	if got := cmp(t, OpEq, Int(5), Int(5)); !got.Bool {
		t.Fatalf("EQ int = %+v", got)
	}
	if got := cmp(t, OpEq, Int(5), String("5")); got.Bool {
		t.Fatalf("EQ cross-kind = %+v", got)
	}
	if got := cmp(t, OpNe, Int(5), Int(6)); !got.Bool {
		t.Fatalf("NE = %+v", got)
	}
	if got := cmp(t, OpLt, Int(2), Int(3)); !got.Bool {
		t.Fatalf("LT int = %+v", got)
	}
	if got := cmp(t, OpLe, Int(3), Int(3)); !got.Bool {
		t.Fatalf("LE int = %+v", got)
	}
	if got := cmp(t, OpGt, String("b"), String("a")); !got.Bool {
		t.Fatalf("GT string = %+v", got)
	}
	if got := cmp(t, OpGe, String("a"), String("a")); !got.Bool {
		t.Fatalf("GE string = %+v", got)
	}

	// Deep equality of lists and maps.
	build := func(t *testing.T, code []byte) *VM {
		t.Helper()
		m := singleModule("deep", Function{Name: "main", Args: 0, Locals: 0, Code: code}, nil)
		return compile(t, m, DefaultLimits(), nil)
	}
	// [1, [2]] == [1, [2]]
	a := NewAssembler()
	for i := 0; i < 2; i++ {
		a.ConstI64(1)
		a.ConstI64(2)
		a.ListNew(1)
		a.ListNew(2)
	}
	a.Op(OpEq).Op(OpRet)
	if got := call(t, build(t, assemble(t, a)), "main"); !got.Bool {
		t.Fatalf("deep list EQ = %+v", got)
	}
	// Maps are built as key,value pairs: key "a", value 1.
	mk := func(t *testing.T, v1, v2 int64) *VM {
		t.Helper()
		a := NewAssembler()
		a.ConstStr(0).ConstI64(v1).MapNew(1)
		a.ConstStr(0).ConstI64(v2).MapNew(1)
		a.Op(OpEq).Op(OpRet)
		m := singleModule("map", Function{Name: "main", Args: 0, Locals: 0, Code: assemble(t, a)}, []Value{String("a")})
		return compile(t, m, DefaultLimits(), nil)
	}
	if got := call(t, mk(t, 1, 1), "main"); !got.Bool {
		t.Fatalf("deep map EQ = %+v", got)
	}
	if got := call(t, mk(t, 1, 2), "main"); got.Bool {
		t.Fatalf("deep map NE = %+v", got)
	}

	// Error cases.
	errCmp := func(t *testing.T, op byte, a, b Value) *errs.Error {
		t.Helper()
		as := NewAssembler()
		as.LoadLocal(0).LoadLocal(1).Op(op).Op(OpRet)
		ms := singleModule("binerr", Function{Name: "binerr", Args: 2, Locals: 2, Code: assemble(t, as)}, nil)
		vms := compile(t, ms, DefaultLimits(), nil)
		return callErr(t, vms, "main", a, b)
	}
	errTests := []struct {
		name string
		op   byte
		a, b Value
	}{
		{"div zero", OpDiv, Int(1), Int(0)},
		{"mod zero", OpMod, Int(1), Int(0)},
		{"add mixed", OpAdd, Int(1), String("x")},
		{"sub string", OpSub, String("a"), String("b")},
		{"concat int", OpConcat, Int(1), Int(2)},
		{"concat mixed", OpConcat, String("a"), Bytes([]byte{1})},
		{"lt mixed", OpLt, Int(1), String("2")},
		{"lt bool", OpLt, Bool(true), Bool(false)},
	}
	for _, tc := range errTests {
		t.Run(tc.name, func(t *testing.T) {
			wantCode(t, errCmp(t, tc.op, tc.a, tc.b), errs.PluginRuntimeError)
		})
	}
}

func TestUnaryAndTruthiness(t *testing.T) {
	// NEG
	a := NewAssembler()
	a.ConstI64(5).Op(OpNeg).Op(OpRet)
	vm := compile(t, singleModule("neg", Function{Name: "main", Code: assemble(t, a)}, nil), DefaultLimits(), nil)
	if got := call(t, vm, "main"); got.Int != -5 {
		t.Fatalf("NEG = %+v", got)
	}
	wantCode(t, callErr(t, compile(t, singleModule("neg", Function{Name: "main", Args: 1, Locals: 1, Code: func() []byte {
		b := NewAssembler()
		b.LoadLocal(0).Op(OpNeg).Op(OpRet)
		return assemble(t, b)
	}()}, nil), DefaultLimits(), nil), "main", String("x")), errs.PluginRuntimeError)

	// NOT and truthiness: jump on int, string, null, empty list.
	truth := func(t *testing.T, op byte) *VM {
		t.Helper()
		a := NewAssembler()
		a.LoadLocal(0)
		if op == OpJumpIfFalse {
			a.JumpIfFalse("falsy")
		} else {
			a.JumpIfTrue("falsy")
		}
		a.ConstI64(1).Op(OpRet)
		a.Label("falsy")
		a.ConstI64(0).Op(OpRet)
		return compile(t, singleModule("truth", Function{Name: "truth", Args: 1, Locals: 1, Code: assemble(t, a)}, nil), DefaultLimits(), nil)
	}
	for _, op := range []byte{OpJumpIfFalse, OpJumpIfTrue} {
		vm := truth(t, op)
		// For JUMP_IF_FALSE, truthy -> 1; for JUMP_IF_TRUE, truthy jumps to
		// the "falsy" label which returns 0; both are deterministic.
		got := call(t, vm, "main", Int(7))
		if op == OpJumpIfFalse && got.Int != 1 {
			t.Fatalf("JIF truthy = %d", got.Int)
		}
		if op == OpJumpIfTrue && got.Int != 0 {
			t.Fatalf("JIT truthy = %d", got.Int)
		}
		if got := call(t, vm, "main", Int(0)); got.Kind != KindInt {
			t.Fatalf("J%v falsy = %+v", op, got)
		}
	}
	notA := NewAssembler()
	notA.LoadLocal(0).Op(OpNot).Op(OpRet)
	notVM := compile(t, singleModule("not", Function{Name: "not", Args: 1, Locals: 1, Code: assemble(t, notA)}, nil), DefaultLimits(), nil)
	for _, tc := range []struct {
		v    Value
		want bool
	}{
		{Null(), true},
		{Bool(false), true},
		{Bool(true), false},
		{Int(0), true},
		{Int(1), false},
		{String(""), true},
		{String("x"), false},
		{Bytes(nil), true},
		{Bytes([]byte{1}), false},
		{List(nil), true},
		{List([]Value{Null()}), false},
		{Map(nil), true},
		{Map(map[string]Value{"a": Null()}), false},
	} {
		if got := call(t, notVM, "main", tc.v); got.Bool != tc.want {
			t.Fatalf("NOT(%+v) = %v, want %v", tc.v, got.Bool, tc.want)
		}
	}
}

func TestJumpsAndLoop(t *testing.T) {
	a := NewAssembler()
	a.ConstI64(0).StoreLocal(1)
	a.Label("loop")
	a.LoadLocal(1)
	a.ConstI64(1).Op(OpAdd)
	a.StoreLocal(1)
	a.LoadLocal(1)
	a.ConstI64(10)
	a.Op(OpLt)
	a.JumpIfTrue("loop")
	a.LoadLocal(1)
	a.Op(OpRet)
	m := singleModule("loop", Function{Name: "main", Args: 0, Locals: 2, Code: assemble(t, a)}, nil)
	vm := compile(t, m, DefaultLimits(), nil)
	if got := call(t, vm, "main"); got.Int != 10 {
		t.Fatalf("loop sum = %+v", got)
	}
	lowFuel := DefaultLimits()
	lowFuel.Fuel = 30
	vmLow := compile(t, m, lowFuel, nil)
	wantCode(t, callErr(t, vmLow, "main"), errs.PluginFuelExhausted)
}

func TestInfiniteLoopFuel(t *testing.T) {
	a := NewAssembler()
	a.Label("loop")
	a.Jump("loop")
	a.Op(OpRet)
	m := singleModule("spin", Function{Name: "main", Code: assemble(t, a)}, nil)
	limits := DefaultLimits()
	limits.Fuel = 25
	vm := compile(t, m, limits, nil)
	err := callErr(t, vm, "main")
	wantCode(t, err, errs.PluginFuelExhausted)
	if !strings.Contains(strings.ToLower(err.Message), "fuel") {
		t.Fatalf("fuel error message = %q", err.Message)
	}
}

func TestRecursionAndCallDepth(t *testing.T) {
	a := NewAssembler()
	a.LoadLocal(0).ConstI64(0).Op(OpLe)
	a.JumpIfFalse("rec")
	a.ConstI64(0).Op(OpRet)
	a.Label("rec")
	a.LoadLocal(0)
	a.LoadLocal(0).ConstI64(1).Op(OpSub)
	a.Call(0)
	a.Op(OpAdd)
	a.Op(OpRet)
	m := singleModule("rec", Function{Name: "main", Args: 1, Locals: 1, Code: assemble(t, a)}, nil)
	vm := compile(t, m, DefaultLimits(), nil)
	if got := call(t, vm, "main", Int(5)); got.Int != 15 {
		t.Fatalf("recursive sum(5) = %+v", got)
	}
	if got := call(t, vm, "main", Int(0)); got.Int != 0 {
		t.Fatalf("recursive sum(0) = %+v", got)
	}
	err := callErr(t, vm, "main", Int(100))
	wantCode(t, err, errs.PluginStackOverflow)
}

func TestOperandStackLimit(t *testing.T) {
	a := NewAssembler()
	for i := 0; i < 5; i++ {
		a.ConstI64(int64(i))
	}
	for i := 0; i < 4; i++ {
		a.Op(OpPop)
	}
	a.Op(OpRet)
	m := singleModule("stack", Function{Name: "main", Code: assemble(t, a)}, nil)
	limits := DefaultLimits()
	limits.StackDepth = 4
	vm := compile(t, m, limits, nil)
	err := callErr(t, vm, "main")
	wantCode(t, err, errs.PluginStackOverflow)
	if !strings.Contains(err.Message, "stack") {
		t.Fatalf("stack error message = %q", err.Message)
	}
}

// --- interpreter: containers and strings ---------------------------------

func TestListMapStringBytesOps(t *testing.T) {
	// list: [10,20]; l[1]; l[0]=99; len(l)
	a := NewAssembler()
	a.ConstI64(10).ConstI64(20).ListNew(2).StoreLocal(0)
	a.LoadLocal(0).ConstI64(1).Op(OpIndex).Op(OpPop)
	a.LoadLocal(0).ConstI64(0).ConstI64(99).Op(OpSetIndex).StoreLocal(0)
	a.LoadLocal(0).ConstI64(0).Op(OpIndex)
	a.LoadLocal(0).Op(OpLen)
	a.Op(OpAdd)
	a.Op(OpRet)
	m := singleModule("list", Function{Name: "main", Locals: 1, Code: assemble(t, a)}, nil)
	vm := compile(t, m, DefaultLimits(), nil)
	if got := call(t, vm, "main"); got.Int != 101 { // 99 + len(2)
		t.Fatalf("list ops = %+v, want 101", got)
	}

	// map with duplicate keys: last wins; missing key -> null; set new key; len.
	b := NewAssembler()
	b.ConstStr(0).ConstI64(1).ConstStr(0).ConstI64(2).MapNew(2).StoreLocal(0)
	b.LoadLocal(0).ConstStr(0).Op(OpIndex) // 2
	b.LoadLocal(0).ConstStr(1).Op(OpIndex) // null (missing)
	b.Op(OpPop)
	b.LoadLocal(0).ConstStr(2).ConstI64(3).Op(OpSetIndex).Op(OpPop)
	b.LoadLocal(0).Op(OpLen) // 2 keys: "a","b"
	b.Op(OpAdd)              // 2 + 2
	b.Op(OpRet)
	m2 := singleModule("map", Function{Name: "main", Locals: 1, Code: assemble(t, b)}, []Value{String("a"), String("missing"), String("b")})
	vm2 := compile(t, m2, DefaultLimits(), nil)
	if got := call(t, vm2, "main"); got.Int != 4 {
		t.Fatalf("map ops = %+v, want 4", got)
	}

	// string LEN/INDEX are rune-aware; bytes INDEX returns int.
	c := NewAssembler()
	c.ConstStr(0).Op(OpLen)               // 5 runes
	c.ConstStr(0).ConstI64(1).Op(OpIndex) // "é"
	c.Op(OpLen)                           // 1 rune
	c.Op(OpAdd)                           // 5+1
	c.Op(OpRet)
	m3 := singleModule("str", Function{Name: "main", Code: assemble(t, c)}, []Value{String("héllo")})
	vm3 := compile(t, m3, DefaultLimits(), nil)
	if got := call(t, vm3, "main"); got.Int != 6 {
		t.Fatalf("string ops = %+v, want 6", got)
	}
	d := NewAssembler()
	d.ConstBytes(0).Op(OpLen)               // 3
	d.ConstBytes(0).ConstI64(1).Op(OpIndex) // 200
	d.Op(OpAdd)
	d.Op(OpRet)
	m4 := singleModule("bytes", Function{Name: "main", Code: assemble(t, d)}, []Value{Bytes([]byte{1, 200, 3})})
	vm4 := compile(t, m4, DefaultLimits(), nil)
	if got := call(t, vm4, "main"); got.Int != 203 {
		t.Fatalf("bytes ops = %+v, want 203", got)
	}

	// Out-of-range and type errors.
	typeErr := func(t *testing.T, code []byte, consts []Value, args ...Value) *errs.Error {
		t.Helper()
		vm := compile(t, singleModule("err", Function{Name: "e", Args: uint16(len(args)), Locals: uint16(len(args)), Code: code}, consts), DefaultLimits(), nil)
		return callErr(t, vm, "main", args...)
	}
	e1 := NewAssembler()
	e1.LoadLocal(0).ConstI64(5).Op(OpIndex).Op(OpRet)
	wantCode(t, typeErr(t, assemble(t, e1), nil, List([]Value{Int(1)})), errs.PluginRuntimeError)
	e2 := NewAssembler()
	e2.LoadLocal(0).ConstStr(0).Op(OpIndex).Op(OpRet)
	wantCode(t, typeErr(t, assemble(t, e2), []Value{String("a")}, String("abc")), errs.PluginRuntimeError)
	e3 := NewAssembler()
	e3.LoadLocal(0).ConstI64(0).Op(OpLen).Op(OpRet)
	wantCode(t, typeErr(t, assemble(t, e3), nil, Int(1)), errs.PluginRuntimeError)
	e4 := NewAssembler()
	e4.ConstStr(0).ConstI64(-1).Op(OpIndex).Op(OpRet)
	wantCode(t, typeErr(t, assemble(t, e4), []Value{String("abc")}), errs.PluginRuntimeError)
	e5 := NewAssembler()
	e5.ConstStr(0).ConstI64(0).ConstI64(1).Op(OpSetIndex).Op(OpRet)
	wantCode(t, typeErr(t, assemble(t, e5), []Value{String("abc")}), errs.PluginRuntimeError)
}

func TestSetIndexReferenceSemanticsAndCycleSafety(t *testing.T) {
	// inner=[1]; outer=[inner]; inner[0]=2; outer[0][0] must see 2 because
	// containers use reference semantics.
	a := NewAssembler()
	a.ConstI64(1).ListNew(1).StoreLocal(0)
	a.LoadLocal(0).ListNew(1).StoreLocal(1)
	a.LoadLocal(0).ConstI64(0).ConstI64(2).Op(OpSetIndex).Op(OpPop)
	a.LoadLocal(1).ConstI64(0).Op(OpIndex).ConstI64(0).Op(OpIndex)
	a.Op(OpRet)
	m := singleModule("alias", Function{Name: "main", Locals: 2, Code: assemble(t, a)}, nil)
	vm := compile(t, m, DefaultLimits(), nil)
	if got := call(t, vm, "main"); got.Int != 2 {
		t.Fatalf("shared list alias = %+v, want 2", got)
	}

	// Setting a container into itself creates a cycle. Operations that do not
	// traverse containers must still work and must not hang.
	b := NewAssembler()
	b.ConstNull().ListNew(1).StoreLocal(0)
	b.LoadLocal(0).ConstI64(0).LoadLocal(0).Op(OpSetIndex).StoreLocal(0)
	b.LoadLocal(0).ConstI64(0).Op(OpIndex).Op(OpLen) // self list len 1
	b.LoadLocal(0).Op(OpLen)                         // outer len 1
	b.Op(OpAdd)
	b.Op(OpRet)
	m2 := singleModule("cycle", Function{Name: "main", Locals: 1, Code: assemble(t, b)}, nil)
	vm2 := compile(t, m2, DefaultLimits(), nil)
	if got := call(t, vm2, "main"); got.Int != 2 {
		t.Fatalf("self insertion = %+v, want 2", got)
	}

	// Returning a cyclic value must fail with a stable error instead of
	// recursing forever or crashing.
	c := NewAssembler()
	c.ConstNull().ListNew(1).StoreLocal(0)
	c.LoadLocal(0).ConstI64(0).LoadLocal(0).Op(OpSetIndex).Op(OpPop)
	c.LoadLocal(0).Op(OpRet)
	vm3 := compile(t, singleModule("cycleret", Function{Name: "main", Locals: 1, Code: assemble(t, c)}, nil), DefaultLimits(), nil)
	wantCode(t, callErr(t, vm3, "main"), errs.PluginRuntimeError)

	// EQ on cyclic values is depth-limited.
	d := NewAssembler()
	d.ConstNull().ListNew(1).StoreLocal(0)
	d.LoadLocal(0).ConstI64(0).LoadLocal(0).Op(OpSetIndex).Op(OpPop)
	d.LoadLocal(0).LoadLocal(0).Op(OpEq).Op(OpRet)
	vm4 := compile(t, singleModule("cycleeq", Function{Name: "main", Locals: 1, Code: assemble(t, d)}, nil), DefaultLimits(), nil)
	wantCode(t, callErr(t, vm4, "main"), errs.PluginRuntimeError)

}

// --- interpreter: limits, hosts, panic isolation -------------------------

func TestMemoryLimit(t *testing.T) {
	// String growth loop.
	a := NewAssembler()
	a.ConstStr(0).StoreLocal(0)
	a.Label("loop")
	a.LoadLocal(0).LoadLocal(0).Op(OpAdd).StoreLocal(0)
	a.Jump("loop")
	a.Op(OpRet)
	m := singleModule("memstr", Function{Name: "main", Locals: 1, Code: assemble(t, a)}, []Value{String("x")})
	limits := DefaultLimits()
	limits.Fuel = MaxFuel
	limits.MemoryBytes = 1024
	limits.Timeout = 5 * time.Second
	vm := compile(t, m, limits, nil)
	err := callErr(t, vm, "main")
	wantCode(t, err, errs.PluginMemoryLimit)
	if !strings.Contains(strings.ToLower(err.Message), "memory") {
		t.Fatalf("memory error message = %q", err.Message)
	}

	// Fresh list each iteration.
	b := NewAssembler()
	b.Label("loop")
	b.ConstI64(1).ListNew(1).Op(OpPop)
	b.Jump("loop")
	b.Op(OpRet)
	m2 := singleModule("memlist", Function{Name: "main", Code: assemble(t, b)}, nil)
	vm2 := compile(t, m2, limits, nil)
	wantCode(t, callErr(t, vm2, "main"), errs.PluginMemoryLimit)

	// Argument memory accounting.
	c := NewAssembler()
	c.LoadLocal(0).Op(OpRet)
	m3 := singleModule("argmem", Function{Name: "main", Args: 1, Locals: 1, Code: assemble(t, c)}, nil)
	// Return value is inside MaxOutput; argument alone exceeds memory.
	l := DefaultLimits()
	l.MemoryBytes = 100
	l.MaxOutput = 1024 * 1024
	vm3 := compile(t, m3, l, nil)
	wantCode(t, callErr(t, vm3, "main", String(strings.Repeat("a", 500))), errs.PluginMemoryLimit)
}

func TestOutputLimit(t *testing.T) {
	a := NewAssembler()
	a.LoadLocal(0).Op(OpRet)
	m := singleModule("out", Function{Name: "main", Args: 1, Locals: 1, Code: assemble(t, a)}, nil)
	limits := DefaultLimits()
	limits.MaxOutput = 100
	limits.MemoryBytes = 1024 * 1024
	vm := compile(t, m, limits, nil)
	err := callErr(t, vm, "main", String(strings.Repeat("a", 500)))
	wantCode(t, err, errs.PluginMemoryLimit)
	if !strings.Contains(strings.ToLower(err.Message), "output") {
		t.Fatalf("output error message = %q", err.Message)
	}
}

func TestTimeout(t *testing.T) {
	a := NewAssembler()
	a.Label("loop")
	a.ConstI64(1).Op(OpPop)
	a.Jump("loop")
	a.Op(OpRet)
	m := singleModule("timeout", Function{Name: "main", Code: assemble(t, a)}, nil)
	limits := DefaultLimits()
	limits.Fuel = MaxFuel
	limits.Timeout = 2 * time.Millisecond
	vm := compile(t, m, limits, nil)
	start := time.Now()
	err := callErr(t, vm, "main")
	wantCode(t, err, errs.PluginTimeout)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("timeout took too long: %v", elapsed)
	}
}

func TestCancellation(t *testing.T) {
	a := NewAssembler()
	a.Label("loop")
	a.ConstI64(1).Op(OpPop)
	a.Jump("loop")
	a.Op(OpRet)
	m := singleModule("cancel", Function{Name: "main", Code: assemble(t, a)}, nil)
	limits := DefaultLimits()
	limits.Fuel = MaxFuel
	limits.Timeout = 5 * time.Second
	vm := compile(t, m, limits, nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := vm.Call(ctx, "main", nil)
	if err == nil {
		t.Fatal("cancelled context accepted")
	}
	wantCode(t, err, errs.TaskCancelled)

	ctx2, cancel2 := context.WithCancel(context.Background())
	started := time.AfterFunc(2*time.Millisecond, cancel2)
	defer started.Stop()
	defer cancel2()
	_, err = vm.Call(ctx2, "main", nil)
	if err == nil {
		t.Fatal("runtime cancellation ignored")
	}
	wantCode(t, err, errs.TaskCancelled)
}

func TestHostCalls(t *testing.T) {
	t.Run("args and result", func(t *testing.T) {
		a := NewAssembler()
		a.LoadLocal(0).LoadLocal(1).CallHost(0, 2).Op(OpRet)
		m := singleModule("host", Function{Name: "main", Args: 2, Locals: 2, Code: assemble(t, a)}, []Value{String("panel.test.echo")})
		var gotName string
		var gotArgs []Value
		host := func(ctx context.Context, name string, args []Value) (Value, *errs.Error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Errorf("host context has no deadline")
			}
			gotName = name
			gotArgs = append([]Value(nil), args...)
			// Return a container that mixes the arguments.
			return List([]Value{String("echo"), args[0], args[1]}), nil
		}
		vm := compile(t, m, DefaultLimits(), host)
		got := call(t, vm, "main", Int(7), String("x"))
		if gotName != "panel.test.echo" {
			t.Fatalf("host name = %q", gotName)
		}
		if len(gotArgs) != 2 || gotArgs[0].Kind != KindInt || gotArgs[0].Int != 7 || gotArgs[1].Str != "x" {
			t.Fatalf("host args = %+v", gotArgs)
		}
		if got.Kind != KindList || len(got.List) != 3 || got.List[1].Int != 7 || got.List[2].Str != "x" {
			t.Fatalf("host result = %+v", got)
		}
	})

	t.Run("host mutating args is isolated", func(t *testing.T) {
		a := NewAssembler()
		a.LoadLocal(0).CallHost(0, 1).Op(OpPop)
		a.LoadLocal(0).Op(OpRet)
		m := singleModule("hostmut", Function{Name: "main", Args: 1, Locals: 1, Code: assemble(t, a)}, []Value{String("panel.test.mutate")})
		host := func(ctx context.Context, name string, args []Value) (Value, *errs.Error) {
			if args[0].Kind != KindList || len(args[0].List) != 1 {
				t.Errorf("unexpected host arg: %+v", args)
				return Null(), nil
			}
			args[0].List[0] = Int(999)
			return Null(), nil
		}
		vm := compile(t, m, DefaultLimits(), host)
		got := call(t, vm, "main", List([]Value{Int(1)}))
		if got.Kind != KindList || got.List[0].Int != 1 {
			t.Fatalf("host mutated VM value: %+v", got)
		}
	})

	t.Run("VM mutating result is isolated", func(t *testing.T) {
		a := NewAssembler()
		a.CallHost(0, 0).StoreLocal(0)
		a.LoadLocal(0).ConstStr(1).ConstI64(42).Op(OpSetIndex)
		a.Op(OpRet)
		m := singleModule("hostres", Function{Name: "main", Locals: 1, Code: assemble(t, a)}, []Value{String("panel.test.map"), String("k")})
		hostMap := map[string]Value{"k": Int(0)}
		host := func(ctx context.Context, name string, args []Value) (Value, *errs.Error) {
			return Map(hostMap), nil
		}
		vm := compile(t, m, DefaultLimits(), host)
		got := call(t, vm, "main")
		if got.Kind != KindMap || got.Map["k"].Int != 42 {
			t.Fatalf("VM result = %+v", got)
		}
		if hostMap["k"].Int != 0 {
			t.Fatalf("VM mutated host-owned map: %+v", hostMap)
		}
	})

	t.Run("errors preserve code", func(t *testing.T) {
		a := NewAssembler()
		a.CallHost(0, 0).Op(OpRet)
		m := singleModule("hosterr", Function{Name: "main", Code: assemble(t, a)}, []Value{String("panel.test.deny")})
		host := func(ctx context.Context, name string, args []Value) (Value, *errs.Error) {
			return Null(), errs.New(errs.PermissionDenied, "not allowed")
		}
		vm := compile(t, m, DefaultLimits(), host)
		err := callErr(t, vm, "main")
		wantCode(t, err, errs.PermissionDenied)
		if err.Message != "not allowed" {
			t.Fatalf("message = %q", err.Message)
		}

		// Empty code gets PLUGIN_HOST_DENIED; empty message gets a default.
		host2 := func(ctx context.Context, name string, args []Value) (Value, *errs.Error) {
			return Null(), &errs.Error{}
		}
		vm2 := compile(t, m, DefaultLimits(), host2)
		err2 := callErr(t, vm2, "main")
		wantCode(t, err2, errs.PluginHostDenied)
		if err2.Message == "" {
			t.Fatal("empty message was not filled in")
		}
	})

	t.Run("nil host", func(t *testing.T) {
		a := NewAssembler()
		a.CallHost(0, 0).Op(OpRet)
		m := singleModule("nohost", Function{Name: "main", Code: assemble(t, a)}, []Value{String("panel.test.x")})
		vm := compile(t, m, DefaultLimits(), nil)
		wantCode(t, callErr(t, vm, "main"), errs.PluginHostDenied)
	})

	t.Run("host result output limit", func(t *testing.T) {
		a := NewAssembler()
		a.CallHost(0, 0).Op(OpRet)
		m := singleModule("hostout", Function{Name: "main", Code: assemble(t, a)}, []Value{String("panel.test.big")})
		host := func(ctx context.Context, name string, args []Value) (Value, *errs.Error) {
			return String(strings.Repeat("z", 500)), nil
		}
		limits := DefaultLimits()
		limits.MaxOutput = 100
		vm := compile(t, m, limits, host)
		err := callErr(t, vm, "main")
		wantCode(t, err, errs.PluginMemoryLimit)
		if !strings.Contains(strings.ToLower(err.Message), "output") {
			t.Fatalf("message = %q", err.Message)
		}
	})

	t.Run("panic isolation", func(t *testing.T) {
		codePanic := func() []byte {
			a := NewAssembler()
			a.CallHost(0, 0).Op(OpRet)
			return assemble(t, a)
		}()
		codeOK := func() []byte {
			a := NewAssembler()
			a.CallHost(1, 0).Op(OpRet)
			return assemble(t, a)
		}()
		m := &Module{
			Name:      "panic",
			Version:   FormatVersion,
			Constants: []Value{String("panel.panic"), String("panel.ok")},
			Functions: []Function{
				{Name: "boom", Code: codePanic},
				{Name: "ok", Code: codeOK},
			},
			Exports: map[string]uint16{"boom": 0, "ok": 1},
		}
		host := func(ctx context.Context, name string, args []Value) (Value, *errs.Error) {
			if name == "panel.panic" {
				panic("host exploded")
			}
			return Int(7), nil
		}
		vm := compile(t, m, DefaultLimits(), host)
		err := callErr(t, vm, "boom")
		wantCode(t, err, errs.PluginRuntimeError)
		if !strings.Contains(err.Message, "host exploded") {
			t.Fatalf("panic message = %q", err.Message)
		}
		if got := call(t, vm, "ok"); got.Int != 7 {
			t.Fatalf("VM unusable after host panic: %+v", got)
		}
	})
}

func TestRuntimeErrors(t *testing.T) {
	div := NewAssembler()
	div.ConstI64(1).ConstI64(0).Op(OpDiv).Op(OpRet)
	vm := compile(t, singleModule("div", Function{Name: "main", Code: assemble(t, div)}, nil), DefaultLimits(), nil)
	err := callErr(t, vm, "main")
	wantCode(t, err, errs.PluginRuntimeError)
	if !strings.Contains(strings.ToLower(err.Message), "division") {
		t.Fatalf("division error message = %q", err.Message)
	}

	mod := NewAssembler()
	mod.ConstI64(1).ConstI64(0).Op(OpMod).Op(OpRet)
	vm2 := compile(t, singleModule("mod", Function{Name: "main", Code: assemble(t, mod)}, nil), DefaultLimits(), nil)
	err2 := callErr(t, vm2, "main")
	wantCode(t, err2, errs.PluginRuntimeError)
	if !strings.Contains(strings.ToLower(err2.Message), "modulo") {
		t.Fatalf("modulo error message = %q", err2.Message)
	}

	thr := NewAssembler()
	thr.ConstStr(0).Op(OpThrow)
	thr.Op(OpRet)
	vm3 := compile(t, singleModule("throw", Function{Name: "main", Code: assemble(t, thr)}, []Value{String("boom")}), DefaultLimits(), nil)
	err3 := callErr(t, vm3, "main")
	wantCode(t, err3, errs.PluginRuntimeError)
	if err3.Message != "boom" {
		t.Fatalf("throw message = %q", err3.Message)
	}

	thrBad := NewAssembler()
	thrBad.ConstI64(1).Op(OpThrow)
	thrBad.Op(OpRet)
	vm4 := compile(t, singleModule("throwbad", Function{Name: "main", Code: assemble(t, thrBad)}, nil), DefaultLimits(), nil)
	wantCode(t, callErr(t, vm4, "main"), errs.PluginRuntimeError)
}

func TestMiscRuntimeAndVMHelpers(t *testing.T) {
	a := NewAssembler()
	a.Op(OpNop)
	a.ConstBool(true)
	a.Op(OpDup)
	a.Op(OpPop)
	a.Op(OpNot)
	a.Op(OpRet)
	m := singleModule("misc", Function{Name: "main", Code: assemble(t, a)}, nil)
	vm := compile(t, m, DefaultLimits(), nil)
	if got := call(t, vm, "main"); got.Kind != KindBool || got.Bool {
		t.Fatalf("Nop/Dup/Pop/Not/ConstBool = %+v, want false", got)
	}
	// CallFunction by index, including an out-of-range index.
	v, e := vm.CallFunction(context.Background(), 0, nil)
	if e != nil || v.Kind != KindBool || v.Bool {
		t.Fatalf("CallFunction = %+v, %v", v, e)
	}
	_, e = vm.CallFunction(context.Background(), 9, nil)
	if e == nil {
		t.Fatal("out-of-range CallFunction succeeded")
	}
	wantCode(t, e, errs.InvalidArgument)

	// Clone/Module/Limits helpers.
	cp := vm.Clone()
	if cp == vm || cp == nil || cp.Module() != vm.Module() {
		t.Fatal("Clone did not return a distinct handle sharing the module")
	}
	if lim := cp.Limits(); lim != DefaultLimits() {
		t.Fatalf("Limits = %+v", lim)
	}
	if _, err := New(nil, DefaultLimits(), nil); err == nil {
		t.Fatal("New(nil) succeeded")
	}
	if (*VM)(nil).Module() != nil || (*VM)(nil).Limits() != (Limits{}) {
		t.Fatal("nil VM helper methods misbehaved")
	}
	if _, e := (*VM)(nil).Call(context.Background(), "main", nil); e == nil {
		t.Fatal("nil VM Call succeeded")
	}
}

func TestConcurrentCalls(t *testing.T) {
	a := NewAssembler()
	a.LoadLocal(0).ConstI64(1).Op(OpAdd).Op(OpRet)
	m := singleModule("conc", Function{Name: "main", Args: 1, Locals: 1, Code: assemble(t, a)}, nil)
	vm := compile(t, m, DefaultLimits(), nil)
	const workers = 8
	const iterations = 200
	done := make(chan error, workers)
	for w := 0; w < workers; w++ {
		go func(w int) {
			for i := 0; i < iterations; i++ {
				n := int64(w*iterations + i)
				got, e := vm.Call(context.Background(), "main", []Value{Int(n)})
				if e != nil {
					done <- e
					return
				}
				if got.Kind != KindInt || got.Int != n+1 {
					done <- &errs.Error{Code: errs.Internal, Message: "bad result"}
					return
				}
			}
			done <- nil
		}(w)
	}
	for w := 0; w < workers; w++ {
		if e := <-done; e != nil {
			t.Fatalf("concurrent call failed: %v", e)
		}
	}
}

// --- dev tools -----------------------------------------------------------

func TestDisassembleAndResolveSource(t *testing.T) {
	a := NewAssembler()
	a.LoadLocal(0).ConstI64(1).Op(OpAdd).StoreLocal(0).LoadLocal(0).Op(OpRet)
	fn := Function{Name: "main", Args: 1, Locals: 1, Code: assemble(t, a)}
	m := &Module{
		Name:      "dis",
		Version:   FormatVersion,
		Constants: []Value{String("hello"), Bytes([]byte{1, 2})},
		Functions: []Function{fn},
		Exports:   map[string]uint16{"main": 0, "alias": 0},
		SourceMap: []SourceEntry{
			{Func: 0, PC: 0, File: "main.nxs", Line: 12},
			{Func: 0, PC: 3, File: "main.nxs", Line: 13},
			{Func: 0, PC: 16, File: "main.nxs", Line: 14},
		},
	}
	if err := Validate(m); err != nil {
		t.Fatalf("validate: %v", err)
	}
	out := Disassemble(m)
	for _, want := range []string{
		`module "dis" version 1`,
		`constants:`,
		`[0] string "hello"`,
		`[1] bytes[2]`,
		`#0 "main" args=1 locals=1`,
		`LOAD_LOCAL`,
		`I64`,
		`ADD`,
		`STORE_LOCAL`,
		`RET`,
		`exports:`,
		`"alias" -> #0`,
		`source:`,
		`"main.nxs":13`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("disassembly missing %q:\n%s", want, out)
		}
	}
	if Disassemble(nil) == "" {
		t.Fatal("Disassemble(nil) returned empty string")
	}
	// Malformed code must not panic.
	bad := &Module{Name: "bad", Version: FormatVersion, Functions: []Function{{Name: "f", Code: []byte{0xff, OpConstI64, 1}}}}
	if Disassemble(bad) == "" {
		t.Fatal("Disassemble(bad) returned empty string")
	}

	file, line := ResolveSource(m, "main", 0)
	if file != "main.nxs" || line != 12 {
		t.Fatalf("ResolveSource main pc0 = %q:%d", file, line)
	}
	file, line = ResolveSource(m, "main", 10)
	if file != "main.nxs" || line != 13 {
		t.Fatalf("ResolveSource main pc10 = %q:%d", file, line)
	}
	file, line = ResolveSource(m, "alias", 20)
	if file != "main.nxs" || line != 14 {
		t.Fatalf("ResolveSource alias pc20 = %q:%d", file, line)
	}
	if f, l := ResolveSource(m, "missing", 0); f != "" || l != 0 {
		t.Fatalf("ResolveSource missing = %q:%d", f, l)
	}
	if f, l := ResolveSource(nil, "main", 0); f != "" || l != 0 {
		t.Fatalf("ResolveSource nil = %q:%d", f, l)
	}
}

// --- safety guarantees and performance -----------------------------------

func TestNoForbiddenImports(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	allowed := map[string]bool{
		"bytes":           true,
		"context":         true,
		"encoding/binary": true,
		"errors":          true,
		"fmt":             true,
		"math":            true,
		"sort":            true,
		"strconv":         true,
		"strings":         true,
		"time":            true,
		"unicode/utf8":    true,
		"github.com/zhangsen0/nexpanel/internal/errs": true,
	}
	fset := token.NewFileSet()
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if bytes.Contains(src, []byte("//go:linkname")) || bytes.Contains(src, []byte("//go:cgo_")) {
			t.Fatalf("%s contains a forbidden compiler directive", name)
		}
		f, err := parser.ParseFile(fset, name, src, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("bad import in %s: %v", name, err)
			}
			if !allowed[path] {
				t.Fatalf("%s imports %q, which is not in the pure stdlib whitelist", name, path)
			}
		}
	}
}

func TestCallAllocsBounded(t *testing.T) {
	a := NewAssembler()
	a.LoadLocal(0).ConstI64(1).Op(OpAdd).Op(OpRet)
	m := singleModule("alloc", Function{Name: "main", Args: 1, Locals: 1, Code: assemble(t, a)}, nil)
	vm := compile(t, m, DefaultLimits(), nil)
	ctx := context.Background()
	allocs := testing.AllocsPerRun(200, func() {
		v, e := vm.Call(ctx, "main", []Value{Int(1)})
		if e != nil || v.Int != 2 {
			t.Fatalf("call failed: %v %+v", e, v)
		}
	})
	if allocs > 64 {
		t.Fatalf("simple call allocates %.1f objects, want <= 64", allocs)
	}
	t.Logf("simple call allocations: %.1f", allocs)
}

func BenchmarkSimpleCall(b *testing.B) {
	a := NewAssembler()
	a.LoadLocal(0).ConstI64(1).Op(OpAdd).Op(OpRet)
	code, err := a.Resolve()
	if err != nil {
		b.Fatal(err)
	}
	m := singleModule("bench", Function{Name: "main", Args: 1, Locals: 1, Code: code}, nil)
	raw, err := Encode(m)
	if err != nil {
		b.Fatal(err)
	}
	decoded, err := Decode(raw)
	if err != nil {
		b.Fatal(err)
	}
	vm, err := New(decoded, DefaultLimits(), nil)
	if err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	args := []Value{Int(1)}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		v, e := vm.Call(ctx, "main", args)
		if e != nil || v.Int != 2 {
			b.Fatalf("call failed: %v %+v", e, v)
		}
	}
}
