package core

import "strings"

// auditRedactedKeys lists argument keys whose values are never written to the
// audit log. Matching is case-insensitive and applies at every nesting level.
var auditRedactedKeys = map[string]bool{
	"password":          true,
	"private_key":       true,
	"passphrase":        true,
	"token":             true,
	"secret":            true,
	"authorization":     true,
	"cookie":            true,
	"data":              true,
	"content":           true,
	"data_base64":       true,
	"body":              true,
	"sql":               true,
	"query":             true,
	"dsn":               true,
	"connection_string": true,
}

// redactAuditArgs returns a copy of args with sensitive keys replaced by
// "[REDACTED]", descending recursively into nested maps and lists.
func redactAuditArgs(args map[string]any) map[string]any {
	if args == nil {
		return nil
	}
	out := make(map[string]any, len(args))
	for k, v := range args {
		if auditRedactedKeys[strings.ToLower(k)] {
			out[k] = "[REDACTED]"
			continue
		}
		out[k] = redactAuditValue(v)
	}
	return out
}

func redactAuditValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return redactAuditArgs(t)
	case map[string]string:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if auditRedactedKeys[strings.ToLower(k)] {
				out[k] = "[REDACTED]"
				continue
			}
			out[k] = val
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = redactAuditValue(t[i])
		}
		return out
	case []map[string]any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = redactAuditArgs(t[i])
		}
		return out
	case []string:
		return append([]string(nil), t...)
	default:
		return v
	}
}
