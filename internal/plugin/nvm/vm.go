package nvm

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"unicode/utf8"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

// VM executes a verified NVM module. A VM is immutable after New and safe for
// concurrent use: every Call creates its own operand stacks, locals, fuel,
// memory accounting and timeout context. HostCall implementations must be safe
// for the concurrency their caller allows.
type VM struct {
	mod    *Module
	limits Limits
	host   HostCall
}

// New validates mod, normalizes limits to the hard safety caps and returns a
// ready VM. host may be nil; CALL_HOST then fails with PLUGIN_HOST_DENIED.
func New(mod *Module, limits Limits, host HostCall) (*VM, error) {
	if err := Validate(mod); err != nil {
		return nil, err
	}
	return &VM{mod: mod, limits: limits.Normalize(), host: host}, nil
}

// Clone returns another VM handle sharing the immutable module, limits and host
// callback. Per-call state is always created inside Call, so Clone exists only
// for callers that want separate references with different host callbacks or
// limits. It copies nothing else.
func (vm *VM) Clone() *VM {
	if vm == nil {
		return nil
	}
	cp := *vm
	return &cp
}

// Module returns the module associated with the VM.
func (vm *VM) Module() *Module {
	if vm == nil {
		return nil
	}
	return vm.mod
}

// Limits returns the normalized limits in effect.
func (vm *VM) Limits() Limits {
	if vm == nil {
		return Limits{}
	}
	return vm.limits
}

// Call invokes a function by export name or, when no export has that name, by
// function name. Arguments are deep-copied into locals 0..len(args)-1 (a
// function with N declared args requires exactly N values). The return value
// is deep-copied out of the VM.
func (vm *VM) Call(ctx context.Context, fn string, args []Value) (Value, *errs.Error) {
	if vm == nil || vm.mod == nil {
		return Null(), errs.New(errs.PluginRuntimeError, "nil VM")
	}
	idx, ok := vm.mod.Exports[fn]
	if !ok {
		found := false
		for i := range vm.mod.Functions {
			if vm.mod.Functions[i].Name == fn {
				idx = uint16(i)
				found = true
				break
			}
		}
		if !found {
			return Null(), errs.New(errs.NotFound, fmt.Sprintf("function or export %q not found", fn))
		}
	}
	return vm.CallFunction(ctx, idx, args)
}

// CallFunction invokes a function by index. See Call for argument and return
// value copying rules.
func (vm *VM) CallFunction(ctx context.Context, index uint16, args []Value) (out Value, retErr *errs.Error) {
	if vm == nil || vm.mod == nil {
		return Null(), errs.New(errs.PluginRuntimeError, "nil VM")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if int(index) >= len(vm.mod.Functions) {
		return Null(), errs.New(errs.InvalidArgument, fmt.Sprintf("function index %d out of range", index))
	}
	fn := &vm.mod.Functions[index]
	if len(args) != int(fn.Args) {
		return Null(), errs.New(errs.InvalidArgument, fmt.Sprintf("function %q expects %d arguments, got %d", fn.Name, fn.Args, len(args)))
	}

	// Panic isolation: a panicking host callback or an impossible internal
	// invariant is converted into a stable VM error instead of crossing the
	// caller boundary.
	defer func() {
		if r := recover(); r != nil {
			out = Null()
			retErr = errs.New(errs.PluginRuntimeError, fmt.Sprintf("vm panic: %v", r))
		}
	}()

	// Deep-copy arguments before the invocation so the VM can never mutate or
	// retain caller-owned containers, and the caller can never mutate VM state.
	var initialMem int64
	if len(args) > 0 {
		total := int64(0)
		for i := range args {
			sz, ok := valueSize(args[i], 0)
			if !ok {
				return Null(), errs.New(errs.InvalidArgument, fmt.Sprintf("argument %d is an invalid, cyclic, or too deeply nested value", i))
			}
			if sz > vm.limits.MemoryBytes-total {
				return Null(), errs.New(errs.PluginMemoryLimit, fmt.Sprintf("memory limit exceeded: arguments exceed %d bytes", vm.limits.MemoryBytes))
			}
			total += sz
		}
		cloned := make([]Value, len(args))
		for i := range args {
			cv, ce := cloneValue(args[i], 0, true)
			if ce != nil {
				return Null(), errs.New(errs.InvalidArgument, fmt.Sprintf("argument %d: %s", i, ce.Message))
			}
			cloned[i] = cv
		}
		// Stash the clones in the normal arg slice used just below.
		args = cloned
		initialMem = total
	}

	runCtx, cancel := context.WithTimeout(ctx, vm.limits.Timeout)
	defer cancel()

	st := &execState{vm: vm, ctx: runCtx, fuel: vm.limits.Fuel, mem: initialMem}
	if e := st.checkContext(); e != nil {
		return Null(), e
	}
	locals := make([]Value, int(fn.Locals))
	for i := range args {
		locals[i] = args[i]
	}
	val, e := st.exec(index, locals, 1)
	if e != nil {
		return Null(), e
	}

	size, ok := valueSize(val, 0)
	if !ok {
		return Null(), errs.New(errs.PluginRuntimeError, "return value is cyclic, invalid, or nested too deeply")
	}
	if size > vm.limits.MaxOutput {
		return Null(), errs.New(errs.PluginMemoryLimit, fmt.Sprintf("output limit exceeded: %d bytes (max %d)", size, vm.limits.MaxOutput))
	}
	clonedResult, ce := cloneValue(val, 0, true)
	if ce != nil {
		return Null(), errs.New(errs.PluginRuntimeError, "return value: "+ce.Message)
	}
	return clonedResult, nil
}

// execState is the per-call mutable state shared by all frames of one call.
type execState struct {
	vm    *VM
	ctx   context.Context
	fuel  uint64
	mem   int64
	ticks uint64
}

const contextCheckInterval = 64

func (st *execState) checkContext() *errs.Error {
	if err := st.ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return errs.New(errs.PluginTimeout, "plugin execution timed out")
		}
		return errs.New(errs.TaskCancelled, "plugin execution cancelled")
	}
	return nil
}

