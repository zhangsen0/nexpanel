package nexscript

import "strings"

type parser struct {
	toks []token
	idx  int
}

func parseProgram(filename string, src []byte) (*program, error) {
	toks, err := lexAll(filename, src)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks}
	prog := &program{}
	for {
		t := p.peek()
		if t.kind == tokEOF {
			break
		}
		if t.kind == tokIdent && t.text == "import" {
			imp, err := p.parseImport()
			if err != nil {
				return nil, err
			}
			prog.imports = append(prog.imports, imp)
			continue
		}
		if t.kind == tokIdent && (t.text == "export" || t.text == "fn") {
			fn, err := p.parseFunc()
			if err != nil {
				return nil, err
			}
			prog.funcs = append(prog.funcs, fn)
			continue
		}
		return nil, errAt(t.pos, "expected import or function declaration, got %q", t.text)
	}
	return prog, nil
}

func (p *parser) peek() token { return p.toks[p.idx] }

func (p *parser) peekAt(n int) token {
	if p.idx+n >= len(p.toks) {
		return p.toks[len(p.toks)-1]
	}
	return p.toks[p.idx+n]
}

func (p *parser) next() token {
	t := p.toks[p.idx]
	if p.idx < len(p.toks)-1 {
		p.idx++
	}
	return t
}

func (p *parser) isOp(op string) bool {
	t := p.peek()
	return t.kind == tokOp && t.text == op
}

func (p *parser) isKeyword(kw string) bool {
	t := p.peek()
	return t.kind == tokIdent && t.text == kw
}

func (p *parser) acceptOp(op string) bool {
	if p.isOp(op) {
		p.next()
		return true
	}
	return false
}

func (p *parser) acceptKeyword(kw string) bool {
	if p.isKeyword(kw) {
		p.next()
		return true
	}
	return false
}

func (p *parser) expectOp(op string) (token, error) {
	t := p.peek()
	if t.kind != tokOp || t.text != op {
		return token{}, errAt(t.pos, "expected %q, got %q", op, tokDesc(t))
	}
	return p.next(), nil
}

func (p *parser) expectIdent() (token, error) {
	t := p.peek()
	if t.kind != tokIdent {
		return token{}, errAt(t.pos, "expected identifier, got %q", tokDesc(t))
	}
	return p.next(), nil
}

func tokDesc(t token) string {
	if t.kind == tokEOF {
		return "end of file"
	}
	return t.text
}

func (p *parser) parseImport() (importDecl, error) {
	kw := p.next()
	var b strings.Builder
	if t := p.peek(); t.kind == tokString {
		p.next()
		b.WriteString(t.text)
	} else {
		id, err := p.expectIdent()
		if err != nil {
			return importDecl{}, err
		}
		b.WriteString(id.text)
		for p.isOp(".") {
			p.next()
			id, err := p.expectIdent()
			if err != nil {
				return importDecl{}, err
			}
			b.WriteString(".")
			b.WriteString(id.text)
		}
	}
	p.acceptOp(";")
	path := b.String()
	if !strings.HasPrefix(path, "panel.") || len(path) <= len("panel.") {
		return importDecl{}, errAt(kw.pos, "import must reference a host namespace under panel.*, got %q", path)
	}
	return importDecl{path: path, pos: kw.pos}, nil
}

func (p *parser) parseFunc() (*funcDecl, error) {
	fn := &funcDecl{retType: "any"}
	if p.acceptKeyword("export") {
		fn.exported = true
	}
	kw, err := p.expectIdent()
	if err != nil {
		return nil, err
	}
	if kw.text != "fn" {
		return nil, errAt(kw.pos, "expected 'fn', got %q", kw.text)
	}
	nameTok, err := p.expectIdent()
	if err != nil {
		return nil, err
	}
	fn.name = nameTok.text
	fn.pos = nameTok.pos
	if _, err := p.expectOp("("); err != nil {
		return nil, err
	}
	if !p.isOp(")") {
		for {
			pt, err := p.expectIdent()
			if err != nil {
				return nil, err
			}
			typ := "any"
			if p.acceptOp(":") {
				typ, err = p.parseType()
				if err != nil {
					return nil, err
				}
			}
			fn.params = append(fn.params, param{name: pt.text, typ: typ, pos: pt.pos})
			if p.acceptOp(",") {
				if p.isOp(")") {
					break
				}
				continue
			}
			break
		}
	}
	if _, err := p.expectOp(")"); err != nil {
		return nil, err
	}
	if p.acceptOp("->") {
		ret, err := p.parseType()
		if err != nil {
			return nil, err
		}
		fn.retType = ret
	}
	body, err := p.parseBlock()
	if err != nil {
		return nil, err
	}
	fn.body = body
	return fn, nil
}

func (p *parser) parseType() (string, error) {
	t, err := p.expectIdent()
	if err != nil {
		return "", err
	}
	name := t.text
	for p.isOp(".") {
		p.next()
		id, err := p.expectIdent()
		if err != nil {
			return "", err
		}
		name += "." + id.text
	}
	for p.isOp("[") && p.peekAt(1).kind == tokOp && p.peekAt(1).text == "]" {
		p.next()
		p.next()
		name += "[]"
	}
	return name, nil
}

