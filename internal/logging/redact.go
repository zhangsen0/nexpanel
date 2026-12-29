package logging

import (
	"encoding/json"
	"reflect"
	"strings"
)

// sensitiveKeyParts are case-insensitive substrings that mark a key as
// sensitive. Matching is intentionally broad: over-redaction is safer than
// leaking credentials into logs.
var sensitiveKeyParts = []string{
	"password", "passwd", "secret", "token", "authorization",
	"cookie", "api_key", "api-key", "apikey", "private_key",
	"privatekey", "credential", "session_id", "sessionid",
}

// IsSensitiveKey reports whether a field name should be redacted.
func IsSensitiveKey(key string) bool {
	k := strings.ToLower(key)
	for _, part := range sensitiveKeyParts {
		if strings.Contains(k, part) {
			return true
		}
	}
	return false
}

// RedactedValue is the replacement written for sensitive values.
const RedactedValue = "[REDACTED]"

// RedactAny returns a copy of v with values under sensitive keys replaced by
// "[REDACTED]". Maps, slices, arrays, pointers and JSON objects are walked
// recursively.
func RedactAny(v any) any {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case json.RawMessage:
		var parsed any
		if err := json.Unmarshal(x, &parsed); err != nil {
			return v
		}
		return redactReflect(reflect.ValueOf(parsed))
	}
	return redactReflect(reflect.ValueOf(v))
}

// Redact rewrites key/value pairs (the variadic form used by loggers) and
// redacts any nested structured values. Sensitive keys keep their name but
// their value becomes "[REDACTED]".
func Redact(args ...any) []any {
	out := make([]any, 0, len(args))
	for i := 0; i < len(args); i++ {
		if key, ok := args[i].(string); ok {
			if i+1 < len(args) {
				out = append(out, key)
				if IsSensitiveKey(key) {
					out = append(out, RedactedValue)
				} else {
					out = append(out, RedactAny(args[i+1]))
				}
				i++
				continue
			}
			out = append(out, key)
			continue
		}
		out = append(out, RedactAny(args[i]))
	}
	return out
}

func redactReflect(v reflect.Value) any {
	if !v.IsValid() {
		return nil
	}
	switch v.Kind() {
	case reflect.Interface, reflect.Pointer:
		if v.IsNil() {
			return nil
		}
		return redactReflect(v.Elem())
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String {
			if v.CanInterface() {
				return v.Interface()
			}
			return nil
		}
		if v.IsNil() {
			return nil
		}
		out := make(map[string]any, v.Len())
		iter := v.MapRange()
		for iter.Next() {
			key := iter.Key().String()
			if IsSensitiveKey(key) {
				out[key] = RedactedValue
				continue
			}
			out[key] = redactReflect(iter.Value())
		}
		return out
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			if v.CanInterface() {
				return v.Interface()
			}
			return nil
		}
		out := make([]any, v.Len())
		for i := 0; i < v.Len(); i++ {
			out[i] = redactReflect(v.Index(i))
		}
		return out
	case reflect.Struct:
		// Structs such as time.Time are left intact; callers should log maps
		// or pass already-redacted structures.
		if v.CanInterface() {
			return v.Interface()
		}
		return nil
	default:
		if v.CanInterface() {
			return v.Interface()
		}
		return nil
	}
}
