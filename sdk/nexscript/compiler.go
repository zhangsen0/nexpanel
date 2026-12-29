package nexscript

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/plugin/nvm"
)

// Source is one NexScript compilation unit. A plugin project may have several
// .nxs files; functions declared in any of them are visible to all others.
type Source struct {
	Name    string
	Content []byte
}

// HostCall describes one statically visible panel.* host call. Capability and
// Operation are filled when the call is panel.core.invoke with string literal
// arguments, which is what the SDK uses for static permission checking.
type HostCall struct {
	Name       string
	Capability string
	Operation  string
	File       string
	Line       int
	Col        int
}

// Result is the full output of a compilation: the module plus metadata used by
// the developer CLI for permission and API checks.
type Result struct {
	Module       *nvm.Module
	HostCalls    []HostCall
	Capabilities []string
	Functions    []string
}

// Compile compiles one NexScript source file into an NVM module.
func Compile(src []byte, filename string) (*nvm.Module, error) {
	res, err := CompileSources([]Source{{Name: filename, Content: src}})
	if err != nil {
		return nil, err
	}
	return res.Module, nil
}

// CompileFile reads and compiles a NexScript file.
func CompileFile(path string) (*nvm.Module, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Compile(src, path)
}

// CompileSources compiles one or more source files as a single module.
func CompileSources(sources []Source) (*Result, error) {
	if len(sources) == 0 {
		return nil, errors.New("nexscript: no source files")
	}
	progs := make([]*program, len(sources))
	for i, s := range sources {
		if s.Name == "" {
			s.Name = "<input>"
			sources[i].Name = s.Name
		}
		p, err := parseProgram(s.Name, s.Content)
		if err != nil {
			return nil, err
		}
		progs[i] = p
	}

	c := &compiler{
		fnByName:  map[string]int{},
		constIdx:  map[string]uint32{},
		capSeen:   map[string]bool{},
		sourceMap: nil,
	}
	for _, p := range progs {
		for _, fn := range p.funcs {
			if prev, ok := c.fnByName[fn.name]; ok {
				return nil, errAt(fn.pos, "duplicate function %q (first declared at %s)", fn.name, c.fnDecls[prev].pos)
			}
			c.fnByName[fn.name] = len(c.fnDecls)
			c.fnDecls = append(c.fnDecls, fn)
		}
	}
	if len(c.fnDecls) == 0 {
		pos := Pos{File: sources[0].Name, Line: 1, Col: 1}
		return nil, errAt(pos, "source contains no function declarations")
	}
	if len(c.fnDecls) > nvm.MaxFuncs {
		return nil, errAt(c.fnDecls[nvm.MaxFuncs].pos, "too many functions (limit %d)", nvm.MaxFuncs)
	}

	funcs := make([]nvm.Function, 0, len(c.fnDecls))
	exports := map[string]uint16{}
	result := &Result{}
	for i, fn := range c.fnDecls {
		cf, err := c.compileFunction(i, fn)
		if err != nil {
			return nil, err
		}
		funcs = append(funcs, *cf)
		if fn.exported {
			exports[fn.name] = uint16(i)
		}
		result.Functions = append(result.Functions, fn.name)
	}

	name := moduleName(sources[0].Name)
	m := &nvm.Module{
		Name:      name,
		Version:   nvm.FormatVersion,
		Constants: c.consts,
		Functions: funcs,
		Exports:   exports,
		SourceMap: c.sourceMap,
	}
	result.Module = m
	result.HostCalls = c.hostCalls
	result.Capabilities = c.caps
	return result, nil
}

func moduleName(filename string) string {
	base := filepath.Base(filename)
	base = strings.TrimSuffix(base, filepath.Ext(base))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return "module"
	}
	return base
}

type compiler struct {
	fnDecls   []*funcDecl
	fnByName  map[string]int
	consts    []nvm.Value
	constIdx  map[string]uint32
	sourceMap []nvm.SourceEntry
	hostCalls []HostCall
	caps      []string
	capSeen   map[string]bool
}

func (c *compiler) addString(s string) (uint32, error) {
	if idx, ok := c.constIdx[s]; ok {
		return idx, nil
	}
	if len(c.consts) >= nvm.MaxConsts {
		return 0, fmt.Errorf("nexscript: too many constants (limit %d)", nvm.MaxConsts)
	}
	idx := uint32(len(c.consts))
	c.consts = append(c.consts, nvm.String(s))
	c.constIdx[s] = idx
	return idx, nil
}

