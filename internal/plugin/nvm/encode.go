package nvm

import (
	"encoding/binary"
	"sort"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

// Encode serializes and verifies a module. The encoding is deterministic:
// exports are sorted by name and map-constant keys are sorted, so identical
// modules always produce identical bytes. It returns a *errs.Error with code
// PLUGIN_INVALID for an invalid or oversized module.
func Encode(m *Module) ([]byte, error) {
	if err := Validate(m); err != nil {
		return nil, err
	}
	size := moduleEncodedSize(m)
	buf := make([]byte, 0, size)
	buf = append(buf, Magic...)
	buf = binary.BigEndian.AppendUint16(buf, FormatVersion)
	buf = binary.BigEndian.AppendUint16(buf, 0) // reserved flags
	buf = appendString(buf, m.Name)
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(m.Constants)))
	for i := range m.Constants {
		buf = appendValue(buf, m.Constants[i])
	}
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(m.Functions)))
	for i := range m.Functions {
		fn := &m.Functions[i]
		buf = appendString(buf, fn.Name)
		buf = binary.BigEndian.AppendUint16(buf, fn.Args)
		buf = binary.BigEndian.AppendUint16(buf, fn.Locals)
		buf = binary.BigEndian.AppendUint32(buf, uint32(len(fn.Code)))
		buf = append(buf, fn.Code...)
	}
	exportNames := make([]string, 0, len(m.Exports))
	for name := range m.Exports {
		exportNames = append(exportNames, name)
	}
	sort.Strings(exportNames)
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(m.Exports)))
	for _, name := range exportNames {
		buf = appendString(buf, name)
		buf = binary.BigEndian.AppendUint16(buf, m.Exports[name])
	}
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(m.SourceMap)))
	for i := range m.SourceMap {
		se := &m.SourceMap[i]
		buf = binary.BigEndian.AppendUint16(buf, se.Func)
		buf = binary.BigEndian.AppendUint32(buf, se.PC)
		buf = appendString(buf, se.File)
		buf = binary.BigEndian.AppendUint32(buf, se.Line)
	}
	if len(buf) > MaxModuleBytes {
		return nil, invalidModule("encoded module is %d bytes (max %d)", len(buf), MaxModuleBytes)
	}
	return buf, nil
}

func appendString(buf []byte, s string) []byte {
	buf = binary.BigEndian.AppendUint16(buf, uint16(len(s)))
	return append(buf, s...)
}

func appendValue(buf []byte, v Value) []byte {
	switch v.Kind {
	case KindNull:
		return append(buf, 0)
	case KindBool:
		if v.Bool {
			return append(buf, 2)
		}
		return append(buf, 1)
	case KindInt:
		buf = append(buf, 3)
		return binary.BigEndian.AppendUint64(buf, uint64(v.Int))
	case KindString:
		buf = append(buf, 4)
		return appendString(buf, v.Str)
	case KindBytes:
		buf = append(buf, 5)
		buf = binary.BigEndian.AppendUint32(buf, uint32(len(v.Bytes)))
		return append(buf, v.Bytes...)
	case KindList:
		buf = append(buf, 6)
		buf = binary.BigEndian.AppendUint32(buf, uint32(len(v.List)))
		for i := range v.List {
			buf = appendValue(buf, v.List[i])
		}
		return buf
	case KindMap:
		buf = append(buf, 7)
		buf = binary.BigEndian.AppendUint32(buf, uint32(len(v.Map)))
		keys := make([]string, 0, len(v.Map))
		for k := range v.Map {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			buf = appendString(buf, k)
			buf = appendValue(buf, v.Map[k])
		}
		return buf
	default:
		// Validate rejects unknown kinds before Encode gets here.
		return buf
	}
}

// moduleEncodedSize mirrors the encoder exactly. It is used by Validate and to
// preallocate the encode buffer.
func moduleEncodedSize(m *Module) int64 {
	n := int64(4 + 2 + 2)
	n += 2 + int64(len(m.Name))
	n += 4
	for i := range m.Constants {
		n += valueEncodedSize(m.Constants[i])
	}
	n += 4
	for i := range m.Functions {
		fn := &m.Functions[i]
		n += 2 + int64(len(fn.Name)) + 2 + 2 + 4 + int64(len(fn.Code))
	}
	n += 4
	for name := range m.Exports {
		n += 2 + int64(len(name)) + 2
	}
	n += 4
	for i := range m.SourceMap {
		se := &m.SourceMap[i]
		n += 2 + 4 + 2 + int64(len(se.File)) + 4
	}
	return n
}

