package nvm

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

// Additional verifier limits. They are deliberately conservative: a module
// that hits one of these limits is malformed or trying to exhaust the host
// during decode/validation.
const (
	// maxValueDepth is the deepest nesting allowed for constants.
	maxValueDepth = 64
	// maxCloneDepth bounds value nesting when a value crosses the VM boundary
	// (arguments, host calls, return values). It also turns cyclic values from
	// an untrusted host into an error instead of a stack overflow.
	maxCloneDepth = 512
	// maxConstNodes is the total number of Value nodes in the constant pool.
	maxConstNodes = 1 << 16
	// maxExports and maxSourceEntries bound the remaining sections.
	maxExports       = 1 << 16
	maxSourceEntries = 1 << 20
	// maxValueNodes bounds one traversal of a value graph (size, cloning and
	// equality). It stops shared-reference DAGs from expanding exponentially
	// while still allowing any value that fits in the documented limits.
	maxValueNodes = 1 << 20
	// listElemBytes and mapEntryBytes approximate the Go heap cost of one
	// element/entry when the interpreter tracks allocations.
	listElemBytes = 96
	mapEntryBytes = 160
)

func invalidModule(format string, args ...any) *errs.Error {
	return errs.New(errs.PluginInvalid, fmt.Sprintf(format, args...))
}

// Validate checks every structural rule of the frozen NVM format. It returns
// nil for a valid module and a *errs.Error with code PLUGIN_INVALID otherwise.
//
// Validation covers: version, section limits, the constant pool (including
// list and map constants), function headers, instruction encoding, operand
// bounds, constant kinds, jump targets (must be an instruction boundary and
// inside the body), static operand stack depth (<= MaxStack), "code ends with
// RET", exports and source-map indices.
func Validate(m *Module) *errs.Error {
	if m == nil {
		return invalidModule("nil module")
	}
	if m.Version != FormatVersion {
		return invalidModule("unsupported module version %d (want %d)", m.Version, FormatVersion)
	}
	if len(m.Name) > math.MaxUint16 {
		return invalidModule("module name is too long (%d bytes)", len(m.Name))
	}
	if len(m.Constants) > MaxConsts {
		return invalidModule("too many constants: %d (max %d)", len(m.Constants), MaxConsts)
	}
	nodes := 0
	for i := range m.Constants {
		if err := validateValue(m.Constants[i], 0, &nodes); err != nil {
			return invalidModule("constant %d: %s", i, err.Message)
		}
	}
	if len(m.Functions) > MaxFuncs {
		return invalidModule("too many functions: %d (max %d)", len(m.Functions), MaxFuncs)
	}
	if len(m.Exports) > maxExports {
		return invalidModule("too many exports: %d (max %d)", len(m.Exports), maxExports)
	}
	for name, idx := range m.Exports {
		if len(name) > math.MaxUint16 {
			return invalidModule("export name is too long (%d bytes)", len(name))
		}
		if int(idx) >= len(m.Functions) {
			return invalidModule("export %q references missing function %d", name, idx)
		}
	}

	// Remember instruction boundaries only for functions referenced by the
	// source map; the map is validated after all functions.
	needStarts := make([]bool, len(m.Functions))
	for _, se := range m.SourceMap {
		if int(se.Func) < len(m.Functions) {
			needStarts[se.Func] = true
		}
	}
	startsByFunc := make(map[uint16][]bool)
	totalCode := int64(0)
	for i := range m.Functions {
		fn := &m.Functions[i]
		if len(fn.Name) > math.MaxUint16 {
			return invalidModule("function %d: name is too long (%d bytes)", i, len(fn.Name))
		}
		if fn.Args > fn.Locals {
			return invalidModule("function %q: args %d exceed locals %d", fn.Name, fn.Args, fn.Locals)
		}
		if fn.Locals > MaxLocals {
			return invalidModule("function %q: locals %d exceed max %d", fn.Name, fn.Locals, MaxLocals)
		}
		if len(fn.Code) == 0 {
			return invalidModule("function %q: empty code", fn.Name)
		}
		if len(fn.Code) > MaxModuleBytes {
			return invalidModule("function %q: code length %d exceeds module limit", fn.Name, len(fn.Code))
		}
		totalCode += int64(len(fn.Code))
		if totalCode > MaxModuleBytes {
			return invalidModule("total function code exceeds module limit %d", MaxModuleBytes)
		}
		starts, err := validateFunction(m, fn, needStarts[i])
		if err != nil {
			return err
		}
		if needStarts[i] {
			startsByFunc[uint16(i)] = starts
		}
	}

	if len(m.SourceMap) > maxSourceEntries {
		return invalidModule("too many source-map entries: %d (max %d)", len(m.SourceMap), maxSourceEntries)
	}
	for i, se := range m.SourceMap {
		if int(se.Func) >= len(m.Functions) {
			return invalidModule("source-map entry %d references missing function %d", i, se.Func)
		}
		if len(se.File) > math.MaxUint16 {
			return invalidModule("source-map entry %d: file name is too long (%d bytes)", i, len(se.File))
		}
		starts := startsByFunc[se.Func]
		if int(se.PC) >= len(starts) || !starts[se.PC] {
			return invalidModule("source-map entry %d: pc %d is not an instruction boundary in function %q", i, se.PC, m.Functions[se.Func].Name)
		}
	}

	if size := moduleEncodedSize(m); size > MaxModuleBytes {
		return invalidModule("encoded module would be %d bytes (max %d)", size, MaxModuleBytes)
	}
	return nil
}

