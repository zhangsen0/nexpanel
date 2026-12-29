package core

import (
	"testing"
)

func TestRedactAuditArgsNested(t *testing.T) {
	original := map[string]any{
		"password":      "top-secret",
		"sql":           "SELECT * FROM users",
		"query":         "select 1",
		"body":          "raw body",
		"content":       "file content",
		"data":          "raw data",
		"data_base64":   "aGVsbG8=",
		"secret":        "s",
		"authorization": "Bearer abc",
		"cookie":        "np_session=abc",
		"token":         "tok",
		"keep":          "visible",
		"change": map[string]any{
			"username": "bob",
			"password": "nested-password",
			"list": []any{
				map[string]any{"token": "nested-token", "data_base64": "abc", "keep": "inner"},
				"plain-string",
			},
		},
		"connection": map[string]any{
			"host":              "db.local",
			"password":          "db-password",
			"dsn":               "mysql://user:pass@db/local",
			"connection_string": "server=db;uid=sa;pwd=pass",
		},
		"headers": map[string]string{
			"Authorization": "Bearer xyz",
			"Content-Type":  "application/json",
		},
		"items": []map[string]any{
			{"secret": "s1", "name": "n1"},
		},
	}

	out := redactAuditArgs(original)

	// The input must not be mutated in place.
	if original["password"] != "top-secret" {
		t.Fatal("redaction mutated the top-level input")
	}
	if original["change"].(map[string]any)["password"] != "nested-password" {
		t.Fatal("redaction mutated the nested input")
	}

	for _, key := range []string{
		"password", "sql", "query", "body", "content", "data", "data_base64",
		"secret", "authorization", "cookie", "token",
	} {
		if out[key] != "[REDACTED]" {
			t.Errorf("top-level %s = %#v, want [REDACTED]", key, out[key])
		}
	}
	if out["keep"] != "visible" {
		t.Errorf("non-sensitive key changed: %#v", out["keep"])
	}

	change, ok := out["change"].(map[string]any)
	if !ok {
		t.Fatalf("change = %#v, want map", out["change"])
	}
	if change["username"] != "bob" {
		t.Errorf("change.username = %#v, want bob", change["username"])
	}
	if change["password"] != "[REDACTED]" {
		t.Errorf("nested change.password = %#v, want [REDACTED]", change["password"])
	}
	list, ok := change["list"].([]any)
	if !ok || len(list) != 2 {
		t.Fatalf("change.list = %#v, want 2 items", change["list"])
	}
	inner, ok := list[0].(map[string]any)
	if !ok {
		t.Fatalf("change.list[0] = %#v, want map", list[0])
	}
	if inner["token"] != "[REDACTED]" || inner["data_base64"] != "[REDACTED]" {
		t.Errorf("nested list map not redacted: %#v", inner)
	}
	if inner["keep"] != "inner" || list[1] != "plain-string" {
		t.Errorf("non-sensitive list values changed: %#v", list)
	}

	conn, ok := out["connection"].(map[string]any)
	if !ok {
		t.Fatalf("connection = %#v, want map", out["connection"])
	}
	if conn["password"] != "[REDACTED]" || conn["dsn"] != "[REDACTED]" || conn["connection_string"] != "[REDACTED]" {
		t.Errorf("connection credentials not redacted: %#v", conn)
	}
	if conn["host"] != "db.local" {
		t.Errorf("connection.host = %#v, want db.local", conn["host"])
	}

	headers, ok := out["headers"].(map[string]any)
	if !ok {
		t.Fatalf("headers = %#v, want map", out["headers"])
	}
	if headers["Authorization"] != "[REDACTED]" {
		t.Errorf("headers.Authorization = %#v, want [REDACTED]", headers["Authorization"])
	}
	if headers["Content-Type"] != "application/json" {
		t.Errorf("headers.Content-Type = %#v, want application/json", headers["Content-Type"])
	}

	items, ok := out["items"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("items = %#v, want 1 item", out["items"])
	}
	item, ok := items[0].(map[string]any)
	if !ok || item["secret"] != "[REDACTED]" || item["name"] != "n1" {
		t.Errorf("items[0] not redacted correctly: %#v", items[0])
	}
}
