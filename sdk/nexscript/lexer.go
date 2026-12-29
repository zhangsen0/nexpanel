// Package nexscript implements the NexScript source language compiler for
// NexPanel plugins. NexScript is a small, deliberately restricted language
// that compiles to the NexPanel Virtual Machine (NVM) bytecode.
package nexscript

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Pos identifies a location in a NexScript source file.
type Pos struct {
	File string
	Line int
	Col  int
}

func (p Pos) String() string {
	file := p.File
	if file == "" {
		file = "<input>"
	}
	return fmt.Sprintf("%s:%d:%d", file, p.Line, p.Col)
}

// Error is a compiler diagnostic with a source position.
type Error struct {
	File string
	Line int
	Col  int
	Msg  string
}

func (e *Error) Error() string {
	file := e.File
	if file == "" {
		file = "<input>"
	}
	return fmt.Sprintf("%s:%d:%d: %s", file, e.Line, e.Col, e.Msg)
}

func errAt(pos Pos, format string, args ...any) *Error {
	return &Error{File: pos.File, Line: pos.Line, Col: pos.Col, Msg: fmt.Sprintf(format, args...)}
}

type tokKind int

const (
	tokEOF tokKind = iota
	tokIdent
	tokInt
	tokString
	tokOp
)

func (k tokKind) String() string {
	switch k {
	case tokEOF:
		return "end of file"
	case tokIdent:
		return "identifier"
	case tokInt:
		return "integer"
	case tokString:
		return "string"
	case tokOp:
		return "operator"
	}
	return "token"
}

type token struct {
	kind   tokKind
	text   string
	intVal int64
	pos    Pos
}

type lexer struct {
	file string
	src  []rune
	i    int
	line int
	col  int
}

func newLexer(file string, src []byte) *lexer {
	return &lexer{file: file, src: []rune(string(src)), line: 1, col: 1}
}

func (l *lexer) pos() Pos { return Pos{File: l.file, Line: l.line, Col: l.col} }

func (l *lexer) peek() rune {
	if l.i >= len(l.src) {
		return 0
	}
	return l.src[l.i]
}

func (l *lexer) peekAt(n int) rune {
	if l.i+n >= len(l.src) {
		return 0
	}
	return l.src[l.i+n]
}

func (l *lexer) advance() rune {
	if l.i >= len(l.src) {
		return 0
	}
	r := l.src[l.i]
	l.i++
	if r == '\n' {
		l.line++
		l.col = 1
	} else {
		l.col++
	}
	return r
}

func (l *lexer) skipSpaceAndComments() error {
	for {
		r := l.peek()
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' || r == '\v' || r == '\f' {
			l.advance()
			continue
		}
		if r == '/' && l.peekAt(1) == '/' {
			for l.i < len(l.src) && l.peek() != '\n' {
				l.advance()
			}
			continue
		}
		if r == '/' && l.peekAt(1) == '*' {
			start := l.pos()
			l.advance()
			l.advance()
			closed := false
			for l.i < len(l.src) {
				if l.peek() == '*' && l.peekAt(1) == '/' {
					l.advance()
					l.advance()
					closed = true
					break
				}
				l.advance()
			}
			if !closed {
				return errAt(start, "unterminated block comment")
			}
			continue
		}
		return nil
	}
}

func (l *lexer) scanIdent() token {
	start := l.pos()
	var b strings.Builder
	for {
		r := l.peek()
		if r == '_' || unicode.IsLetter(r) || (b.Len() > 0 && unicode.IsDigit(r)) {
			b.WriteRune(l.advance())
			continue
		}
		break
	}
	return token{kind: tokIdent, text: b.String(), pos: start}
}

func (l *lexer) scanNumber() (token, error) {
	start := l.pos()
	var b strings.Builder
	if l.peek() == '0' && (l.peekAt(1) == 'x' || l.peekAt(1) == 'X') {
		b.WriteRune(l.advance())
		b.WriteRune(l.advance())
		for isHex(l.peek()) {
			b.WriteRune(l.advance())
		}
	} else {
		for unicode.IsDigit(l.peek()) {
			b.WriteRune(l.advance())
		}
	}
	text := b.String()
	if text == "" {
		return token{}, errAt(start, "expected integer literal")
	}
	base := 10
	digits := text
	if strings.HasPrefix(text, "0x") || strings.HasPrefix(text, "0X") {
		base = 16
		digits = text[2:]
		if digits == "" {
			return token{}, errAt(start, "invalid integer literal %q", text)
		}
	}
	n, err := strconv.ParseInt(digits, base, 64)
	if err != nil {
		return token{}, errAt(start, "integer literal out of range: %s", text)
	}
	// Reject a trailing identifier character such as "12abc".
	if r := l.peek(); r == '_' || unicode.IsLetter(r) {
		return token{}, errAt(start, "invalid integer literal")
	}
	return token{kind: tokInt, text: text, intVal: n, pos: start}, nil
}

