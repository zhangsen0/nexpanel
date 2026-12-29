package nvm

import (
	"encoding/binary"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Disassemble renders a module as a stable human-readable listing. It is a
// development aid: malformed or unknown bytes are shown as .byte and never
// panic. It does not validate the module.
func Disassemble(m *Module) string {
	if m == nil {
		return "<nil module>\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "module %q version %d\n", m.Name, m.Version)
	if len(m.Constants) > 0 {
		b.WriteString("constants:\n")
		for i := range m.Constants {
			fmt.Fprintf(&b, "  [%d] %s\n", i, describeValue(m.Constants[i], 0))
		}
	}
	b.WriteString("functions:\n")
	for fi := range m.Functions {
		fn := &m.Functions[fi]
		fmt.Fprintf(&b, "  #%d %q args=%d locals=%d code=%d\n", fi, fn.Name, fn.Args, fn.Locals, len(fn.Code))
		pc := 0
		for pc < len(fn.Code) {
			op := fn.Code[pc]
			size, err := InstructionSize(fn.Code, pc)
			if err != nil {
				fmt.Fprintf(&b, "    %04d  .byte 0x%02x\n", pc, op)
				pc++
				continue
			}
			name := opcodeName(op)
			operand := describeOperand(m, fn.Code, pc, op)
			if operand == "" {
				fmt.Fprintf(&b, "    %04d  %s\n", pc, name)
			} else {
				fmt.Fprintf(&b, "    %04d  %-14s %s\n", pc, name, operand)
			}
			pc += size
		}
	}
	if len(m.Exports) > 0 {
		names := make([]string, 0, len(m.Exports))
		for name := range m.Exports {
			names = append(names, name)
		}
		sort.Strings(names)
		b.WriteString("exports:\n")
		for _, name := range names {
			fmt.Fprintf(&b, "  %q -> #%d\n", name, m.Exports[name])
		}
	}
	if len(m.SourceMap) > 0 {
		b.WriteString("source:\n")
		for _, se := range m.SourceMap {
			fmt.Fprintf(&b, "  #%d pc %d -> %q:%d\n", se.Func, se.PC, se.File, se.Line)
		}
	}
	return b.String()
}

func describeOperand(m *Module, code []byte, pc int, op byte) string {
	switch op {
	case OpConstBool:
		if code[pc+1] != 0 {
			return "true"
		}
		return "false"
	case OpConstI64:
		return strconv.FormatInt(int64(binary.BigEndian.Uint64(code[pc+1:])), 10)
	case OpConstStr, OpConstBytes:
		idx := binary.BigEndian.Uint32(code[pc+1:])
		if int(idx) < len(m.Constants) {
			return fmt.Sprintf("#%d %s", idx, describeValue(m.Constants[idx], 0))
		}
		return fmt.Sprintf("#%d <out of range>", idx)
	case OpLoadLocal, OpStoreLocal:
		return fmt.Sprintf("%d", binary.BigEndian.Uint16(code[pc+1:]))
	case OpListNew, OpMapNew:
		return fmt.Sprintf("%d", binary.BigEndian.Uint32(code[pc+1:]))
	case OpJump, OpJumpIfFalse, OpJumpIfTrue:
		return fmt.Sprintf("-> %d", binary.BigEndian.Uint32(code[pc+1:]))
	case OpCall:
		idx := binary.BigEndian.Uint16(code[pc+1:])
		if int(idx) < len(m.Functions) {
			return fmt.Sprintf("#%d %q", idx, m.Functions[idx].Name)
		}
		return fmt.Sprintf("#%d <out of range>", idx)
	case OpCallHost:
		idx := binary.BigEndian.Uint16(code[pc+1:])
		argc := binary.BigEndian.Uint16(code[pc+3:])
		if int(idx) < len(m.Constants) && m.Constants[idx].Kind == KindString {
			return fmt.Sprintf("%q argc=%d", m.Constants[idx].Str, argc)
		}
		return fmt.Sprintf("#%d argc=%d", idx, argc)
	}
	return ""
}

func describeValue(v Value, depth int) string {
	switch v.Kind {
	case KindNull:
		return "null"
	case KindBool:
		if v.Bool {
			return "true"
		}
		return "false"
	case KindInt:
		return fmt.Sprintf("int %d", v.Int)
	case KindString:
		return "string " + quotePreview(v.Str)
	case KindBytes:
		return fmt.Sprintf("bytes[%d]", len(v.Bytes))
	case KindList:
		if depth >= 1 {
			return fmt.Sprintf("list[%d]", len(v.List))
		}
		parts := make([]string, len(v.List))
		for i := range v.List {
			parts[i] = describeValue(v.List[i], depth+1)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case KindMap:
		if depth >= 1 {
			return fmt.Sprintf("map[%d]", len(v.Map))
		}
		keys := make([]string, 0, len(v.Map))
		for k := range v.Map {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = strconv.Quote(k) + ": " + describeValue(v.Map[k], depth+1)
		}
		return "{" + strings.Join(parts, ", ") + "}"
	default:
		return fmt.Sprintf("kind(%d)", v.Kind)
	}
}

func quotePreview(s string) string {
	const max = 64
	if len(s) <= max {
		return strconv.Quote(s)
	}
	return strconv.Quote(s[:max]) + "..."
}

// ResolveSource maps a function name (or export name) and instruction pc to
// the closest source-map entry at or before pc. It returns ("", 0) when no
// entry applies.
func ResolveSource(mod *Module, fn string, pc uint32) (file string, line uint32) {
	if mod == nil {
		return "", 0
	}
	idx := -1
	for i := range mod.Functions {
		if mod.Functions[i].Name == fn {
			idx = i
			break
		}
	}
	if idx < 0 {
		if ex, ok := mod.Exports[fn]; ok {
			idx = int(ex)
		}
	}
	if idx < 0 {
		return "", 0
	}
	found := false
	best := uint32(0)
	for _, se := range mod.SourceMap {
		if int(se.Func) != idx || se.PC > pc {
			continue
		}
		if !found || se.PC >= best {
			found = true
			best = se.PC
			file = se.File
			line = se.Line
		}
	}
	return file, line
}

func opcodeName(op byte) string {
	switch op {
	case OpNop:
		return "NOP"
	case OpConstNull:
		return "NULL"
	case OpConstBool:
		return "BOOL"
	case OpConstI64:
		return "I64"
	case OpConstStr:
		return "STR"
	case OpConstBytes:
		return "BYTES"
	case OpLoadLocal:
		return "LOAD_LOCAL"
	case OpStoreLocal:
		return "STORE_LOCAL"
	case OpPop:
		return "POP"
	case OpDup:
		return "DUP"
	case OpAdd:
		return "ADD"
	case OpSub:
		return "SUB"
	case OpMul:
		return "MUL"
	case OpDiv:
		return "DIV"
	case OpMod:
		return "MOD"
	case OpConcat:
		return "CONCAT"
	case OpNeg:
		return "NEG"
	case OpEq:
		return "EQ"
	case OpNe:
		return "NE"
	case OpLt:
		return "LT"
	case OpLe:
		return "LE"
	case OpGt:
		return "GT"
	case OpGe:
		return "GE"
	case OpNot:
		return "NOT"
	case OpListNew:
		return "LIST_NEW"
	case OpMapNew:
		return "MAP_NEW"
	case OpIndex:
		return "INDEX"
	case OpSetIndex:
		return "SET_INDEX"
	case OpLen:
		return "LEN"
	case OpJump:
		return "JUMP"
	case OpJumpIfFalse:
		return "JUMP_IF_FALSE"
	case OpJumpIfTrue:
		return "JUMP_IF_TRUE"
	case OpCall:
		return "CALL"
	case OpCallHost:
		return "CALL_HOST"
	case OpRet:
		return "RET"
	case OpThrow:
		return "THROW"
	default:
		return "UNKNOWN"
	}
}
