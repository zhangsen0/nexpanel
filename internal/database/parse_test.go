package database

import "testing"

func TestUnescapeMySQL(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"plain", "plain", "plain"},
		{"tab", `a\tb`, "a\tb"},
		{"newline", `a\nb`, "a\nb"},
		{"carriage return", `a\rb`, "a\rb"},
		{"backslash", `a\\b`, `a\b`},
		{"nul", `a\0b`, "a\x00b"},
		{"unknown escape preserved", `a\zb`, `a\zb`},
		{"trailing backslash", `a\`, `a\`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := unescapeMySQL(tc.in); got != tc.want {
				t.Fatalf("unescapeMySQL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestParseMySQLOutput(t *testing.T) {
	res := parseMySQLOutput([]byte("a\tb\n1\tx\\ty\n2\tline1\\nline2\n"), false, true)
	if len(res.columns) != 2 || res.columns[0] != "a" || res.columns[1] != "b" {
		t.Fatalf("columns = %#v", res.columns)
	}
	if len(res.rows) != 2 {
		t.Fatalf("rows = %#v", res.rows)
	}
	if res.rows[0][1] != "x\ty" || res.rows[1][1] != "line1\nline2" {
		t.Fatalf("rows = %#v", res.rows)
	}
	if res.truncated {
		t.Fatalf("unexpected truncation")
	}
}

func TestParseMySQLOutputNoHeader(t *testing.T) {
	res := parseMySQLOutput([]byte("one\ntwo\n"), false, false)
	if len(res.columns) != 0 {
		t.Fatalf("columns = %#v", res.columns)
	}
	if len(res.rows) != 2 || res.rows[0][0] != "one" || res.rows[1][0] != "two" {
		t.Fatalf("rows = %#v", res.rows)
	}
}

func TestParseMySQLOutputEmpty(t *testing.T) {
	res := parseMySQLOutput(nil, false, true)
	if len(res.columns) != 0 || len(res.rows) != 0 || res.truncated {
		t.Fatalf("result = %#v", res)
	}
	if res.columns == nil || res.rows == nil {
		t.Fatalf("empty slices must be non-nil")
	}
}

func TestParseCSVOutputQuoting(t *testing.T) {
	data := "a,b\n\"x,y\",\"line1\nline2\"\n\"he said \"\"hi\"\"\",z\n"
	res, e := parseCSVOutput([]byte(data), false, true)
	if e != nil {
		t.Fatalf("unexpected error: %v", e)
	}
	if len(res.columns) != 2 || res.columns[0] != "a" || res.columns[1] != "b" {
		t.Fatalf("columns = %#v", res.columns)
	}
	if len(res.rows) != 2 {
		t.Fatalf("rows = %#v", res.rows)
	}
	if res.rows[0][0] != "x,y" || res.rows[0][1] != "line1\nline2" {
		t.Fatalf("row 0 = %#v", res.rows[0])
	}
	if res.rows[1][0] != `he said "hi"` || res.rows[1][1] != "z" {
		t.Fatalf("row 1 = %#v", res.rows[1])
	}
}

func TestParseCSVOutputMalformed(t *testing.T) {
	_, e := parseCSVOutput([]byte("a,b\n\"unterminated\n"), false, true)
	if e == nil {
		t.Fatal("expected malformed output error")
	}
	if e.Code != "OS_OPERATION_FAILED" {
		t.Fatalf("code = %q", e.Code)
	}
}