func isHex(r rune) bool {
	return (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')
}

func hexVal(r rune) (int, bool) {
	switch {
	case r >= '0' && r <= '9':
		return int(r - '0'), true
	case r >= 'a' && r <= 'f':
		return int(r-'a') + 10, true
	case r >= 'A' && r <= 'F':
		return int(r-'A') + 10, true
	}
	return 0, false
}

func (l *lexer) scanString() (token, error) {
	start := l.pos()
	quote := l.advance()
	var b strings.Builder
	for {
		if l.i >= len(l.src) {
			return token{}, errAt(start, "unterminated string literal")
		}
		r := l.advance()
		if r == quote {
			break
		}
		if r == '\n' {
			return token{}, errAt(start, "unterminated string literal")
		}
		if r != '\\' {
			b.WriteRune(r)
			continue
		}
		if l.i >= len(l.src) {
			return token{}, errAt(start, "unterminated escape sequence")
		}
		esc := l.advance()
		switch esc {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case '\\':
			b.WriteByte('\\')
		case '"':
			b.WriteByte('"')
		case '\'':
			b.WriteByte('\'')
		case '0':
			b.WriteByte(0)
		case 'x':
			if v, ok := l.readHex(2); ok {
				b.WriteByte(byte(v))
			} else {
				return token{}, errAt(start, "invalid \\x escape")
			}
		case 'u':
			v, ok := l.readHex(4)
			if !ok || !utf8.ValidRune(rune(v)) {
				return token{}, errAt(start, "invalid \\u escape")
			}
			b.WriteRune(rune(v))
		case 'U':
			v, ok := l.readHex(8)
			if !ok || !utf8.ValidRune(rune(v)) {
				return token{}, errAt(start, "invalid \\U escape")
			}
			b.WriteRune(rune(v))
		default:
			return token{}, errAt(start, "unknown escape sequence \\%c", esc)
		}
	}
	return token{kind: tokString, text: b.String(), pos: start}, nil
}

func (l *lexer) readHex(n int) (int, bool) {
	v := 0
	for i := 0; i < n; i++ {
		d, ok := hexVal(l.peek())
		if !ok {
			return 0, false
		}
		v = v*16 + d
		l.advance()
	}
	return v, true
}

func (l *lexer) next() (token, error) {
	if err := l.skipSpaceAndComments(); err != nil {
		return token{}, err
	}
	if l.i >= len(l.src) {
		return token{kind: tokEOF, pos: l.pos()}, nil
	}
	start := l.pos()
	r := l.peek()
	switch {
	case r == '_' || unicode.IsLetter(r):
		return l.scanIdent(), nil
	case unicode.IsDigit(r):
		return l.scanNumber()
	case r == '"' || r == '\'':
		return l.scanString()
	}
	// Two-character operators first.
	two := ""
	if l.i+1 < len(l.src) {
		two = string(l.src[l.i : l.i+2])
	}
	switch two {
	case "==", "!=", "<=", ">=", "&&", "||", "->":
		l.advance()
		l.advance()
		return token{kind: tokOp, text: two, pos: start}, nil
	}
	switch r {
	case '+', '-', '*', '/', '%', '<', '>', '!', '=', '(', ')', '{', '}', '[', ']', ',', ';', ':', '.', '?':
		l.advance()
		return token{kind: tokOp, text: string(r), pos: start}, nil
	}
	return token{}, errAt(start, "unexpected character %q", string(r))
}

func lexAll(file string, src []byte) ([]token, error) {
	l := newLexer(file, src)
	var toks []token
	for {
		t, err := l.next()
		if err != nil {
			return nil, err
		}
		toks = append(toks, t)
		if t.kind == tokEOF {
			return toks, nil
		}
	}
}
