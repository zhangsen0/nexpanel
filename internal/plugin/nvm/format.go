// Package nvm implements the NexPanel Virtual Machine (NVM), a small,
// deterministic stack VM with no native FFI and no direct host I/O.
package nvm

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

// File format constants.
const (
	Magic          = "NVM1"
	FormatVersion  = uint16(1)
	MaxModuleBytes = 16 * 1024 * 1024
	MaxFuncs       = 4096
	MaxConsts      = 65535
	MaxLocals      = 4096
	MaxFuncDepth   = 64
	MaxStack       = 256
	MaxFuel        = 10_000_000
)

// ValueKind identifies the runtime value type.
type ValueKind uint8

const (
	KindNull ValueKind = iota
	KindBool
	KindInt
	KindString
	KindBytes
	KindList
	KindMap
)

// Value is the only runtime value type. Plugins cannot create pointers,
// handles, sockets, file descriptors or native functions.
type Value struct {
	Kind  ValueKind
	Bool  bool
	Int   int64
	Str   string
	Bytes []byte
	List  []Value
	Map   map[string]Value
}

func Null() Value                  { return Value{Kind: KindNull} }
func Bool(v bool) Value            { return Value{Kind: KindBool, Bool: v} }
func Int(v int64) Value            { return Value{Kind: KindInt, Int: v} }
func String(v string) Value        { return Value{Kind: KindString, Str: v} }
func Bytes(v []byte) Value         { return Value{Kind: KindBytes, Bytes: v} }
func List(v []Value) Value         { return Value{Kind: KindList, List: v} }
func Map(v map[string]Value) Value { return Value{Kind: KindMap, Map: v} }

// Interface converts a value to a JSON-friendly Go value.
func (v Value) Interface() any {
	switch v.Kind {
	case KindNull:
		return nil
	case KindBool:
		return v.Bool
	case KindInt:
		return v.Int
	case KindString:
		return v.Str
	case KindBytes:
		return v.Bytes
	case KindList:
		out := make([]any, len(v.List))
		for i := range v.List {
			out[i] = v.List[i].Interface()
		}
		return out
	case KindMap:
		out := make(map[string]any, len(v.Map))
		for k := range v.Map {
			out[k] = v.Map[k].Interface()
		}
		return out
	}
	return nil
}

// FromInterface converts JSON-like data into a VM value.
func FromInterface(x any) Value {
	switch t := x.(type) {
	case nil:
		return Null()
	case bool:
		return Bool(t)
	case int:
		return Int(int64(t))
	case int64:
		return Int(t)
	case float64:
		return Int(int64(t))
	case string:
		return String(t)
	case []byte:
		return Bytes(append([]byte(nil), t...))
	case []any:
		out := make([]Value, len(t))
		for i := range t {
			out[i] = FromInterface(t[i])
		}
		return List(out)
	case []Value:
		return List(append([]Value(nil), t...))
	case map[string]any:
		out := make(map[string]Value, len(t))
		for k, v := range t {
			out[k] = FromInterface(v)
		}
		return Map(out)
	case map[string]Value:
		return Map(t)
	default:
		return String(fmt.Sprint(t))
	}
}

// Truthy is the VM's deterministic truth rule.
func (v Value) Truthy() bool {
	switch v.Kind {
	case KindNull:
		return false
	case KindBool:
		return v.Bool
	case KindInt:
		return v.Int != 0
	case KindString:
		return v.Str != ""
	case KindBytes:
		return len(v.Bytes) != 0
	case KindList:
		return len(v.List) != 0
	case KindMap:
		return len(v.Map) != 0
	}
	return false
}

// Size estimates memory used by a value, with a cap to avoid overflow.
func (v Value) Size() int64 {
	switch v.Kind {
	case KindString:
		return int64(len(v.Str) + 16)
	case KindBytes:
		return int64(len(v.Bytes) + 16)
	case KindList:
		var n int64 = 16
		for i := range v.List {
			n += v.List[i].Size()
			if n > math.MaxInt64/2 {
				return math.MaxInt64 / 2
			}
		}
		return n
	case KindMap:
		var n int64 = 16
		for k, vv := range v.Map {
			n += int64(len(k)) + 16 + vv.Size()
			if n > math.MaxInt64/2 {
				return math.MaxInt64 / 2
			}
		}
		return n
	default:
		return 16
	}
}