// validateValue checks a constant recursively, adding each Value node to the
// shared counter. List and map constants are fully supported.
func validateValue(v Value, depth int, nodes *int) *errs.Error {
	if depth > maxValueDepth {
		return invalidModule("constant nesting exceeds %d", maxValueDepth)
	}
	(*nodes)++
	if *nodes > maxConstNodes {
		return invalidModule("constant pool exceeds %d values", maxConstNodes)
	}
	switch v.Kind {
	case KindNull, KindBool, KindInt:
		return nil
	case KindString:
		if len(v.Str) > math.MaxUint16 {
			return invalidModule("string is too long (%d bytes, max %d)", len(v.Str), math.MaxUint16)
		}
		return nil
	case KindBytes:
		if uint64(len(v.Bytes)) > math.MaxUint32 {
			return invalidModule("byte string is too long (%d bytes)", len(v.Bytes))
		}
		return nil
	case KindList:
		if uint64(len(v.List)) > math.MaxUint32 {
			return invalidModule("list constant is too long (%d elements)", len(v.List))
		}
		for i := range v.List {
			if err := validateValue(v.List[i], depth+1, nodes); err != nil {
				return err
			}
		}
		return nil
	case KindMap:
		if uint64(len(v.Map)) > math.MaxUint32 {
			return invalidModule("map constant is too long (%d entries)", len(v.Map))
		}
		for k := range v.Map {
			if len(k) > math.MaxUint16 {
				return invalidModule("map key is too long (%d bytes)", len(k))
			}
		}
		for _, vv := range v.Map {
			if err := validateValue(vv, depth+1, nodes); err != nil {
				return err
			}
		}
		return nil
	default:
		return invalidModule("unknown value kind %d", v.Kind)
	}
}

