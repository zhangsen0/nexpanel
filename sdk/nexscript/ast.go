package nexscript

// The AST is intentionally tiny. NexScript has no closures, structs, for
// loops, async/await or generics: functions, blocks, four statement kinds and
// a handful of expression forms are enough for panel plugins.

type program struct {
	imports []importDecl
	funcs   []*funcDecl
}

type importDecl struct {
	path string
	pos  Pos
}

type param struct {
	name string
	typ  string
	pos  Pos
}

type funcDecl struct {
	name     string
	pos      Pos
	exported bool
	params   []param
	retType  string
	body     *block
}

type block struct {
	stmts []stmt
	pos   Pos
}

type stmt interface{ stmtPos() Pos }

type letStmt struct {
	name string
	typ  string
	init expr
	pos  Pos
}

func (s *letStmt) stmtPos() Pos { return s.pos }

type assignStmt struct {
	target expr
	value  expr
	pos    Pos
}

func (s *assignStmt) stmtPos() Pos { return s.pos }

type returnStmt struct {
	value expr // may be nil
	pos   Pos
}

func (s *returnStmt) stmtPos() Pos { return s.pos }

type ifStmt struct {
	cond    expr
	then    *block
	elseBlk *block
	elseIf  *ifStmt
	pos     Pos
}

func (s *ifStmt) stmtPos() Pos { return s.pos }

type whileStmt struct {
	cond expr
	body *block
	pos  Pos
}

func (s *whileStmt) stmtPos() Pos { return s.pos }

type breakStmt struct{ pos Pos }

func (s *breakStmt) stmtPos() Pos { return s.pos }

type continueStmt struct{ pos Pos }

func (s *continueStmt) stmtPos() Pos { return s.pos }

type exprStmt struct {
	x   expr
	pos Pos
}

func (s *exprStmt) stmtPos() Pos { return s.pos }

type expr interface{ exprPos() Pos }

type intLit struct {
	val int64
	pos Pos
}

func (e *intLit) exprPos() Pos { return e.pos }

type stringLit struct {
	val string
	pos Pos
}

func (e *stringLit) exprPos() Pos { return e.pos }

type boolLit struct {
	val bool
	pos Pos
}

func (e *boolLit) exprPos() Pos { return e.pos }

type nullLit struct{ pos Pos }

func (e *nullLit) exprPos() Pos { return e.pos }

type identExpr struct {
	name string
	pos  Pos
}

func (e *identExpr) exprPos() Pos { return e.pos }

type binaryExpr struct {
	op    string
	left  expr
	right expr
	pos   Pos
}

func (e *binaryExpr) exprPos() Pos { return e.pos }

type unaryExpr struct {
	op  string
	x   expr
	pos Pos
}

func (e *unaryExpr) exprPos() Pos { return e.pos }

type callExpr struct {
	callee expr
	args   []expr
	pos    Pos
}

func (e *callExpr) exprPos() Pos { return e.pos }

type indexExpr struct {
	x     expr
	index expr
	pos   Pos
}

func (e *indexExpr) exprPos() Pos { return e.pos }

type fieldExpr struct {
	x    expr
	name string
	pos  Pos
}

func (e *fieldExpr) exprPos() Pos { return e.pos }

type listLit struct {
	elems []expr
	pos   Pos
}

func (e *listLit) exprPos() Pos { return e.pos }

type mapEntry struct {
	key   string
	value expr
	pos   Pos
}

type mapLit struct {
	entries []mapEntry
	pos     Pos
}

func (e *mapLit) exprPos() Pos { return e.pos }