// Opcode values. They are part of the frozen NVM ABI.
const (
	OpNop         byte = 0x00
	OpConstNull   byte = 0x01
	OpConstBool   byte = 0x02
	OpConstI64    byte = 0x03
	OpConstStr    byte = 0x04
	OpConstBytes  byte = 0x05
	OpLoadLocal   byte = 0x06
	OpStoreLocal  byte = 0x07
	OpPop         byte = 0x08
	OpDup         byte = 0x09
	OpAdd         byte = 0x10
	OpSub         byte = 0x11
	OpMul         byte = 0x12
	OpDiv         byte = 0x13
	OpMod         byte = 0x14
	OpConcat      byte = 0x15
	OpNeg         byte = 0x16
	OpEq          byte = 0x20
	OpNe          byte = 0x21
	OpLt          byte = 0x22
	OpLe          byte = 0x23
	OpGt          byte = 0x24
	OpGe          byte = 0x25
	OpNot         byte = 0x26
	OpListNew     byte = 0x30
	OpMapNew      byte = 0x31
	OpIndex       byte = 0x32
	OpSetIndex    byte = 0x33
	OpLen         byte = 0x34
	OpJump        byte = 0x40
	OpJumpIfFalse byte = 0x41
	OpJumpIfTrue  byte = 0x42
	OpCall        byte = 0x43
	OpCallHost    byte = 0x44
	OpRet         byte = 0x45
	OpThrow       byte = 0x46
)

// Function is a verified function body. Code uses absolute instruction offsets
// for jumps within the function.
type Function struct {
	Name   string
	Args   uint16
	Locals uint16
	Code   []byte
}

// SourceEntry maps one instruction offset to a source file and line.
type SourceEntry struct {
	Func uint16
	PC   uint32
	File string
	Line uint32
}

// Module is the decoded NVM module.
type Module struct {
	Name      string
	Version   uint16
	Constants []Value
	Functions []Function
	Exports   map[string]uint16
	SourceMap []SourceEntry
}

// Limits bounds one synchronous VM invocation.
type Limits struct {
	Fuel        uint64
	StackDepth  int
	MemoryBytes int64
	Timeout     time.Duration
	MaxOutput   int64
}

// DefaultLimits returns the documented initial safety limits.
func DefaultLimits() Limits {
	return Limits{
		Fuel:        1_000_000,
		StackDepth:  MaxStack,
		MemoryBytes: 4 * 1024 * 1024,
		Timeout:     5 * time.Second,
		MaxOutput:   1 * 1024 * 1024,
	}
}

// Normalize clamps limits to hard safety caps.
func (l Limits) Normalize() Limits {
	if l.Fuel == 0 || l.Fuel > MaxFuel {
		l.Fuel = 1_000_000
	}
	if l.StackDepth <= 0 || l.StackDepth > MaxStack {
		l.StackDepth = MaxStack
	}
	if l.MemoryBytes <= 0 || l.MemoryBytes > 4*1024*1024 {
		l.MemoryBytes = 4 * 1024 * 1024
	}
	if l.Timeout <= 0 {
		l.Timeout = 5 * time.Second
	} else if l.Timeout > 5*time.Minute {
		l.Timeout = 5 * time.Minute
	}
	if l.MaxOutput <= 0 || l.MaxOutput > 1024*1024 {
		l.MaxOutput = 1024 * 1024
	}
	return l
}

// HostCall is injected by the core. The core supplies plugin identity and the
// user permission snapshot; the plugin can only pass the name and arguments.
type HostCall func(ctx context.Context, name string, args []Value) (Value, *errs.Error)

// Instruction size helper used by the validator and disassembler. It returns
// the total encoded length for the instruction at code[pc], or an error for an
// unknown/truncated instruction.
func InstructionSize(code []byte, pc int) (int, error) {
	if pc < 0 || pc >= len(code) {
		return 0, fmt.Errorf("pc out of range")
	}
	op := code[pc]
	size := 1
	switch op {
	case OpNop, OpConstNull, OpPop, OpDup, OpAdd, OpSub, OpMul, OpDiv, OpMod,
		OpConcat, OpNeg, OpEq, OpNe, OpLt, OpLe, OpGt, OpGe, OpNot, OpIndex,
		OpSetIndex, OpLen, OpRet, OpThrow:
	case OpConstBool:
		size += 1
	case OpConstI64:
		size += 8
	case OpConstStr, OpConstBytes, OpJump, OpJumpIfFalse, OpJumpIfTrue, OpListNew, OpMapNew:
		size += 4
	case OpLoadLocal, OpStoreLocal, OpCall, OpCallHost:
		size += 2
		if op == OpCallHost {
			// OpCallHost: u16 const index + u16 argc
			size += 2
		}
	default:
		return 0, fmt.Errorf("unknown opcode 0x%02x", op)
	}
	if pc+size > len(code) {
		return 0, fmt.Errorf("truncated instruction at pc %d", pc)
	}
	return size, nil
}

func putU16(b []byte, v uint16) { binary.BigEndian.PutUint16(b, v) }
func putU32(b []byte, v uint32) { binary.BigEndian.PutUint32(b, v) }
func putU64(b []byte, v uint64) { binary.BigEndian.PutUint64(b, v) }