// validateFunction verifies one function body and returns its instruction
// boundary table (starts[pc] is true when pc starts an instruction).
func validateFunction(m *Module, fn *Function, keepStarts bool) ([]bool, *errs.Error) {
	code := fn.Code
	n := len(code)
	starts := make([]bool, n+1)
	lastOp := byte(0)

	// Pass 1: linear decode. This establishes instruction boundaries and
	// guarantees every operand is readable.
	for pc := 0; pc < n; {
		size, err := InstructionSize(code, pc)
		if err != nil {
			return nil, invalidModule("function %q: %s", fn.Name, err)
		}
		starts[pc] = true
		lastOp = code[pc]
		pc += size
	}

	// Pass 2: operand validation against the complete boundary table.
	for pc := 0; pc < n; {
		op := code[pc]
		size := int(instructionLen(op))
		switch op {
		case OpConstBool:
			if b := code[pc+1]; b > 1 {
				return nil, invalidModule("function %q pc %d: BOOL operand %d is not 0 or 1", fn.Name, pc, b)
			}
		case OpConstStr, OpConstBytes:
			idx := binary.BigEndian.Uint32(code[pc+1:])
			if int(idx) >= len(m.Constants) {
				return nil, invalidModule("function %q pc %d: constant index %d out of range", fn.Name, pc, idx)
			}
			want := KindString
			if op == OpConstBytes {
				want = KindBytes
			}
			if m.Constants[idx].Kind != want {
				return nil, invalidModule("function %q pc %d: constant %d has kind %s, want %s", fn.Name, pc, idx, kindName(m.Constants[idx].Kind), kindName(want))
			}
		case OpLoadLocal, OpStoreLocal:
			slot := binary.BigEndian.Uint16(code[pc+1:])
			if slot >= fn.Locals {
				return nil, invalidModule("function %q pc %d: local slot %d out of range (locals=%d)", fn.Name, pc, slot, fn.Locals)
			}
		case OpJump, OpJumpIfFalse, OpJumpIfTrue:
			target := binary.BigEndian.Uint32(code[pc+1:])
			if uint64(target) >= uint64(n) || !starts[target] {
				return nil, invalidModule("function %q pc %d: jump target %d is not an instruction boundary", fn.Name, pc, target)
			}
		case OpCall:
			idx := binary.BigEndian.Uint16(code[pc+1:])
			if int(idx) >= len(m.Functions) {
				return nil, invalidModule("function %q pc %d: function index %d out of range", fn.Name, pc, idx)
			}
		case OpCallHost:
			idx := binary.BigEndian.Uint16(code[pc+1:])
			argc := binary.BigEndian.Uint16(code[pc+3:])
			if int(idx) >= len(m.Constants) {
				return nil, invalidModule("function %q pc %d: host name constant index %d out of range", fn.Name, pc, idx)
			}
			if m.Constants[idx].Kind != KindString {
				return nil, invalidModule("function %q pc %d: host name constant %d is not a string", fn.Name, pc, idx)
			}
			if int(argc) > MaxStack {
				return nil, invalidModule("function %q pc %d: CALL_HOST argc %d exceeds stack limit %d", fn.Name, pc, argc, MaxStack)
			}
		case OpListNew:
			count := binary.BigEndian.Uint32(code[pc+1:])
			if count > MaxStack {
				return nil, invalidModule("function %q pc %d: LIST_NEW count %d exceeds stack limit %d", fn.Name, pc, count, MaxStack)
			}
		case OpMapNew:
			count := binary.BigEndian.Uint32(code[pc+1:])
			if count > MaxStack/2 {
				return nil, invalidModule("function %q pc %d: MAP_NEW count %d exceeds stack limit %d/2", fn.Name, pc, count, MaxStack)
			}
		}
		pc += size
	}

	// The code must end with RET. Checking the last *instruction* (rather than
	// the last byte) prevents an immediate operand ending in 0x45 from passing.
	if lastOp != OpRet {
		return nil, invalidModule("function %q: code must end with RET", fn.Name)
	}

	// Pass 3: abstract stack-height dataflow over reachable instructions.
	// Unreachable instructions were still decoded and had their operands
	// checked above. Any inconsistency between paths is a verifier error.
	heights := map[int]int{0: 0}
	work := []int{0}
	for len(work) > 0 {
		pc := work[len(work)-1]
		work = work[:len(work)-1]
		h := heights[pc]
		op := code[pc]
		size := int(instructionLen(op))
		pops, pushes, target, hasTarget, fallsThrough, terminates, err := stackEffect(fn, pc, op, m)
		if err != nil {
			return nil, err
		}
		if h < pops {
			return nil, invalidModule("function %q pc %d: operand stack underflow (have %d, need %d)", fn.Name, pc, h, pops)
		}
		nh := h - pops + pushes
		if nh > MaxStack {
			return nil, invalidModule("function %q pc %d: operand stack depth %d exceeds max %d", fn.Name, pc, nh, MaxStack)
		}
		addSuccessor := func(succ int) *errs.Error {
			if succ < 0 || succ >= n {
				return invalidModule("function %q pc %d: control falls off end of code", fn.Name, pc)
			}
			if prev, ok := heights[succ]; ok {
				if prev != nh {
					return invalidModule("function %q pc %d: inconsistent stack height at pc %d (%d vs %d)", fn.Name, pc, succ, prev, nh)
				}
				return nil
			}
			heights[succ] = nh
			work = append(work, succ)
			return nil
		}
		if hasTarget {
			if err := addSuccessor(target); err != nil {
				return nil, err
			}
		}
		if fallsThrough && !terminates {
			if err := addSuccessor(pc + size); err != nil {
				return nil, err
			}
		}
	}
	if !keepStarts {
		return nil, nil
	}
	return starts, nil
}