func (st *execState) step() *errs.Error {
	if st.fuel == 0 {
		return errs.New(errs.PluginFuelExhausted, "plugin instruction fuel exhausted")
	}
	st.fuel--
	st.ticks++
	if st.ticks&(contextCheckInterval-1) == 0 {
		return st.checkContext()
	}
	return nil
}

func (st *execState) charge(n int64) *errs.Error {
	if n <= 0 {
		return nil
	}
	if n > st.vm.limits.MemoryBytes-st.mem {
		return errs.New(errs.PluginMemoryLimit, fmt.Sprintf("memory limit exceeded (max %d bytes)", st.vm.limits.MemoryBytes))
	}
	st.mem += n
	return nil
}

func vmRuntime(format string, args ...any) *errs.Error {
	return errs.New(errs.PluginRuntimeError, fmt.Sprintf(format, args...))
}

func (st *execState) push(stack []Value, v Value) ([]Value, *errs.Error) {
	if len(stack) >= st.vm.limits.StackDepth {
		return stack, errs.New(errs.PluginStackOverflow, fmt.Sprintf("operand stack depth exceeds %d", st.vm.limits.StackDepth))
	}
	return append(stack, v), nil
}

func stackPop(stack []Value) (Value, []Value, bool) {
	if len(stack) == 0 {
		return Null(), stack, false
	}
	i := len(stack) - 1
	v := stack[i]
	return v, stack[:i], true
}

