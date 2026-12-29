package signature

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCanonicalJSONFieldOrderIndependent(t *testing.T) {
	a := []byte(`{"b":1,"a":{"z":true,"y":null,"x":[1,2,{"q":"v","p":"w"}]}}`)
	b := []byte("{ \"a\" : { \"x\": [1, 2, {\"p\":\"w\",\"q\":\"v\"}], \"y\": null, \"z\": true }, \"b\" : 1 }")
	ca, err := CanonicalJSON(a)
	if err != nil {
		t.Fatalf("canonical a: %v", err)
	}
	cb, err := CanonicalJSON(b)
	if err != nil {
		t.Fatalf("canonical b: %v", err)
	}
	if string(ca) != string(cb) {
		t.Fatalf("canonical mismatch:\n%s\n%s", ca, cb)
	}
	want := `{"a":{"x":[1,2,{"p":"w","q":"v"}],"y":null,"z":true},"b":1}`
	if string(ca) != want {
		t.Fatalf("canonical = %s, want %s", ca, want)
	}
}

func TestCanonicalJSONStructAndMap(t *testing.T) {
	type inner struct {
		Z int    `json:"z"`
		A string `json:"a"`
	}
	v := map[string]any{
		"beta":  inner{Z: 2, A: "x"},
		"alpha": []any{true, nil, 3.5},
	}
	got, err := CanonicalJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"alpha":[true,null,3.5],"beta":{"a":"x","z":2}}`
	if string(got) != want {
		t.Fatalf("got %s want %s", got, want)
	}
}

func TestCanonicalJSONUnicodeAndHTML(t *testing.T) {
	v := map[string]any{
		"中文":    "值",
		"html":  "<tag a='b'>&</tag>",
		"emoji": "🚀",
		"line":  "a\nb\tc",
	}
	got, err := CanonicalJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	// HTML characters must be left intact; unicode must be raw UTF-8.
	if strings.Contains(string(got), `\u003c`) || strings.Contains(string(got), `\u0026`) {
		t.Fatalf("HTML characters escaped: %s", got)
	}
	if !strings.Contains(string(got), "<tag a='b'>&</tag>") {
		t.Fatalf("HTML string altered: %s", got)
	}
	if !strings.Contains(string(got), `"中文":"值"`) || !strings.Contains(string(got), `"emoji":"🚀"`) {
		t.Fatalf("unicode not preserved: %s", got)
	}
	if !json.Valid(got) {
		t.Fatalf("canonical output is not valid JSON: %s", got)
	}
	// Deterministic across calls.
	again, err := CanonicalJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, again) {
		t.Fatalf("canonical output not deterministic")
	}
}

func TestCanonicalJSONNumbers(t *testing.T) {
	raw := []byte(`{"int":1,"exp":1e10,"frac":0.1,"big":123456789012345678901234567890,"negzero":-0}`)
	got, err := CanonicalJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	// Numbers are preserved lexically, not rounded through float64.
	want := `{"big":123456789012345678901234567890,"exp":1e10,"frac":0.1,"int":1,"negzero":-0}`
	if string(got) != want {
		t.Fatalf("got %s want %s", got, want)
	}
	// json.Number inputs survive as-is.
	got2, err := CanonicalJSON(map[string]any{"n": json.Number("42.50")})
	if err != nil {
		t.Fatal(err)
	}
	if string(got2) != `{"n":42.50}` {
		t.Fatalf("json.Number altered: %s", got2)
	}
}

func TestCanonicalJSONErrors(t *testing.T) {
	if _, err := CanonicalJSON(json.RawMessage(`{"a":`)); err == nil {
		t.Fatal("expected error for truncated JSON")
	}
	if _, err := CanonicalJSON(json.RawMessage(`{"a":1}{"b":2}`)); err == nil {
		t.Fatal("expected error for trailing data")
	}
	if _, err := CanonicalJSON(struct {
		C chan int `json:"c"`
	}{}); err == nil {
		t.Fatal("expected error for unsupported type")
	}
	if _, err := CanonicalJSON(json.RawMessage("   ")); err == nil {
		t.Fatal("expected error for empty input")
	}
}

func TestSignVerify(t *testing.T) {
	pub, priv := GenKeyPair()
	canonical := []byte(`{"id":"web.nginx-manager","version":"1.2.0"}`)
	sig := Sign(canonical, priv)
	if len(sig) != ed25519.SignatureSize {
		t.Fatalf("signature length = %d", len(sig))
	}
	if !Verify(canonical, sig, pub) {
		t.Fatal("valid signature rejected")
	}
	if Verify([]byte(`{"id":"web.nginx-manager","version":"1.2.1"}`), sig, pub) {
		t.Fatal("tampered message accepted")
	}
	otherPub, _ := GenKeyPair()
	if Verify(canonical, sig, otherPub) {
		t.Fatal("signature accepted under wrong key")
	}
	badSig := append([]byte(nil), sig...)
	badSig[0] ^= 0xff
	if Verify(canonical, badSig, pub) {
		t.Fatal("corrupted signature accepted")
	}
	if Verify(canonical, sig[:10], pub) {
		t.Fatal("short signature accepted")
	}
	if Verify(canonical, sig, pub[:10]) {
		t.Fatal("short public key accepted")
	}
	if Sign(canonical, ed25519.PrivateKey{1, 2, 3}) != nil {
		t.Fatal("bad private key should yield nil")
	}
}

func TestSignCanonicalJSONEndToEnd(t *testing.T) {
	pub, priv := GenKeyPair()
	docA := []byte(`{"z":1,"a":{"y":2,"x":3}}`)
	docB := []byte("{\n  \"a\": {\"x\": 3, \"y\": 2},\n  \"z\": 1\n}")
	ca, err := CanonicalJSON(docA)
	if err != nil {
		t.Fatal(err)
	}
	sig := Sign(ca, priv)
	cb, err := CanonicalJSON(docB)
	if err != nil {
		t.Fatal(err)
	}
	if !Verify(cb, sig, pub) {
		t.Fatal("same logical document with different field order failed verification")
	}
}

func TestKeyIDAndBase64RoundTrip(t *testing.T) {
	pub, priv := GenKeyPair()
	id := KeyID(pub)
	if len(id) != 64 || strings.ToLower(id) != id {
		t.Fatalf("unexpected key id %q", id)
	}
	if id != KeyID(pub) {
		t.Fatal("key id not stable")
	}
	b64 := PublicKeyBase64(pub)
	parsed, err := ParsePublicKey(b64)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(parsed, pub) {
		t.Fatal("public key round trip mismatch")
	}
	if _, err := ParsePublicKey("not base64!!"); err == nil {
		t.Fatal("expected invalid base64 error")
	}
	if _, err := ParsePublicKey("AAAA"); err == nil {
		t.Fatal("expected wrong public key length error")
	}
	sig := Sign([]byte("x"), priv)
	enc := EncodeSignature(sig)
	dec, err := DecodeSignature(enc + "\n")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(dec, sig) {
		t.Fatal("signature round trip mismatch")
	}
	if EncodeSignature([]byte("short")) != "" {
		t.Fatal("expected empty encoding for invalid signature length")
	}
	if _, err := DecodeSignature("@@@@"); err == nil {
		t.Fatal("expected invalid base64 error")
	}
}

func TestReadWriteSig(t *testing.T) {
	pub, priv := GenKeyPair()
	_ = pub
	dir := t.TempDir()
	path := filepath.Join(dir, "index.json.sig")
	sig := Sign([]byte("canonical"), priv)
	if err := WriteSig(path, sig); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(raw), "\n") {
		t.Fatalf("signature file should end with newline: %q", raw)
	}
	got, err := ReadSig(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, sig) {
		t.Fatal("ReadSig returned different signature")
	}
	if err := WriteSig(path, []byte("bad")); err == nil {
		t.Fatal("expected error for short signature")
	}
	badPath := filepath.Join(dir, "bad.sig")
	if err := os.WriteFile(badPath, []byte("!!!notbase64"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSig(badPath); err == nil {
		t.Fatal("expected error for invalid signature file")
	}
	if _, err := ReadSig(filepath.Join(dir, "missing.sig")); err == nil {
		t.Fatal("expected error for missing file")
	}
	if parsed, err := ParseSigFile(raw); err != nil || !bytes.Equal(parsed, sig) {
		t.Fatalf("ParseSigFile: %v", err)
	}
}