// stackEffect returns the static pops/pushes and successor flags of op at pc.
// It assumes pass 1 already validated all operands.
func stackEffect(fn *Function, pc int, op byte, m *Module) (pops, pushes int, target int, hasTarget, fallsThrough, terminates bool, err *errs.Error) {
	code := fn.Code
	switch op {
	case OpNop:
		return 0, 0, 0, false, true, false, nil
	case OpConstNull, OpConstBool, OpConstI64, OpConstStr, OpConstBytes, OpLoadLocal:
		return 0, 1, 0, false, true, false, nil
	case OpStoreLocal, OpPop:
		return 1, 0, 0, false, true, false, nil
	case OpDup:
		return 1, 2, 0, false, true, false, nil
	case OpAdd, OpSub, OpMul, OpDiv, OpMod, OpConcat, OpEq, OpNe, OpLt, OpLe, OpGt, OpGe, OpIndex:
		return 2, 1, 0, false, true, false, nil
	case OpNeg, OpNot, OpLen:
		return 1, 1, 0, false, true, false, nil
	case OpSetIndex:
		return 3, 1, 0, false, true, false, nil
	case OpListNew:
		n := int(binary.BigEndian.Uint32(code[pc+1:]))
		return n, 1, 0, false, true, false, nil
	case OpMapNew:
		n := int(binary.BigEndian.Uint32(code[pc+1:])) * 2
		return n, 1, 0, false, true, false, nil
	case OpJump:
		t := int(binary.BigEndian.Uint32(code[pc+1:]))
		return 0, 0, t, true, false, true, nil
	case OpJumpIfFalse, OpJumpIfTrue:
		t := int(binary.BigEndian.Uint32(code[pc+1:]))
		return 1, 0, t, true, true, false, nil
	case OpCall:
		idx := binary.BigEndian.Uint16(code[pc+1:])
		if int(idx) >= len(m.Functions) {
			return 0, 0, 0, false, false, false, invalidModule("function %q pc %d: function index %d out of range", fn.Name, pc, idx)
		}
		argc := int(m.Functions[idx].Args)
		return argc, 1, 0, false, true, false, nil
	case OpCallHost:
		argc := int(binary.BigEndian.Uint16(code[pc+3:]))
		return argc, 1, 0, false, true, false, nil
	case OpRet, OpThrow:
		return 1, 0, 0, false, false, true, nil
	default:
		return 0, 0, 0, false, false, false, invalidModule("function %q pc %d: unknown opcode 0x%02x", fn.Name, pc, op)
	}
}

// instructionLen returns the encoded length of op. It is used by the
// interpreter's hot loop; unknown opcodes return 0 and are rejected at runtime.
func instructionLen(op byte) int {
	switch op {
	case OpNop, OpConstNull, OpPop, OpDup, OpAdd, OpSub, OpMul, OpDiv, OpMod,
		OpConcat, OpNeg, OpEq, OpNe, OpLt, OpLe, OpGt, OpGe, OpNot, OpIndex,
		OpSetIndex, OpLen, OpRet, OpThrow:
		return 1
	case OpConstBool:
		return 2
	case OpConstI64:
		return 9
	case OpConstStr, OpConstBytes, OpJump, OpJumpIfFalse, OpJumpIfTrue, OpListNew, OpMapNew:
		return 5
	case OpLoadLocal, OpStoreLocal, OpCall:
		return 3
	case OpCallHost:
		return 5
	default:
		return 0
	}
}

func kindName(k ValueKind) string {
	switch k {
	case KindNull:
		return "null"
	case KindBool:
		return "bool"
	case KindInt:
		return "int"
	case KindString:
		return "string"
	case KindBytes:
		return "bytes"
	case KindList:
		return "list"
	case KindMap:
		return "map"
	default:
		return fmt.Sprintf("kind(%d)", k)
	}
}