// exec runs one function frame. depth is 1 for a top-level call and increases
// for each CALL instruction.
func (st *execState) exec(index uint16, locals []Value, depth int) (Value, *errs.Error) {
	mod := st.vm.mod
	if int(index) >= len(mod.Functions) {
		return Null(), vmRuntime("function index %d out of range", index)
	}
	fn := &mod.Functions[index]
	code := fn.Code
	n := len(code)
	stack := make([]Value, 0, 8)
	pc := 0

	for {
		if e := st.step(); e != nil {
			return Null(), e
		}
		if pc < 0 || pc >= n {
			return Null(), vmRuntime("function %q: pc %d out of range", fn.Name, pc)
		}
		op := code[pc]
		size := instructionLen(op)
		if size == 0 {
			return Null(), vmRuntime("function %q pc %d: unknown opcode 0x%02x", fn.Name, pc, op)
		}

		switch op {
		case OpNop:
			// no-op
		case OpConstNull:
			var e *errs.Error
			stack, e = st.push(stack, Null())
			if e != nil {
				return Null(), e
			}
		case OpConstBool:
			var e *errs.Error
			stack, e = st.push(stack, Bool(code[pc+1] != 0))
			if e != nil {
				return Null(), e
			}
		case OpConstI64:
			var e *errs.Error
			stack, e = st.push(stack, Int(int64(binary.BigEndian.Uint64(code[pc+1:]))))
			if e != nil {
				return Null(), e
			}
		case OpConstStr:
			idx := binary.BigEndian.Uint32(code[pc+1:])
			if int(idx) >= len(mod.Constants) || mod.Constants[idx].Kind != KindString {
				return Null(), vmRuntime("function %q pc %d: invalid string constant %d", fn.Name, pc, idx)
			}
			var e *errs.Error
			stack, e = st.push(stack, String(mod.Constants[idx].Str))
			if e != nil {
				return Null(), e
			}
		case OpConstBytes:
			idx := binary.BigEndian.Uint32(code[pc+1:])
			if int(idx) >= len(mod.Constants) || mod.Constants[idx].Kind != KindBytes {
				return Null(), vmRuntime("function %q pc %d: invalid bytes constant %d", fn.Name, pc, idx)
			}
			var e *errs.Error
			stack, e = st.push(stack, Bytes(mod.Constants[idx].Bytes))
			if e != nil {
				return Null(), e
			}
		case OpLoadLocal:
			slot := binary.BigEndian.Uint16(code[pc+1:])
			if int(slot) >= len(locals) {
				return Null(), vmRuntime("function %q pc %d: local slot %d out of range", fn.Name, pc, slot)
			}
			var e *errs.Error
			stack, e = st.push(stack, locals[slot])
			if e != nil {
				return Null(), e
			}
		case OpStoreLocal:
			slot := binary.BigEndian.Uint16(code[pc+1:])
			if int(slot) >= len(locals) {
				return Null(), vmRuntime("function %q pc %d: local slot %d out of range", fn.Name, pc, slot)
			}
			v, ns, ok := stackPop(stack)
			if !ok {
				return Null(), vmRuntime("function %q pc %d: operand stack underflow", fn.Name, pc)
			}
			stack = ns
			locals[slot] = v
		case OpPop:
			_, ns, ok := stackPop(stack)
			if !ok {
				return Null(), vmRuntime("function %q pc %d: operand stack underflow", fn.Name, pc)
			}
			stack = ns
		case OpDup:
			if len(stack) == 0 {
				return Null(), vmRuntime("function %q pc %d: operand stack underflow", fn.Name, pc)
			}
			var e *errs.Error
			stack, e = st.push(stack, stack[len(stack)-1])
			if e != nil {
				return Null(), e
			}
		case OpAdd, OpSub, OpMul, OpDiv, OpMod, OpConcat, OpEq, OpNe, OpLt, OpLe, OpGt, OpGe:
			right, ns, ok := stackPop(stack)
			if !ok {
				return Null(), vmRuntime("function %q pc %d: operand stack underflow", fn.Name, pc)
			}
			left, ns2, ok := stackPop(ns)
			if !ok {
				return Null(), vmRuntime("function %q pc %d: operand stack underflow", fn.Name, pc)
			}
			stack = ns2
			res, e := st.binary(op, left, right)
			if e != nil {
				return Null(), e
			}
			stack, e = st.push(stack, res)
			if e != nil {
				return Null(), e
			}
		case OpNeg:
			if len(stack) == 0 {
				return Null(), vmRuntime("function %q pc %d: operand stack underflow", fn.Name, pc)
			}
			v := stack[len(stack)-1]
			if v.Kind != KindInt {
				return Null(), vmRuntime("NEG requires int, got %s", kindName(v.Kind))
			}
			stack[len(stack)-1] = Int(-v.Int)
		case OpNot:
			if len(stack) == 0 {
				return Null(), vmRuntime("function %q pc %d: operand stack underflow", fn.Name, pc)
			}
			v := stack[len(stack)-1]
			stack[len(stack)-1] = Bool(!v.Truthy())
		case OpListNew:
			count := binary.BigEndian.Uint32(code[pc+1:])
			if uint64(count) > uint64(len(stack)) {
				return Null(), vmRuntime("function %q pc %d: LIST_NEW needs %d values, stack has %d", fn.Name, pc, count, len(stack))
			}
			if e := st.charge(16 + int64(count)*listElemBytes); e != nil {
				return Null(), e
			}
			nv := int(count)
			base := len(stack) - nv
			list := make([]Value, nv)
			copy(list, stack[base:])
			stack = stack[:base]
			var e *errs.Error
			stack, e = st.push(stack, List(list))
			if e != nil {
				return Null(), e
			}
		case OpMapNew:
			count := binary.BigEndian.Uint32(code[pc+1:])
			if uint64(count) > uint64(len(stack)/2) {
				return Null(), vmRuntime("function %q pc %d: MAP_NEW needs %d pairs, stack has %d values", fn.Name, pc, count, len(stack))
			}
			if e := st.charge(16 + int64(count)*mapEntryBytes); e != nil {
				return Null(), e
			}
			nv := int(count)
			base := len(stack) - 2*nv
			mp := make(map[string]Value, nv)
			for i := 0; i < nv; i++ {
				k := stack[base+2*i]
				v := stack[base+2*i+1]
				if k.Kind != KindString {
					return Null(), vmRuntime("MAP_NEW key %d must be string, got %s", i, kindName(k.Kind))
				}
				mp[k.Str] = v
			}
			stack = stack[:base]
			var e *errs.Error
			stack, e = st.push(stack, Map(mp))
			if e != nil {
				return Null(), e
			}
		case OpIndex:
			key, ns, ok := stackPop(stack)
			if !ok {
				return Null(), vmRuntime("function %q pc %d: operand stack underflow", fn.Name, pc)
			}
			obj, ns2, ok := stackPop(ns)
			if !ok {
				return Null(), vmRuntime("function %q pc %d: operand stack underflow", fn.Name, pc)
			}
			stack = ns2
			res, e := st.index(obj, key)
			if e != nil {
				return Null(), e
			}
			stack, e = st.push(stack, res)
			if e != nil {
				return Null(), e
			}
		case OpSetIndex:
			val, ns, ok := stackPop(stack)
			if !ok {
				return Null(), vmRuntime("function %q pc %d: operand stack underflow", fn.Name, pc)
			}
			key, ns2, ok := stackPop(ns)
			if !ok {
				return Null(), vmRuntime("function %q pc %d: operand stack underflow", fn.Name, pc)
			}
			obj, ns3, ok := stackPop(ns2)
			if !ok {
				return Null(), vmRuntime("function %q pc %d: operand stack underflow", fn.Name, pc)
			}
			stack = ns3
			res, e := st.setIndex(obj, key, val)
			if e != nil {
				return Null(), e
			}
			stack, e = st.push(stack, res)
			if e != nil {
				return Null(), e
			}
		case OpLen:
			v, ns, ok := stackPop(stack)
			if !ok {
				return Null(), vmRuntime("function %q pc %d: operand stack underflow", fn.Name, pc)
			}
			stack = ns
			var n int
			switch v.Kind {
			case KindString:
				n = utf8.RuneCountInString(v.Str)
			case KindBytes:
				n = len(v.Bytes)
			case KindList:
				n = len(v.List)
			case KindMap:
				n = len(v.Map)
			default:
				return Null(), vmRuntime("LEN requires string, bytes, list or map, got %s", kindName(v.Kind))
			}
			stack = append(stack, Int(int64(n)))
		case OpJump:
			target := int(binary.BigEndian.Uint32(code[pc+1:]))
			if target < 0 || target >= n {
				return Null(), vmRuntime("function %q pc %d: jump target %d out of range", fn.Name, pc, target)
			}
			pc = target
			continue
		case OpJumpIfFalse, OpJumpIfTrue:
			v, ns, ok := stackPop(stack)
			if !ok {
				return Null(), vmRuntime("function %q pc %d: operand stack underflow", fn.Name, pc)
			}
			stack = ns
			take := v.Truthy()
			if op == OpJumpIfFalse {
				take = !take
			}
			if take {
				target := int(binary.BigEndian.Uint32(code[pc+1:]))
				if target < 0 || target >= n {
					return Null(), vmRuntime("function %q pc %d: jump target %d out of range", fn.Name, pc, target)
				}
				pc = target
				continue
			}
		case OpCall:
			fnIdx := binary.BigEndian.Uint16(code[pc+1:])
			if int(fnIdx) >= len(mod.Functions) {
				return Null(), vmRuntime("function %q pc %d: function index %d out of range", fn.Name, pc, fnIdx)
			}
			callee := &mod.Functions[fnIdx]
			argc := int(callee.Args)
			if len(stack) < argc {
				return Null(), vmRuntime("function %q pc %d: CALL needs %d arguments, stack has %d", fn.Name, pc, argc, len(stack))
			}
			if depth >= MaxFuncDepth {
				return Null(), errs.New(errs.PluginStackOverflow, fmt.Sprintf("call depth exceeds %d", MaxFuncDepth))
			}
			base := len(stack) - argc
			locals := make([]Value, int(callee.Locals))
			copy(locals, stack[base:])
			stack = stack[:base]
			res, e := st.exec(fnIdx, locals, depth+1)
			if e != nil {
				return Null(), e
			}
			stack, e = st.push(stack, res)
			if e != nil {
				return Null(), e
			}
		case OpCallHost:
			nameIdx := binary.BigEndian.Uint16(code[pc+1:])
			argc := int(binary.BigEndian.Uint16(code[pc+3:]))
			if len(stack) < argc {
				return Null(), vmRuntime("function %q pc %d: CALL_HOST needs %d arguments, stack has %d", fn.Name, pc, argc, len(stack))
			}
			if int(nameIdx) >= len(mod.Constants) || mod.Constants[nameIdx].Kind != KindString {
				return Null(), vmRuntime("function %q pc %d: invalid host name constant %d", fn.Name, pc, nameIdx)
			}
			if st.vm.host == nil {
				return Null(), errs.New(errs.PluginHostDenied, "host calls are not available")
			}
			if e := st.checkContext(); e != nil {
				return Null(), e
			}
			base := len(stack) - argc
			hostArgs := make([]Value, argc)
			total := int64(0)
			for i := 0; i < argc; i++ {
				sz, ok := valueSize(stack[base+i], 0)
				if !ok {
					return Null(), vmRuntime("CALL_HOST argument %d is invalid or too complex", i)
				}
				if sz > st.vm.limits.MemoryBytes-total {
					return Null(), errs.New(errs.PluginMemoryLimit, fmt.Sprintf("memory limit exceeded: host arguments exceed %d bytes", st.vm.limits.MemoryBytes))
				}
				total += sz
			}
			if e := st.charge(total); e != nil {
				return Null(), e
			}
			for i := 0; i < argc; i++ {
				cv, ce := cloneValue(stack[base+i], 0, true)
				if ce != nil {
					return Null(), ce
				}
				hostArgs[i] = cv
			}
			stack = stack[:base]
			result, herr := st.vm.host(st.ctx, mod.Constants[nameIdx].Str, hostArgs)
			if herr != nil {
				e := *herr
				if e.Code == "" {
					e.Code = errs.PluginHostDenied
				}
				if e.Message == "" {
					e.Message = fmt.Sprintf("host call %q failed", mod.Constants[nameIdx].Str)
				}
				return Null(), &e
			}
			if e := st.checkContext(); e != nil {
				return Null(), e
			}
			rsz, ok := valueSize(result, 0)
			if !ok {
				return Null(), vmRuntime("CALL_HOST %q returned an invalid, cyclic, or too deeply nested value", mod.Constants[nameIdx].Str)
			}
			if rsz > st.vm.limits.MaxOutput {
				return Null(), errs.New(errs.PluginMemoryLimit, fmt.Sprintf("host result exceeds output limit: %d bytes (max %d)", rsz, st.vm.limits.MaxOutput))
			}
			if e := st.charge(rsz); e != nil {
				return Null(), e
			}
			res, ce := cloneValue(result, 0, true)
			if ce != nil {
				return Null(), ce
			}
			var e *errs.Error
			stack, e = st.push(stack, res)
			if e != nil {
				return Null(), e
			}
		case OpRet:
			v, _, ok := stackPop(stack)
			if !ok {
				return Null(), vmRuntime("function %q pc %d: operand stack underflow on RET", fn.Name, pc)
			}
			return v, nil
		case OpThrow:
			v, _, ok := stackPop(stack)
			if !ok {
				return Null(), vmRuntime("function %q pc %d: operand stack underflow on THROW", fn.Name, pc)
			}
			if v.Kind != KindString {
				return Null(), vmRuntime("THROW requires string message, got %s", kindName(v.Kind))
			}
			msg := v.Str
			if msg == "" {
				msg = "plugin threw an error"
			}
			return Null(), errs.New(errs.PluginRuntimeError, msg)
		default:
			return Null(), vmRuntime("function %q pc %d: unknown opcode 0x%02x", fn.Name, pc, op)
		}
		pc += size
	}
}