func (c *compiler) recordHostCall(h HostCall) {
	c.hostCalls = append(c.hostCalls, h)
	if h.Capability != "" && !c.capSeen[h.Capability] {
		c.capSeen[h.Capability] = true
		c.caps = append(c.caps, h.Capability)
	}
}

type varInfo struct {
	slot uint16
	typ  string
}

type loopCtx struct {
	continueTarget uint32
	breaks         []int
}

type fnCompiler struct {
	c            *compiler
	fn           *funcDecl
	idx          uint16
	code         []byte
	scopes       []map[string]varInfo
	nextSlot     uint16
	loops        []*loopCtx
	pendingError error
}

func normType(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "int", "i64", "integer", "number":
		return "int"
	case "string", "str":
		return "string"
	case "bool", "boolean":
		return "bool"
	case "list", "array":
		return "list"
	case "map", "object":
		return "map"
	}
	return "any"
}

func (c *compiler) compileFunction(idx int, fn *funcDecl) (*nvm.Function, error) {
	f := &fnCompiler{c: c, fn: fn, idx: uint16(idx)}
	if len(fn.params) > nvm.MaxLocals {
		return nil, errAt(fn.pos, "function %q has too many parameters (limit %d)", fn.name, nvm.MaxLocals)
	}
	f.pushScope()
	for _, p := range fn.params {
		if _, exists := f.scopes[len(f.scopes)-1][p.name]; exists {
			return nil, errAt(p.pos, "duplicate parameter %q in function %q", p.name, fn.name)
		}
		if f.nextSlot >= nvm.MaxLocals {
			return nil, errAt(p.pos, "function %q has too many locals (limit %d)", fn.name, nvm.MaxLocals)
		}
		f.scopes[len(f.scopes)-1][p.name] = varInfo{slot: f.nextSlot, typ: normType(p.typ)}
		f.nextSlot++
	}
	if err := f.compileBlock(fn.body); err != nil {
		return nil, err
	}
	// Every function must end in RET; falling off the end returns null.
	f.emit0(nvm.OpConstNull, fn.pos)
	f.emit0(nvm.OpRet, fn.pos)
	code := f.code
	if len(code) > nvm.MaxModuleBytes {
		return nil, errAt(fn.pos, "function %q is too large", fn.name)
	}
	return &nvm.Function{
		Name:   fn.name,
		Args:   uint16(len(fn.params)),
		Locals: f.nextSlot,
		Code:   code,
	}, nil
}

func (f *fnCompiler) pushScope() {
	f.scopes = append(f.scopes, map[string]varInfo{})
}

func (f *fnCompiler) popScope() {
	f.scopes = f.scopes[:len(f.scopes)-1]
}

func (f *fnCompiler) currentScope() map[string]varInfo {
	return f.scopes[len(f.scopes)-1]
}

func (f *fnCompiler) lookup(name string) (varInfo, bool) {
	for i := len(f.scopes) - 1; i >= 0; i-- {
		if v, ok := f.scopes[i][name]; ok {
			return v, true
		}
	}
	return varInfo{}, false
}

func (f *fnCompiler) allocSlot(pos Pos) (uint16, error) {
	if f.nextSlot >= nvm.MaxLocals {
		return 0, errAt(pos, "function %q has too many locals (limit %d)", f.fn.name, nvm.MaxLocals)
	}
	s := f.nextSlot
	f.nextSlot++
	return s, nil
}

// --- instruction emission -------------------------------------------------

func (f *fnCompiler) record(pos Pos) int {
	if pos.File == "" {
		pos.File = f.fn.pos.File
	}
	if pos.Line <= 0 {
		pos.Line = f.fn.pos.Line
	}
	if pos.Line <= 0 {
		pos.Line = 1
	}
	pc := len(f.code)
	f.c.sourceMap = append(f.c.sourceMap, nvm.SourceEntry{
		Func: f.idx,
		PC:   uint32(pc),
		File: pos.File,
		Line: uint32(pos.Line),
	})
	return pc
}

func (f *fnCompiler) emit0(op byte, pos Pos) int {
	pc := f.record(pos)
	f.code = append(f.code, op)
	return pc
}

func (f *fnCompiler) emitU8(op byte, v byte, pos Pos) int {
	pc := f.record(pos)
	f.code = append(f.code, op, v)
	return pc
}