func valueEncodedSize(v Value) int64 {
	switch v.Kind {
	case KindNull, KindBool:
		return 1
	case KindInt:
		return 9
	case KindString:
		return 1 + 2 + int64(len(v.Str))
	case KindBytes:
		return 1 + 4 + int64(len(v.Bytes))
	case KindList:
		n := int64(1 + 4)
		for i := range v.List {
			n += valueEncodedSize(v.List[i])
		}
		return n
	case KindMap:
		n := int64(1 + 4)
		for k, vv := range v.Map {
			n += 2 + int64(len(k)) + valueEncodedSize(vv)
		}
		return n
	default:
		return 0
	}
}

// Decode parses a binary module using the frozen NVM1 format and then runs
// Validate. Input is strictly bounded to MaxModuleBytes and no trailing bytes
// are accepted. Decoded strings, bytes and code never alias the input buffer.
func Decode(data []byte) (*Module, error) {
	if len(data) > MaxModuleBytes {
		return nil, invalidModule("module is %d bytes (max %d)", len(data), MaxModuleBytes)
	}
	d := &decoder{data: data}
	hdr := d.take(4)
	if d.err != nil {
		return nil, d.err
	}
	if string(hdr) != Magic {
		return nil, invalidModule("bad magic %q", hdr)
	}
	version := d.u16()
	if d.err != nil {
		return nil, d.err
	}
	if version != FormatVersion {
		return nil, invalidModule("unsupported module version %d (want %d)", version, FormatVersion)
	}
	flags := d.u16()
	if d.err != nil {
		return nil, d.err
	}
	if flags != 0 {
		return nil, invalidModule("unsupported module flags 0x%04x", flags)
	}
	m := &Module{Version: version}
	m.Name = d.str()
	if d.err != nil {
		return nil, d.err
	}

	constCount := d.u32()
	if d.err != nil {
		return nil, d.err
	}
	if constCount > MaxConsts {
		return nil, invalidModule("too many constants: %d (max %d)", constCount, MaxConsts)
	}
	if constCount > 0 {
		consts := make([]Value, 0, smallCap(constCount))
		for i := uint32(0); i < constCount; i++ {
			consts = append(consts, d.value(0))
			if d.err != nil {
				return nil, d.err
			}
		}
		m.Constants = consts
	}

	funcCount := d.u32()
	if d.err != nil {
		return nil, d.err
	}
	if funcCount > MaxFuncs {
		return nil, invalidModule("too many functions: %d (max %d)", funcCount, MaxFuncs)
	}
	if funcCount > 0 {
		funcs := make([]Function, 0, smallCap(funcCount))
		for i := uint32(0); i < funcCount; i++ {
			var fn Function
			fn.Name = d.str()
			fn.Args = d.u16()
			fn.Locals = d.u16()
			codeLen := d.u32()
			if d.err != nil {
				return nil, d.err
			}
			if uint64(codeLen) > MaxModuleBytes {
				return nil, invalidModule("function %q: code length %d exceeds module limit", fn.Name, codeLen)
			}
			if uint64(codeLen) > uint64(len(d.data)-d.off) {
				return nil, invalidModule("function %q: truncated code", fn.Name)
			}
			fn.Code = append([]byte(nil), d.take(int(codeLen))...)
			funcs = append(funcs, fn)
		}
		m.Functions = funcs
	}

	exportCount := d.u32()
	if d.err != nil {
		return nil, d.err
	}
	if exportCount > maxExports {
		return nil, invalidModule("too many exports: %d (max %d)", exportCount, maxExports)
	}
	if exportCount > 0 {
		exports := make(map[string]uint16, smallCap(exportCount))
		for i := uint32(0); i < exportCount; i++ {
			name := d.str()
			idx := d.u16()
			if d.err != nil {
				return nil, d.err
			}
			if int(idx) >= len(m.Functions) {
				return nil, invalidModule("export %q references missing function %d", name, idx)
			}
			if _, dup := exports[name]; dup {
				return nil, invalidModule("duplicate export %q", name)
			}
			exports[name] = idx
		}
		m.Exports = exports
	}

	sourceCount := d.u32()
	if d.err != nil {
		return nil, d.err
	}
	if sourceCount > maxSourceEntries {
		return nil, invalidModule("too many source-map entries: %d (max %d)", sourceCount, maxSourceEntries)
	}
	if sourceCount > 0 {
		sources := make([]SourceEntry, 0, smallCap(sourceCount))
		for i := uint32(0); i < sourceCount; i++ {
			var se SourceEntry
			se.Func = d.u16()
			se.PC = d.u32()
			se.File = d.str()
			se.Line = d.u32()
			if d.err != nil {
				return nil, d.err
			}
			if int(se.Func) >= len(m.Functions) {
				return nil, invalidModule("source-map entry %d references missing function %d", i, se.Func)
			}
			sources = append(sources, se)
		}
		m.SourceMap = sources
	}

	if d.off != len(d.data) {
		return nil, invalidModule("trailing bytes after module (%d)", len(d.data)-d.off)
	}
	if err := Validate(m); err != nil {
		return nil, err
	}
	return m, nil
}