// binary evaluates a binary arithmetic/comparison opcode. left is the older
// operand, right is the top of the stack.
func (st *execState) binary(op byte, left, right Value) (Value, *errs.Error) {
	switch op {
	case OpAdd:
		if left.Kind == KindInt && right.Kind == KindInt {
			return Int(left.Int + right.Int), nil
		}
		if left.Kind == KindString && right.Kind == KindString {
			if e := st.charge(int64(len(left.Str)) + int64(len(right.Str)) + 16); e != nil {
				return Null(), e
			}
			return String(left.Str + right.Str), nil
		}
		return Null(), vmRuntime("ADD requires int+int or string+string, got %s and %s", kindName(left.Kind), kindName(right.Kind))
	case OpSub, OpMul, OpDiv, OpMod:
		if left.Kind != KindInt || right.Kind != KindInt {
			return Null(), vmRuntime("arithmetic requires int operands, got %s and %s", kindName(left.Kind), kindName(right.Kind))
		}
		switch op {
		case OpSub:
			return Int(left.Int - right.Int), nil
		case OpMul:
			return Int(left.Int * right.Int), nil
		case OpDiv:
			if right.Int == 0 {
				return Null(), vmRuntime("division by zero")
			}
			if left.Int == math.MinInt64 && right.Int == -1 {
				return Int(math.MinInt64), nil
			}
			return Int(left.Int / right.Int), nil
		case OpMod:
			if right.Int == 0 {
				return Null(), vmRuntime("modulo by zero")
			}
			if left.Int == math.MinInt64 && right.Int == -1 {
				return Int(0), nil
			}
			return Int(left.Int % right.Int), nil
		}
	case OpConcat:
		if left.Kind == KindString && right.Kind == KindString {
			if e := st.charge(int64(len(left.Str)) + int64(len(right.Str)) + 16); e != nil {
				return Null(), e
			}
			return String(left.Str + right.Str), nil
		}
		if left.Kind == KindBytes && right.Kind == KindBytes {
			if e := st.charge(int64(len(left.Bytes)) + int64(len(right.Bytes)) + 16); e != nil {
				return Null(), e
			}
			out := make([]byte, 0, len(left.Bytes)+len(right.Bytes))
			out = append(out, left.Bytes...)
			out = append(out, right.Bytes...)
			return Bytes(out), nil
		}
		return Null(), vmRuntime("CONCAT requires string+string or bytes+bytes, got %s and %s", kindName(left.Kind), kindName(right.Kind))
	case OpEq, OpNe:
		budget := maxValueNodes
		eq, e := valueEqual(left, right, 0, &budget)
		if e != nil {
			return Null(), e
		}
		if op == OpNe {
			return Bool(!eq), nil
		}
		return Bool(eq), nil
	case OpLt, OpLe, OpGt, OpGe:
		if left.Kind == KindInt && right.Kind == KindInt {
			switch op {
			case OpLt:
				return Bool(left.Int < right.Int), nil
			case OpLe:
				return Bool(left.Int <= right.Int), nil
			case OpGt:
				return Bool(left.Int > right.Int), nil
			case OpGe:
				return Bool(left.Int >= right.Int), nil
			}
		}
		if left.Kind == KindString && right.Kind == KindString {
			switch op {
			case OpLt:
				return Bool(left.Str < right.Str), nil
			case OpLe:
				return Bool(left.Str <= right.Str), nil
			case OpGt:
				return Bool(left.Str > right.Str), nil
			case OpGe:
				return Bool(left.Str >= right.Str), nil
			}
		}
		return Null(), vmRuntime("comparison requires int+int or string+string, got %s and %s", kindName(left.Kind), kindName(right.Kind))
	}
	return Null(), vmRuntime("unsupported binary opcode 0x%02x", op)
}