func (f *fnCompiler) emitU16(op byte, v uint16, pos Pos) int {
	pc := f.record(pos)
	f.code = append(f.code, op)
	f.code = appendU16(f.code, v)
	return pc
}

func (f *fnCompiler) emitU32(op byte, v uint32, pos Pos) int {
	pc := f.record(pos)
	f.code = append(f.code, op)
	f.code = appendU32(f.code, v)
	return pc
}

func (f *fnCompiler) emitI64(op byte, v int64, pos Pos) int {
	pc := f.record(pos)
	f.code = append(f.code, op)
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(v))
	f.code = append(f.code, b[:]...)
	return pc
}

func (f *fnCompiler) emitCallHost(name string, argc int, pos Pos) error {
	if argc > 0xffff {
		return errAt(pos, "too many arguments to host call %s", name)
	}
	idx, err := f.c.addString(name)
	if err != nil {
		return err
	}
	if idx > 0xffff {
		return errAt(pos, "constant index for host call %s exceeds u16", name)
	}
	f.record(pos)
	f.code = append(f.code, nvm.OpCallHost)
	f.code = appendU16(f.code, uint16(idx))
	f.code = appendU16(f.code, uint16(argc))
	return nil
}

func (f *fnCompiler) emitJump(op byte, pos Pos) int {
	return f.emitU32(op, 0, pos)
}

func (f *fnCompiler) patchJump(pc int, target int) {
	binary.BigEndian.PutUint32(f.code[pc+1:pc+5], uint32(target))
}

func appendU16(b []byte, v uint16) []byte {
	return append(b, byte(v>>8), byte(v))
}