func (p *parser) parseBlock() (*block, error) {
	open, err := p.expectOp("{")
	if err != nil {
		return nil, err
	}
	b := &block{pos: open.pos}
	for {
		t := p.peek()
		if t.kind == tokEOF {
			return nil, errAt(t.pos, "unexpected end of file: missing '}'")
		}
		if p.isOp("}") {
			p.next()
			return b, nil
		}
		if p.acceptOp(";") {
			continue
		}
		s, err := p.parseStmt()
		if err != nil {
			return nil, err
		}
		b.stmts = append(b.stmts, s)
	}
}

func (p *parser) parseStmt() (stmt, error) {
	t := p.peek()
	if t.kind == tokIdent {
		switch t.text {
		case "let":
			return p.parseLet()
		case "return":
			p.next()
			var val expr
			if !p.isOp(";") {
				var err error
				val, err = p.parseExpr()
				if err != nil {
					return nil, err
				}
			}
			if _, err := p.expectOp(";"); err != nil {
				return nil, err
			}
			return &returnStmt{value: val, pos: t.pos}, nil
		case "if":
			return p.parseIf()
		case "while":
			p.next()
			if _, err := p.expectOp("("); err != nil {
				return nil, err
			}
			cond, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			if _, err := p.expectOp(")"); err != nil {
				return nil, err
			}
			body, err := p.parseBlock()
			if err != nil {
				return nil, err
			}
			return &whileStmt{cond: cond, body: body, pos: t.pos}, nil
		case "break":
			p.next()
			if _, err := p.expectOp(";"); err != nil {
				return nil, err
			}
			return &breakStmt{pos: t.pos}, nil
		case "continue":
			p.next()
			if _, err := p.expectOp(";"); err != nil {
				return nil, err
			}
			return &continueStmt{pos: t.pos}, nil
		case "fn", "export", "import":
			return nil, errAt(t.pos, "unexpected %q inside function body", t.text)
		case "else":
			return nil, errAt(t.pos, "unexpected 'else' without matching 'if'")
		}
	}
	if p.isOp("{") {
		return nil, errAt(t.pos, "nested blocks are not supported; use if/while")
	}
	x, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if p.acceptOp("=") {
		val, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expectOp(";"); err != nil {
			return nil, err
		}
		switch x.(type) {
		case *identExpr, *indexExpr, *fieldExpr:
		default:
			return nil, errAt(t.pos, "cannot assign to this expression")
		}
		return &assignStmt{target: x, value: val, pos: t.pos}, nil
	}
	if _, err := p.expectOp(";"); err != nil {
		return nil, err
	}
	return &exprStmt{x: x, pos: t.pos}, nil
}

func (p *parser) parseLet() (stmt, error) {
	t := p.next() // let
	nameTok, err := p.expectIdent()
	if err != nil {
		return nil, err
	}
	typ := ""
	if p.acceptOp(":") {
		typ, err = p.parseType()
		if err != nil {
			return nil, err
		}
	}
	if _, err := p.expectOp("="); err != nil {
		return nil, err
	}
	init, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expectOp(";"); err != nil {
		return nil, err
	}
	return &letStmt{name: nameTok.text, typ: typ, init: init, pos: t.pos}, nil
}

func (p *parser) parseIf() (stmt, error) {
	kw := p.next() // if
	if _, err := p.expectOp("("); err != nil {
		return nil, err
	}
	cond, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expectOp(")"); err != nil {
		return nil, err
	}
	then, err := p.parseBlock()
	if err != nil {
		return nil, err
	}
	s := &ifStmt{cond: cond, then: then, pos: kw.pos}
	if p.acceptKeyword("else") {
		if p.isKeyword("if") {
			ei, err := p.parseIf()
			if err != nil {
				return nil, err
			}
			s.elseIf = ei.(*ifStmt)
		} else {
			eb, err := p.parseBlock()
			if err != nil {
				return nil, err
			}
			s.elseBlk = eb
		}
	}
	return s, nil
}

func (p *parser) parseExpr() (expr, error) { return p.parseOr() }

func (p *parser) parseOr() (expr, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.isOp("||") {
		op := p.next()
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = &binaryExpr{op: op.text, left: left, right: right, pos: op.pos}
	}
	return left, nil
}

func (p *parser) parseAnd() (expr, error) {
	left, err := p.parseEquality()
	if err != nil {
		return nil, err
	}
	for p.isOp("&&") {
		op := p.next()
		right, err := p.parseEquality()
		if err != nil {
			return nil, err
		}
		left = &binaryExpr{op: op.text, left: left, right: right, pos: op.pos}
	}
	return left, nil
}

func (p *parser) parseEquality() (expr, error) {
	left, err := p.parseComparison()
	if err != nil {
		return nil, err
	}
	for p.isOp("==") || p.isOp("!=") {
		op := p.next()
		right, err := p.parseComparison()
		if err != nil {
			return nil, err
		}
		left = &binaryExpr{op: op.text, left: left, right: right, pos: op.pos}
	}
	return left, nil
}

