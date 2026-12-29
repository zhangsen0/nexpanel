# market/signature

Canonical JSON encoding and Ed25519 signatures shared by the plugin market and
the core updater.

## Canonical JSON

`CanonicalJSON(v)` accepts `[]byte`/`json.RawMessage` (raw JSON) or any value
accepted by `encoding/json`. Rules (docs/interfaces.md section 8):

- object keys sorted recursively (byte-wise ascending, as emitted by
  `encoding/json` when encoding maps);
- no insignificant whitespace;
- HTML characters (`<`, `>`, `&`) left intact (`SetEscapeHTML(false)`);
- numbers preserve their JSON lexical form (`json.Number`), and trailing
  data or invalid JSON is rejected.

Sign and verify operate on raw bytes supplied by the caller; structured data
should be signed over `CanonicalJSON(v)` and verified against the same bytes.

## API

- `CanonicalJSON(v any) ([]byte, error)`
- `Sign(canonical []byte, priv ed25519.PrivateKey) []byte`
- `Verify(canonical, sig []byte, pub ed25519.PublicKey) bool`
- `GenKeyPair() (ed25519.PublicKey, ed25519.PrivateKey)`
- Base64 (standard, padded): `EncodeSignature`, `DecodeSignature`,
  `PublicKeyBase64`, `ParsePublicKey`
- Key id: `KeyID(pub)` = lowercase hex SHA-256 of the raw public key
- Files: `ReadSig(path) ([]byte, error)` decodes a base64 `.sig` file;
  `WriteSig(path, sig)` writes base64 + newline via temp file, fsync and
  rename. `ParseSigFile(content)` parses in-memory content.

A malformed key/signature length simply fails verification. `ReadSig` bounds
file size to 16 KiB.

## Tests

`go test ./internal/market/signature/` covers key order independence, nested
objects, unicode/HTML preservation, number preservation, malformed input,
verification failures, base64/key-id round trips and signature file IO.