func appendU32(b []byte, v uint32) []byte {
	return append(b, byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
}

func (f *fnCompiler) emitBool(v bool, pos Pos) {
	if v {
		f.emitU8(nvm.OpConstBool, 1, pos)
	} else {
		f.emitU8(nvm.OpConstBool, 0, pos)
	}
}

func (f *fnCompiler) emitNull(pos Pos) { f.emit0(nvm.OpConstNull, pos) }

func (f *fnCompiler) emitString(s string, pos Pos) error {
	idx, err := f.c.addString(s)
	if err != nil {
		return err
	}
	f.emitU32(nvm.OpConstStr, idx, pos)
	return nil
}

// --- statements -----------------------------------------------------------

func (f *fnCompiler) compileBlock(b *block) error {
	f.pushScope()
	defer f.popScope()
	for _, s := range b.stmts {
		if err := f.compileStmt(s); err != nil {
			return err
		}
	}
	return nil
}

func (f *fnCompiler) compileStmt(s stmt) error {
	switch t := s.(type) {
	case *letStmt:
		if _, exists := f.currentScope()[t.name]; exists {
			return errAt(t.pos, "duplicate local variable %q", t.name)
		}
		if err := f.compileExpr(t.init); err != nil {
			return err
		}
		typ := normType(t.typ)
		if typ == "any" && t.typ == "" {
			typ = f.typeOf(t.init)
		}
		slot, err := f.allocSlot(t.pos)
		if err != nil {
			return err
		}
		f.currentScope()[t.name] = varInfo{slot: slot, typ: typ}
		f.emitU16(nvm.OpStoreLocal, slot, t.pos)
		return nil
	case *assignStmt:
		return f.compileAssign(t)
	case *returnStmt:
		if t.value == nil {
			f.emitNull(t.pos)
		} else if err := f.compileExpr(t.value); err != nil {
			return err
		}
		f.emit0(nvm.OpRet, t.pos)
		return nil
	case *ifStmt:
		return f.compileIf(t)
	case *whileStmt:
		return f.compileWhile(t)
	case *breakStmt:
		if len(f.loops) == 0 {
			return errAt(t.pos, "break outside loop")
		}
		lp := f.loops[len(f.loops)-1]
		pc := f.emitJump(nvm.OpJump, t.pos)
		lp.breaks = append(lp.breaks, pc)
		return nil
	case *continueStmt:
		if len(f.loops) == 0 {
			return errAt(t.pos, "continue outside loop")
		}
		lp := f.loops[len(f.loops)-1]
		f.emitU32(nvm.OpJump, lp.continueTarget, t.pos)
		return nil
	case *exprStmt:
		if err := f.compileExpr(t.x); err != nil {
			return err
		}
		f.emit0(nvm.OpPop, t.pos)
		return nil
	}
	return errAt(s.stmtPos(), "unsupported statement")
}

func (f *fnCompiler) compileAssign(t *assignStmt) error {
	switch target := t.target.(type) {
	case *identExpr:
		v, ok := f.lookup(target.name)
		if !ok {
			return errAt(target.pos, "undefined variable %q", target.name)
		}
		if err := f.compileExpr(t.value); err != nil {
			return err
		}
		f.emitU16(nvm.OpStoreLocal, v.slot, t.pos)
		return nil
	case *indexExpr:
		base, ok := target.x.(*identExpr)
		if !ok {
			return errAt(t.pos, "indexed assignment requires a local variable base")
		}
		v, ok := f.lookup(base.name)
		if !ok {
			return errAt(base.pos, "undefined variable %q", base.name)
		}
		f.emitU16(nvm.OpLoadLocal, v.slot, base.pos)
		if err := f.compileExpr(target.index); err != nil {
			return err
		}
		if err := f.compileExpr(t.value); err != nil {
			return err
		}
		f.emit0(nvm.OpSetIndex, t.pos)
		f.emitU16(nvm.OpStoreLocal, v.slot, t.pos)
		return nil
	case *fieldExpr:
		base, ok := target.x.(*identExpr)
		if !ok {
			return errAt(t.pos, "field assignment requires a local variable base")
		}
		v, ok := f.lookup(base.name)
		if !ok {
			return errAt(base.pos, "undefined variable %q", base.name)
		}
		f.emitU16(nvm.OpLoadLocal, v.slot, base.pos)
		if err := f.emitString(target.name, target.pos); err != nil {
			return err
		}
		if err := f.compileExpr(t.value); err != nil {
			return err
		}
		f.emit0(nvm.OpSetIndex, t.pos)
		f.emitU16(nvm.OpStoreLocal, v.slot, t.pos)
		return nil
	}
	return errAt(t.pos, "unsupported assignment target")
}

func (f *fnCompiler) compileIf(t *ifStmt) error {
	if err := f.compileExpr(t.cond); err != nil {
		return err
	}
	jf := f.emitJump(nvm.OpJumpIfFalse, t.cond.exprPos())
	if err := f.compileBlock(t.then); err != nil {
		return err
	}
	if t.elseBlk == nil && t.elseIf == nil {
		f.patchJump(jf, len(f.code))
		return nil
	}
	jend := f.emitJump(nvm.OpJump, t.pos)
	f.patchJump(jf, len(f.code))
	if t.elseIf != nil {
		if err := f.compileIf(t.elseIf); err != nil {
			return err
		}
	} else {
		if err := f.compileBlock(t.elseBlk); err != nil {
			return err
		}
	}
	f.patchJump(jend, len(f.code))
	return nil
}

func (f *fnCompiler) compileWhile(t *whileStmt) error {
	condPC := len(f.code)
	if err := f.compileExpr(t.cond); err != nil {
		return err
	}
	jf := f.emitJump(nvm.OpJumpIfFalse, t.cond.exprPos())
	lp := &loopCtx{continueTarget: uint32(condPC)}
	f.loops = append(f.loops, lp)
	if err := f.compileBlock(t.body); err != nil {
		return err
	}
	f.loops = f.loops[:len(f.loops)-1]
	f.emitU32(nvm.OpJump, uint32(condPC), t.pos)
	end := len(f.code)
	f.patchJump(jf, end)
	for _, pc := range lp.breaks {
		f.patchJump(pc, end)
	}
	return nil
}

// --- expressions ----------------------------------------------------------

func (f *fnCompiler) compileExpr(e expr) error {
	switch t := e.(type) {
	case *intLit:
		f.emitI64(nvm.OpConstI64, t.val, t.pos)
		return nil
	case *stringLit:
		return f.emitString(t.val, t.pos)
	case *boolLit:
		f.emitBool(t.val, t.pos)
		return nil
	case *nullLit:
		f.emitNull(t.pos)
		return nil
	case *identExpr:
		v, ok := f.lookup(t.name)
		if !ok {
			return errAt(t.pos, "undefined variable %q", t.name)
		}
		f.emitU16(nvm.OpLoadLocal, v.slot, t.pos)
		return nil
	case *unaryExpr:
		if err := f.compileExpr(t.x); err != nil {
			return err
		}
		switch t.op {
		case "!":
			f.emit0(nvm.OpNot, t.pos)
		case "-":
			f.emit0(nvm.OpNeg, t.pos)
		case "+":
			// unary plus is the identity
		default:
			return errAt(t.pos, "unknown unary operator %q", t.op)
		}
		return nil
	case *binaryExpr:
		return f.compileBinary(t)
	case *callExpr:
		return f.compileCall(t)
	case *indexExpr:
		if err := f.compileExpr(t.x); err != nil {
			return err
		}
		if err := f.compileExpr(t.index); err != nil {
			return err
		}
		f.emit0(nvm.OpIndex, t.pos)
		return nil
	case *fieldExpr:
		if err := f.compileExpr(t.x); err != nil {
			return err
		}
		if err := f.emitString(t.name, t.pos); err != nil {
			return err
		}
		f.emit0(nvm.OpIndex, t.pos)
		return nil
	case *listLit:
		for _, el := range t.elems {
			if err := f.compileExpr(el); err != nil {
				return err
			}
		}
		f.emitU32(nvm.OpListNew, uint32(len(t.elems)), t.pos)
		return nil
	case *mapLit:
		for _, ent := range t.entries {
			if err := f.emitString(ent.key, ent.pos); err != nil {
				return err
			}
			if err := f.compileExpr(ent.value); err != nil {
				return err
			}
		}
		f.emitU32(nvm.OpMapNew, uint32(len(t.entries)), t.pos)
		return nil
	}
	return errAt(e.exprPos(), "unsupported expression")
}

func (f *fnCompiler) compileBinary(t *binaryExpr) error {
	switch t.op {
	case "&&":
		if err := f.compileExpr(t.left); err != nil {
			return err
		}
		jf := f.emitJump(nvm.OpJumpIfFalse, t.pos)
		if err := f.compileExpr(t.right); err != nil {
			return err
		}
		jend := f.emitJump(nvm.OpJump, t.pos)
		f.patchJump(jf, len(f.code))
		f.emitBool(false, t.pos)
		f.patchJump(jend, len(f.code))
		return nil
	case "||":
		if err := f.compileExpr(t.left); err != nil {
			return err
		}
		jt := f.emitJump(nvm.OpJumpIfTrue, t.pos)
		if err := f.compileExpr(t.right); err != nil {
			return err
		}
		jend := f.emitJump(nvm.OpJump, t.pos)
		f.patchJump(jt, len(f.code))
		f.emitBool(true, t.pos)
		f.patchJump(jend, len(f.code))
		return nil
	}
	if err := f.compileExpr(t.left); err != nil {
		return err
	}
	if err := f.compileExpr(t.right); err != nil {
		return err
	}
	var op byte
	switch t.op {
	case "+":
		lt, rt := f.typeOf(t.left), f.typeOf(t.right)
		if lt == "list" || rt == "list" || lt == "map" || rt == "map" {
			return errAt(t.pos, "operator + is not defined for list/map values; use index assignment instead")
		}
		if lt == "string" || rt == "string" {
			op = nvm.OpConcat
		} else {
			op = nvm.OpAdd
		}
	case "-":
		op = nvm.OpSub
	case "*":
		op = nvm.OpMul
	case "/":
		op = nvm.OpDiv
	case "%":
		op = nvm.OpMod
	case "==":
		op = nvm.OpEq
	case "!=":
		op = nvm.OpNe
	case "<":
		op = nvm.OpLt
	case "<=":
		op = nvm.OpLe
	case ">":
		op = nvm.OpGt
	case ">=":
		op = nvm.OpGe
	default:
		return errAt(t.pos, "unknown binary operator %q", t.op)
	}
	f.emit0(op, t.pos)
	return nil
}

// dottedPath flattens an identifier or field chain such as panel.core.invoke
// into a dotted string. It returns false for any other expression.
func dottedPath(e expr) (string, bool) {
	switch t := e.(type) {
	case *identExpr:
		return t.name, true
	case *fieldExpr:
		base, ok := dottedPath(t.x)
		if !ok {
			return "", false
		}
		return base + "." + t.name, true
	}
	return "", false
}

func hostArity(name string) (int, bool) {
	switch name {
	case "panel.core.invoke":
		return 3, true
	case "panel.storage.get", "panel.storage.delete":
		return 2, true
	case "panel.storage.put", "panel.jobs.enqueue", "panel.logs.write":
		return 3, true
	case "panel.events.publish", "panel.http.request":
		return 2, true
	}
	return 0, false
}

func (f *fnCompiler) compileCall(t *callExpr) error {
	path, isPath := dottedPath(t.callee)
	if isPath && strings.HasPrefix(path, "panel.") {
		if want, known := hostArity(path); known && len(t.args) != want {
			return errAt(t.pos, "host call %s expects %d argument(s), got %d", path, want, len(t.args))
		}
		for _, a := range t.args {
			if err := f.compileExpr(a); err != nil {
				return err
			}
		}
		if err := f.emitCallHost(path, len(t.args), t.pos); err != nil {
			return err
		}
		hc := HostCall{Name: path, File: t.pos.File, Line: t.pos.Line, Col: t.pos.Col}
		if path == "panel.core.invoke" && len(t.args) >= 2 {
			if c, ok := t.args[0].(*stringLit); ok {
				hc.Capability = c.val
			}
			if o, ok := t.args[1].(*stringLit); ok {
				hc.Operation = o.val
			}
		}
		f.c.recordHostCall(hc)
		return nil
	}
	if isPath && strings.Contains(path, ".") {
		return errAt(t.callee.exprPos(), "unsupported call target %q; only local functions and panel.* host calls can be called", path)
	}
	name := ""
	if id, ok := t.callee.(*identExpr); ok {
		name = id.name
	}
	if name == "" {
		return errAt(t.callee.exprPos(), "unsupported call target")
	}
	if idx, ok := f.c.fnByName[name]; ok {
		decl := f.c.fnDecls[idx]
		if len(t.args) != len(decl.params) {
			return errAt(t.pos, "function %q expects %d argument(s), got %d", name, len(decl.params), len(t.args))
		}
		for _, a := range t.args {
			if err := f.compileExpr(a); err != nil {
				return err
			}
		}
		f.emitU16(nvm.OpCall, uint16(idx), t.pos)
		return nil
	}
	if name == "len" {
		if len(t.args) != 1 {
			return errAt(t.pos, "len expects 1 argument, got %d", len(t.args))
		}
		if err := f.compileExpr(t.args[0]); err != nil {
			return err
		}
		f.emit0(nvm.OpLen, t.pos)
		return nil
	}
	return errAt(t.pos, "undefined function %q", name)
}

// --- lightweight static types --------------------------------------------

// typeOf performs best-effort type inference. It is only used to select
// string concatenation versus integer addition and to mirror declared types;
// full type checking is intentionally left to runtime host API validation.
func (f *fnCompiler) typeOf(e expr) string {
	switch t := e.(type) {
	case *intLit:
		return "int"
	case *stringLit:
		return "string"
	case *boolLit:
		return "bool"
	case *nullLit:
		return "any"
	case *identExpr:
		if v, ok := f.lookup(t.name); ok {
			return v.typ
		}
	case *binaryExpr:
		switch t.op {
		case "&&", "||", "==", "!=", "<", "<=", ">", ">=":
			return "bool"
		case "+":
			lt, rt := f.typeOf(t.left), f.typeOf(t.right)
			if lt == "list" || rt == "list" || lt == "map" || rt == "map" {
				return "any"
			}
			if lt == "string" || rt == "string" {
				return "string"
			}
			if lt == "int" && rt == "int" {
				return "int"
			}
			return "any"
		default:
			if f.typeOf(t.left) == "int" && f.typeOf(t.right) == "int" {
				return "int"
			}
			return "any"
		}
	case *unaryExpr:
		if t.op == "!" {
			return "bool"
		}
		return f.typeOf(t.x)
	case *listLit:
		return "list"
	case *mapLit:
		return "map"
	case *callExpr:
		if path, ok := dottedPath(t.callee); ok {
			if strings.HasPrefix(path, "panel.") {
				return "any"
			}
			if path == "len" {
				return "int"
			}
			if idx, ok := f.c.fnByName[path]; ok {
				return normType(f.c.fnDecls[idx].retType)
			}
		}
		if id, ok := t.callee.(*identExpr); ok && id.name == "len" {
			return "int"
		}
	}
	return "any"
}

// FormatError formats a compiler error for CLI output. It is a convenience for
// callers that want a single line including file, line and column.
func FormatError(err error) string {
	if err == nil {
		return ""
	}
	var ce *Error
	if errors.As(err, &ce) {
		return ce.Error()
	}
	return err.Error()
}