func (p *parser) parseComparison() (expr, error) {
	left, err := p.parseAdd()
	if err != nil {
		return nil, err
	}
	for p.isOp("<") || p.isOp("<=") || p.isOp(">") || p.isOp(">=") {
		op := p.next()
		right, err := p.parseAdd()
		if err != nil {
			return nil, err
		}
		left = &binaryExpr{op: op.text, left: left, right: right, pos: op.pos}
	}
	return left, nil
}

func (p *parser) parseAdd() (expr, error) {
	left, err := p.parseMul()
	if err != nil {
		return nil, err
	}
	for p.isOp("+") || p.isOp("-") {
		op := p.next()
		right, err := p.parseMul()
		if err != nil {
			return nil, err
		}
		left = &binaryExpr{op: op.text, left: left, right: right, pos: op.pos}
	}
	return left, nil
}

func (p *parser) parseMul() (expr, error) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	for p.isOp("*") || p.isOp("/") || p.isOp("%") {
		op := p.next()
		right, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		left = &binaryExpr{op: op.text, left: left, right: right, pos: op.pos}
	}
	return left, nil
}

func (p *parser) parseUnary() (expr, error) {
	if p.isOp("!") || p.isOp("-") || p.isOp("+") {
		op := p.next()
		x, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return &unaryExpr{op: op.text, x: x, pos: op.pos}, nil
	}
	return p.parsePostfix()
}

func (p *parser) parsePostfix() (expr, error) {
	e, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	for {
		switch {
		case p.isOp("("):
			open := p.next()
			var args []expr
			if !p.isOp(")") {
				for {
					a, err := p.parseExpr()
					if err != nil {
						return nil, err
					}
					args = append(args, a)
					if p.acceptOp(",") {
						if p.isOp(")") {
							break
						}
						continue
					}
					break
				}
			}
			if _, err := p.expectOp(")"); err != nil {
				return nil, err
			}
			e = &callExpr{callee: e, args: args, pos: open.pos}
		case p.isOp("["):
			open := p.next()
			idx, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			if _, err := p.expectOp("]"); err != nil {
				return nil, err
			}
			e = &indexExpr{x: e, index: idx, pos: open.pos}
		case p.isOp("."):
			dot := p.next()
			id, err := p.expectIdent()
			if err != nil {
				return nil, err
			}
			e = &fieldExpr{x: e, name: id.text, pos: dot.pos}
		default:
			return e, nil
		}
	}
}

func (p *parser) parsePrimary() (expr, error) {
	t := p.peek()
	switch t.kind {
	case tokInt:
		p.next()
		return &intLit{val: t.intVal, pos: t.pos}, nil
	case tokString:
		p.next()
		return &stringLit{val: t.text, pos: t.pos}, nil
	case tokIdent:
		switch t.text {
		case "true":
			p.next()
			return &boolLit{val: true, pos: t.pos}, nil
		case "false":
			p.next()
			return &boolLit{val: false, pos: t.pos}, nil
		case "null":
			p.next()
			return &nullLit{pos: t.pos}, nil
		case "if", "while", "let", "return", "break", "continue", "fn", "export", "import", "else":
			return nil, errAt(t.pos, "unexpected keyword %q in expression", t.text)
		}
		p.next()
		return &identExpr{name: t.text, pos: t.pos}, nil
	case tokOp:
		switch t.text {
		case "(":
			p.next()
			e, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			if _, err := p.expectOp(")"); err != nil {
				return nil, err
			}
			return e, nil
		case "[":
			p.next()
			lit := &listLit{pos: t.pos}
			if !p.isOp("]") {
				for {
					e, err := p.parseExpr()
					if err != nil {
						return nil, err
					}
					lit.elems = append(lit.elems, e)
					if p.acceptOp(",") {
						if p.isOp("]") {
							break
						}
						continue
					}
					break
				}
			}
			if _, err := p.expectOp("]"); err != nil {
				return nil, err
			}
			return lit, nil
		case "{":
			p.next()
			lit := &mapLit{pos: t.pos}
			if !p.isOp("}") {
				for {
					kt := p.peek()
					var key string
					switch kt.kind {
					case tokString:
						p.next()
						key = kt.text
					case tokIdent:
						p.next()
						key = kt.text
					default:
						return nil, errAt(kt.pos, "map key must be a string literal or identifier, got %q", tokDesc(kt))
					}
					if _, err := p.expectOp(":"); err != nil {
						return nil, err
					}
					v, err := p.parseExpr()
					if err != nil {
						return nil, err
					}
					lit.entries = append(lit.entries, mapEntry{key: key, value: v, pos: kt.pos})
					if p.acceptOp(",") {
						if p.isOp("}") {
							break
						}
						continue
					}
					break
				}
			}
			if _, err := p.expectOp("}"); err != nil {
				return nil, err
			}
			return lit, nil
		}
	}
	return nil, errAt(t.pos, "expected expression, got %q", tokDesc(t))
}