// index implements INDEX for map[string], list[int], string[int] (rune index,
// returns the one-rune substring) and bytes[int] (returns the byte as int).
func (st *execState) index(obj, key Value) (Value, *errs.Error) {
	switch obj.Kind {
	case KindMap:
		if key.Kind != KindString {
			return Null(), vmRuntime("INDEX on map requires string key, got %s", kindName(key.Kind))
		}
		if v, ok := obj.Map[key.Str]; ok {
			return v, nil
		}
		return Null(), nil
	case KindList:
		if key.Kind != KindInt {
			return Null(), vmRuntime("INDEX on list requires int key, got %s", kindName(key.Kind))
		}
		idx := key.Int
		if idx < 0 || idx >= int64(len(obj.List)) {
			return Null(), vmRuntime("list index %d out of range (len %d)", idx, len(obj.List))
		}
		return obj.List[idx], nil
	case KindString:
		if key.Kind != KindInt {
			return Null(), vmRuntime("INDEX on string requires int key, got %s", kindName(key.Kind))
		}
		idx := key.Int
		if idx < 0 {
			return Null(), vmRuntime("string index %d out of range", idx)
		}
		var count int64
		for i := 0; i < len(obj.Str); {
			_, w := utf8.DecodeRuneInString(obj.Str[i:])
			if count == idx {
				return String(obj.Str[i : i+w]), nil
			}
			i += w
			count++
		}
		return Null(), vmRuntime("string index %d out of range (len %d runes)", idx, count)
	case KindBytes:
		if key.Kind != KindInt {
			return Null(), vmRuntime("INDEX on bytes requires int key, got %s", kindName(key.Kind))
		}
		idx := key.Int
		if idx < 0 || idx >= int64(len(obj.Bytes)) {
			return Null(), vmRuntime("bytes index %d out of range (len %d)", idx, len(obj.Bytes))
		}
		return Int(int64(obj.Bytes[idx])), nil
	default:
		return Null(), vmRuntime("INDEX requires map, list, string or bytes, got %s", kindName(obj.Kind))
	}
}