// smallCap bounds preallocation from untrusted counts so a truncated module
// cannot trigger a huge allocation before the read fails.
func smallCap(count uint32) int {
	if count > 256 {
		return 256
	}
	return int(count)
}

type decoder struct {
	data  []byte
	off   int
	nodes int
	err   *errs.Error
}

func (d *decoder) fail(format string, args ...any) {
	if d.err == nil {
		d.err = invalidModule(format, args...)
	}
}

func (d *decoder) take(n int) []byte {
	if d.err != nil {
		return nil
	}
	if n < 0 || n > len(d.data)-d.off {
		d.fail("truncated module at offset %d", d.off)
		return nil
	}
	b := d.data[d.off : d.off+n]
	d.off += n
	return b
}

func (d *decoder) u8() byte {
	b := d.take(1)
	if len(b) != 1 {
		return 0
	}
	return b[0]
}

func (d *decoder) u16() uint16 {
	b := d.take(2)
	if len(b) != 2 {
		return 0
	}
	return binary.BigEndian.Uint16(b)
}

func (d *decoder) u32() uint32 {
	b := d.take(4)
	if len(b) != 4 {
		return 0
	}
	return binary.BigEndian.Uint32(b)
}

func (d *decoder) u64() uint64 {
	b := d.take(8)
	if len(b) != 8 {
		return 0
	}
	return binary.BigEndian.Uint64(b)
}

func (d *decoder) str() string {
	n := d.u16()
	if d.err != nil {
		return ""
	}
	b := d.take(int(n))
	if d.err != nil {
		return ""
	}
	return string(b)
}

func (d *decoder) bytes() []byte {
	n := d.u32()
	if d.err != nil {
		return nil
	}
	if uint64(n) > uint64(len(d.data)-d.off) {
		d.fail("truncated byte string at offset %d", d.off)
		return nil
	}
	b := d.take(int(n))
	if d.err != nil {
		return nil
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out
}

func (d *decoder) value(depth int) Value {
	if d.err != nil {
		return Null()
	}
	if depth > maxValueDepth {
		d.fail("constant nesting exceeds %d", maxValueDepth)
		return Null()
	}
	d.nodes++
	if d.nodes > maxConstNodes {
		d.fail("constant pool exceeds %d values", maxConstNodes)
		return Null()
	}
	kind := d.u8()
	if d.err != nil {
		return Null()
	}
	switch kind {
	case 0:
		return Null()
	case 1:
		return Bool(false)
	case 2:
		return Bool(true)
	case 3:
		return Int(int64(d.u64()))
	case 4:
		return String(d.str())
	case 5:
		return Bytes(d.bytes())
	case 6:
		count := d.u32()
		if d.err != nil {
			return Null()
		}
		if uint64(count) > uint64(maxConstNodes-d.nodes) {
			d.fail("constant pool exceeds %d values", maxConstNodes)
			return Null()
		}
		if uint64(count) > uint64(len(d.data)-d.off) {
			d.fail("truncated list constant at offset %d", d.off)
			return Null()
		}
		list := make([]Value, 0, int(count))
		for i := uint32(0); i < count; i++ {
			list = append(list, d.value(depth+1))
			if d.err != nil {
				return Null()
			}
		}
		return List(list)
	case 7:
		count := d.u32()
		if d.err != nil {
			return Null()
		}
		if uint64(count) > uint64(maxConstNodes-d.nodes) {
			d.fail("constant pool exceeds %d values", maxConstNodes)
			return Null()
		}
		if uint64(count)*3 > uint64(len(d.data)-d.off) {
			d.fail("truncated map constant at offset %d", d.off)
			return Null()
		}
		mp := make(map[string]Value, int(count))
		for i := uint32(0); i < count; i++ {
			key := d.str()
			val := d.value(depth + 1)
			if d.err != nil {
				return Null()
			}
			if _, dup := mp[key]; dup {
				d.fail("duplicate map key %q in constant", key)
				return Null()
			}
			mp[key] = val
		}
		return Map(mp)
	default:
		d.fail("unknown value kind %d", kind)
		return Null()
	}
}
