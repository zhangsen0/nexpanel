package nvm

import (
	"encoding/binary"
	"fmt"
)

// Assembler builds one function's bytecode with symbolic jump labels. It is a
// small development/compiler helper, not part of the runtime.
//
// Usage:
//
//	a := nvm.NewAssembler()
//	a.ConstI64(1).StoreLocal(0)
//	a.Label("loop").LoadLocal(0).Op(nvm.OpNot).JumpIfFalse("done")
//	a.ConstStr(0).CallHost(0, 1).Op(nvm.OpPop).Jump("loop")
//	a.Label("done").LoadLocal(0).Op(nvm.OpRet)
//	code, err := a.Resolve()
//
// Zero-operand instructions are emitted with Op (for example Op(OpAdd) or
// Op(OpRet)). Instructions with operands have typed helpers. Jump helpers emit
// a placeholder that Resolve patches with the absolute instruction offset of
// the label. Labels mark the offset of the next emitted byte and must name an
// instruction boundary; Validate enforces that when the function is used.
type Assembler struct {
	code   []byte
	labels map[string]int
	fixups []jumpFixup
	err    error
}

type jumpFixup struct {
	pos   int
	label string
	pc    int // offset of the jump instruction, for error messages
}

// NewAssembler returns an empty assembler.
func NewAssembler() *Assembler {
	return &Assembler{labels: make(map[string]int)}
}

// Len returns the number of bytes emitted so far.
func (a *Assembler) Len() int { return len(a.code) }

// Label defines name at the current code offset.
func (a *Assembler) Label(name string) *Assembler {
	if a.err != nil {
		return a
	}
	if name == "" {
		a.err = fmt.Errorf("nvm assembler: empty label")
		return a
	}
	if _, ok := a.labels[name]; ok {
		a.err = fmt.Errorf("nvm assembler: duplicate label %q", name)
		return a
	}
	a.labels[name] = len(a.code)
	return a
}

// Op emits a zero-operand instruction. Passing an instruction that needs
// operands is an error reported by Resolve.
func (a *Assembler) Op(op byte) *Assembler {
	if a.err != nil {
		return a
	}
	if !isNoOperandOp(op) {
		a.err = fmt.Errorf("nvm assembler: opcode 0x%02x needs operands; use a typed helper", op)
		return a
	}
	a.code = append(a.code, op)
	return a
}

// ConstNull emits NULL.
func (a *Assembler) ConstNull() *Assembler { return a.Op(OpConstNull) }

// ConstBool emits BOOL.
func (a *Assembler) ConstBool(v bool) *Assembler {
	if a.err != nil {
		return a
	}
	a.code = append(a.code, OpConstBool)
	if v {
		a.code = append(a.code, 1)
	} else {
		a.code = append(a.code, 0)
	}
	return a
}

// ConstI64 emits I64.
func (a *Assembler) ConstI64(v int64) *Assembler {
	if a.err != nil {
		return a
	}
	a.code = append(a.code, OpConstI64)
	a.code = binary.BigEndian.AppendUint64(a.code, uint64(v))
	return a
}

// ConstStr emits STR with a constant index.
func (a *Assembler) ConstStr(constIndex uint32) *Assembler {
	if a.err != nil {
		return a
	}
	a.code = append(a.code, OpConstStr)
	a.code = binary.BigEndian.AppendUint32(a.code, constIndex)
	return a
}

// ConstBytes emits BYTES with a constant index.
func (a *Assembler) ConstBytes(constIndex uint32) *Assembler {
	if a.err != nil {
		return a
	}
	a.code = append(a.code, OpConstBytes)
	a.code = binary.BigEndian.AppendUint32(a.code, constIndex)
	return a
}

// LoadLocal emits LOAD_LOCAL.
func (a *Assembler) LoadLocal(slot uint16) *Assembler {
	if a.err != nil {
		return a
	}
	a.code = append(a.code, OpLoadLocal)
	a.code = binary.BigEndian.AppendUint16(a.code, slot)
	return a
}