// setIndex implements SET_INDEX. The target container is mutated in place and
// returned; containers use reference semantics (aliases observe the mutation).
// A program can therefore build cyclic values. Cyclic values are safe inside
// the VM (LEN/INDEX/SET_INDEX and arithmetic do not traverse containers), but
// any operation that traverses the graph (EQ/NE, crossing the host/return
// boundary) is depth-limited and reports PLUGIN_RUNTIME_ERROR.
func (st *execState) setIndex(obj, key, val Value) (Value, *errs.Error) {
	switch obj.Kind {
	case KindList:
		if key.Kind != KindInt {
			return Null(), vmRuntime("SET_INDEX on list requires int key, got %s", kindName(key.Kind))
		}
		idx := key.Int
		if idx < 0 || idx >= int64(len(obj.List)) {
			return Null(), vmRuntime("list index %d out of range (len %d)", idx, len(obj.List))
		}
		obj.List[idx] = val
		return obj, nil
	case KindMap:
		if key.Kind != KindString {
			return Null(), vmRuntime("SET_INDEX on map requires string key, got %s", kindName(key.Kind))
		}
		if obj.Map == nil {
			if e := st.charge(16); e != nil {
				return Null(), e
			}
			obj.Map = make(map[string]Value)
		}
		if _, exists := obj.Map[key.Str]; !exists {
			if e := st.charge(int64(len(key.Str)) + 16); e != nil {
				return Null(), e
			}
		}
		obj.Map[key.Str] = val
		return obj, nil
	default:
		return Null(), vmRuntime("SET_INDEX requires list or map, got %s", kindName(obj.Kind))
	}
}

