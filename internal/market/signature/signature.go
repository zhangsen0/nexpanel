// Package signature implements the canonical JSON encoding and Ed25519
// signature rules shared by the plugin market and the core updater.
//
// Canonical JSON rules (docs/interfaces.md section 8):
//
//   - UTF-8 JSON with object keys sorted recursively (byte-wise ascending).
//   - No insignificant whitespace.
//   - HTML characters are left intact (no \u003c, \u003e or \u0026 escaping).
//   - Numbers keep their JSON lexical representation (json.Number); a value
//     that is marshalled from Go produces the encoding/json representation.
//
// Sign and Verify operate on the exact bytes supplied by the caller. Callers
// signing structured data should sign CanonicalJSON(v) and verify against the
// same canonical bytes.
package signature

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// MaxSignatureFileBytes bounds the size of a base64 signature file we are
// willing to read. An Ed25519 signature is 64 bytes (88 base64 characters).
const MaxSignatureFileBytes = 16 * 1024

// CanonicalJSON returns the canonical JSON encoding of v.
//
// v may be raw JSON bytes ([]byte or json.RawMessage, used verbatim before
// normalization), any value accepted by encoding/json, or an already-decoded
// JSON tree containing json.Number values. Maps are emitted with recursively
// sorted keys, string contents are preserved as UTF-8 (HTML characters
// included) and no insignificant whitespace is produced.
func CanonicalJSON(v any) ([]byte, error) {
	var raw []byte
	switch x := v.(type) {
	case []byte:
		raw = x
	case json.RawMessage:
		raw = x
	case *json.RawMessage:
		if x != nil {
			raw = *x
		}
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("canonical json: %w", err)
		}
		raw = b
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, fmt.Errorf("canonical json: empty input")
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var decoded any
	if err := dec.Decode(&decoded); err != nil {
		return nil, fmt.Errorf("canonical json: %w", err)
	}
	// Reject trailing garbage after the first JSON value.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("canonical json: multiple JSON values")
		}
		return nil, fmt.Errorf("canonical json: trailing data: %w", err)
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(decoded); err != nil {
		return nil, fmt.Errorf("canonical json: %w", err)
	}
	// Encoder appends exactly one newline; canonical form has none.
	out := buf.Bytes()
	out = bytes.TrimSuffix(out, []byte("\n"))
	return out, nil
}

// Sign signs the supplied canonical bytes with an Ed25519 private key. It
// returns nil when the key is not a valid Ed25519 private key.
func Sign(canonical []byte, priv ed25519.PrivateKey) []byte {
	if len(priv) != ed25519.PrivateKeySize {
		return nil
	}
	return ed25519.Sign(priv, canonical)
}

// Verify reports whether sig is a valid Ed25519 signature over canonical by
// pub. Invalid key or signature lengths simply return false.
func Verify(canonical, sig []byte, pub ed25519.PublicKey) bool {
	if len(pub) != ed25519.PublicKeySize || len(sig) != ed25519.SignatureSize {
		return false
	}
	return ed25519.Verify(pub, canonical, sig)
}

// GenKeyPair generates a fresh Ed25519 key pair.
func GenKeyPair() (ed25519.PublicKey, ed25519.PrivateKey) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		// crypto/rand failure is unrecoverable for key generation.
		panic("signature: generate key: " + err.Error())
	}
	return pub, priv
}

// KeyID derives a stable identifier from a public key: the lowercase hex
// SHA-256 digest of the raw public key. Configured key ids (for example
// "official-2026") are labels chosen by the operator, not derived this way;
// KeyID is provided for pinning a raw public key.
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:])
}

// PublicKeyBase64 returns the standard padded base64 encoding of pub.
func PublicKeyBase64(pub ed25519.PublicKey) string {
	return base64.StdEncoding.EncodeToString(pub)
}

// ParsePublicKey decodes a standard padded base64 Ed25519 public key.
func ParsePublicKey(b64 string) (ed25519.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		return nil, fmt.Errorf("public key: invalid base64: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("public key: must be %d bytes, got %d", ed25519.PublicKeySize, len(raw))
	}
	return ed25519.PublicKey(raw), nil
}

// EncodeSignature returns the standard padded base64 encoding of sig. It
// returns an empty string when sig does not have a valid signature length.
func EncodeSignature(sig []byte) string {
	if len(sig) != ed25519.SignatureSize {
		return ""
	}
	return base64.StdEncoding.EncodeToString(sig)
}

// DecodeSignature decodes a standard padded base64 signature, tolerating
// surrounding whitespace and a trailing newline.
func DecodeSignature(s string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return nil, fmt.Errorf("signature: invalid base64: %w", err)
	}
	if len(raw) != ed25519.SignatureSize {
		return nil, fmt.Errorf("signature: must be %d bytes, got %d", ed25519.SignatureSize, len(raw))
	}
	return raw, nil
}
