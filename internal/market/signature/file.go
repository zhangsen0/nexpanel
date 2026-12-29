package signature

import (
	"crypto/ed25519"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ReadSig reads a base64 signature file and returns the decoded Ed25519
// signature bytes. The file must contain standard padded base64; trailing
// whitespace/newlines are ignored.
func ReadSig(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, MaxSignatureFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxSignatureFileBytes {
		return nil, fmt.Errorf("signature file %s exceeds %d bytes", filepath.Base(path), MaxSignatureFileBytes)
	}
	return DecodeSignature(string(raw))
}

// WriteSig writes sig as standard padded base64 followed by a newline using
// a temporary file, fsync and atomic rename. The containing directory must
// already exist. Existing files are replaced atomically.
func WriteSig(path string, sig []byte) error {
	if len(sig) != ed25519.SignatureSize {
		return fmt.Errorf("signature: must be 64 bytes, got %d", len(sig))
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".sig-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		tmp.Close()
		os.Remove(tmpName)
	}
	content := EncodeSignature(sig) + "\n"
	if _, err := tmp.WriteString(content); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, 0644); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return syncDir(dir)
}

// ParseSigFile parses signature file contents (as returned by ReadSig on the
// raw bytes) without touching the filesystem.
func ParseSigFile(content []byte) ([]byte, error) {
	return DecodeSignature(strings.TrimSpace(string(content)))
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		// Directory fsync is not supported on every platform (notably
		// Windows); the rename itself is still atomic there.
		if strings.Contains(strings.ToLower(err.Error()), "invalid argument") {
			return nil
		}
		return err
	}
	return nil
}