// valueSize approximates the JSON/output size and the heap size of a value
// while bounding traversal. It is a safe replacement for Value.Size inside the
// VM: DAGs and malformed values are rejected instead of recursing forever.
func valueSize(v Value, depth int) (int64, bool) {
	budget := maxValueNodes
	return valueSizeBudget(v, depth, &budget)
}

func valueSizeBudget(v Value, depth int, budget *int) (int64, bool) {
	if depth > maxCloneDepth {
		return 0, false
	}
	if *budget <= 0 {
		return 0, false
	}
	(*budget)--
	switch v.Kind {
	case KindNull, KindBool, KindInt:
		return 16, true
	case KindString:
		return int64(len(v.Str)) + 16, true
	case KindBytes:
		return int64(len(v.Bytes)) + 16, true
	case KindList:
		n := int64(16)
		for i := range v.List {
			sz, ok := valueSizeBudget(v.List[i], depth+1, budget)
			if !ok {
				return 0, false
			}
			n += sz
			if n > math.MaxInt64/2 {
				return math.MaxInt64 / 2, true
			}
		}
		return n, true
	case KindMap:
		n := int64(16)
		for k, vv := range v.Map {
			sz, ok := valueSizeBudget(vv, depth+1, budget)
			if !ok {
				return 0, false
			}
			n += int64(len(k)) + 16 + sz
			if n > math.MaxInt64/2 {
				return math.MaxInt64 / 2, true
			}
		}
		return n, true
	default:
		return 0, false
	}
}