// StoreLocal emits STORE_LOCAL.
func (a *Assembler) StoreLocal(slot uint16) *Assembler {
	if a.err != nil {
		return a
	}
	a.code = append(a.code, OpStoreLocal)
	a.code = binary.BigEndian.AppendUint16(a.code, slot)
	return a
}

// ListNew emits LIST_NEW.
func (a *Assembler) ListNew(n uint32) *Assembler {
	if a.err != nil {
		return a
	}
	a.code = append(a.code, OpListNew)
	a.code = binary.BigEndian.AppendUint32(a.code, n)
	return a
}

// MapNew emits MAP_NEW (n key/value pairs).
func (a *Assembler) MapNew(n uint32) *Assembler {
	if a.err != nil {
		return a
	}
	a.code = append(a.code, OpMapNew)
	a.code = binary.BigEndian.AppendUint32(a.code, n)
	return a
}

// Call emits CALL.
func (a *Assembler) Call(funcIndex uint16) *Assembler {
	if a.err != nil {
		return a
	}
	a.code = append(a.code, OpCall)
	a.code = binary.BigEndian.AppendUint16(a.code, funcIndex)
	return a
}

// CallHost emits CALL_HOST for the string constant nameConst and argc args.
func (a *Assembler) CallHost(nameConst, argc uint16) *Assembler {
	if a.err != nil {
		return a
	}
	a.code = append(a.code, OpCallHost)
	a.code = binary.BigEndian.AppendUint16(a.code, nameConst)
	a.code = binary.BigEndian.AppendUint16(a.code, argc)
	return a
}

// Jump emits JUMP to label.
func (a *Assembler) Jump(label string) *Assembler {
	return a.jumpTo(OpJump, label)
}

// JumpIfFalse emits JUMP_IF_FALSE to label.
func (a *Assembler) JumpIfFalse(label string) *Assembler {
	return a.jumpTo(OpJumpIfFalse, label)
}

// JumpIfTrue emits JUMP_IF_TRUE to label.
func (a *Assembler) JumpIfTrue(label string) *Assembler {
	return a.jumpTo(OpJumpIfTrue, label)
}

func (a *Assembler) jumpTo(op byte, label string) *Assembler {
	if a.err != nil {
		return a
	}
	a.code = append(a.code, op)
	a.fixups = append(a.fixups, jumpFixup{pos: len(a.code), label: label, pc: len(a.code) - 1})
	a.code = append(a.code, 0, 0, 0, 0)
	return a
}

// Resolve returns a copy of the code with every jump target patched to an
// absolute code offset. Unknown labels and earlier builder errors are reported.
// Resolve does not require the function to end in RET; call Validate on the
// assembled module to run the full verifier.
func (a *Assembler) Resolve() ([]byte, error) {
	if a.err != nil {
		return nil, a.err
	}
	for _, fx := range a.fixups {
		offset, ok := a.labels[fx.label]
		if !ok {
			return nil, fmt.Errorf("nvm assembler: jump at pc %d references unknown label %q", fx.pc, fx.label)
		}
		if uint64(offset) > uint64(^uint32(0)) {
			return nil, fmt.Errorf("nvm assembler: label %q offset %d is too large", fx.label, offset)
		}
		binary.BigEndian.PutUint32(a.code[fx.pos:fx.pos+4], uint32(offset))
	}
	out := make([]byte, len(a.code))
	copy(out, a.code)
	return out, nil
}

func isNoOperandOp(op byte) bool {
	switch op {
	case OpNop, OpConstNull, OpPop, OpDup, OpAdd, OpSub, OpMul, OpDiv, OpMod,
		OpConcat, OpNeg, OpEq, OpNe, OpLt, OpLe, OpGt, OpGe, OpNot, OpIndex,
		OpSetIndex, OpLen, OpRet, OpThrow:
		return true
	}
	return false
}