// cloneValue deep-copies a value graph for a VM boundary. When copyBytes is
// false, immutable/fixed kinds (including bytes) are shared; containers are
// always copied. depth and maxCloneDepth reject cyclic graphs and excessive
// nesting.
func cloneValue(v Value, depth int, copyBytes bool) (Value, *errs.Error) {
	if depth > maxCloneDepth {
		return Null(), vmRuntime("value nesting exceeds %d", maxCloneDepth)
	}
	switch v.Kind {
	case KindNull, KindBool, KindInt, KindString:
		return v, nil
	case KindBytes:
		if !copyBytes {
			return v, nil
		}
		if v.Bytes == nil {
			return Bytes(nil), nil
		}
		out := make([]byte, len(v.Bytes))
		copy(out, v.Bytes)
		return Bytes(out), nil
	case KindList:
		out := make([]Value, len(v.List))
		for i := range v.List {
			cv, e := cloneValue(v.List[i], depth+1, copyBytes)
			if e != nil {
				return Null(), e
			}
			out[i] = cv
		}
		return List(out), nil
	case KindMap:
		out := make(map[string]Value, len(v.Map))
		for k, vv := range v.Map {
			cv, e := cloneValue(vv, depth+1, copyBytes)
			if e != nil {
				return Null(), e
			}
			out[k] = cv
		}
		return Map(out), nil
	default:
		return Null(), vmRuntime("invalid value kind %d", v.Kind)
	}
}

// valueEqual performs deep equality. EQ/NE use it. The depth and node budgets
// stop cyclic values and shared-reference DAGs from causing unbounded or
// exponential comparison work.
func valueEqual(a, b Value, depth int, budget *int) (bool, *errs.Error) {
	if depth > maxCloneDepth {
		return false, vmRuntime("value comparison exceeds nesting limit %d", maxCloneDepth)
	}
	if *budget <= 0 {
		return false, vmRuntime("value comparison exceeds complexity limit")
	}
	(*budget)--
	if a.Kind != b.Kind {
		return false, nil
	}
	switch a.Kind {
	case KindNull:
		return true, nil
	case KindBool:
		return a.Bool == b.Bool, nil
	case KindInt:
		return a.Int == b.Int, nil
	case KindString:
		return a.Str == b.Str, nil
	case KindBytes:
		return bytes.Equal(a.Bytes, b.Bytes), nil
	case KindList:
		if len(a.List) != len(b.List) {
			return false, nil
		}
		for i := range a.List {
			eq, e := valueEqual(a.List[i], b.List[i], depth+1, budget)
			if e != nil || !eq {
				return false, e
			}
		}
		return true, nil
	case KindMap:
		if len(a.Map) != len(b.Map) {
			return false, nil
		}
		for k, av := range a.Map {
			bv, ok := b.Map[k]
			if !ok {
				return false, nil
			}
			eq, e := valueEqual(av, bv, depth+1, budget)
			if e != nil || !eq {
				return false, e
			}
		}
		return true, nil
	default:
		return false, nil
	}
}
