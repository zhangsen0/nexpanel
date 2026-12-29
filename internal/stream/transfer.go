package stream

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

const transferURLPrefix = "/api/v1/transfers/"

// transferToken is the signed payload embedded in a transfer URL. It is
// base64url(JSON) followed by "." and base64url(HMAC-SHA256). The HMAC key is
// a process-random secret, so tokens never outlive the process.
type transferToken struct {
	Direction string `json:"dir"`
	Path      string `json:"path"`
	Plugin    string `json:"plugin"`
	User      string `json:"user"`
	ExpiresAt int64  `json:"exp"` // unix nanoseconds
	MaxBytes  int64  `json:"max_bytes,omitempty"`
	Mode      int64  `json:"mode,omitempty"`
	Overwrite bool   `json:"overwrite,omitempty"`
	Nonce     string `json:"nonce"`
}

func (s *Service) invokeTransfer(ctx context.Context, operation string, args map[string]any, plugin, user string) (any, *errs.Error) {
	switch operation {
	case "create_download":
		return s.createDownload(ctx, args, plugin, user)
	case "create_upload":
		return s.createUpload(ctx, args, plugin, user)
	default:
		return nil, errs.Invalid("unknown filesystem.transfer operation")
	}
}

func (s *Service) createDownload(ctx context.Context, args map[string]any, plugin, user string) (any, *errs.Error) {
	rawPath, e := requiredString(args, "path")
	if e != nil {
		return nil, e
	}
	clean, e := s.authorizePath(plugin, rawPath, false)
	if e != nil {
		return nil, e
	}
	st, e := s.statPath(ctx, clean)
	if e != nil {
		return nil, e
	}
	if st.IsSymlink {
		return nil, errs.New(errs.PermissionDenied, "symbolic links are not supported")
	}
	if st.IsDir {
		return nil, errs.Invalid("path is not a regular file")
	}
	if e := s.ensureRegularFile(ctx, clean); e != nil {
		return nil, e
	}
	exp, e := s.resolveExpiry(args)
	if e != nil {
		return nil, e
	}
	token, e := s.signTransfer(transferToken{
		Direction: "download",
		Path:      clean,
		Plugin:    plugin,
		User:      user,
		ExpiresAt: exp.UnixNano(),
	})
	if e != nil {
		return nil, e
	}
	return map[string]any{
		"ok":         true,
		"url":        transferURLPrefix + token,
		"token":      token,
		"expires_at": exp.UTC().Format(time.RFC3339Nano),
		"method":     "GET",
	}, nil
}

func (s *Service) createUpload(ctx context.Context, args map[string]any, plugin, user string) (any, *errs.Error) {
	rawPath, e := requiredString(args, "path")
	if e != nil {
		return nil, e
	}
	clean, e := s.authorizePath(plugin, rawPath, true)
	if e != nil {
		return nil, e
	}
	if clean == "/" {
		return nil, errs.Invalid("cannot upload to the filesystem root")
	}
	overwrite, e := boolArg(args, "overwrite", false)
	if e != nil {
		return nil, e
	}
	mode, e := modeArg(args, "mode", 0o644)
	if e != nil {
		return nil, e
	}
	maxBytes := s.opts.MaxTransferBytes
	if raw, ok := args["max_bytes"]; ok && raw != nil {
		v, e := int64Arg(args, "max_bytes", maxBytes)
		if e != nil {
			return nil, e
		}
		if v <= 0 {
			return nil, errs.Invalid("max_bytes must be positive")
		}
		if v > s.opts.MaxTransferBytes {
			// Per-call requests are capped by the configured limit rather
			// than allowing a token to exceed it.
			v = s.opts.MaxTransferBytes
		}
		maxBytes = v
	}
	exp, e := s.resolveExpiry(args)
	if e != nil {
		return nil, e
	}
	token, e := s.signTransfer(transferToken{
		Direction: "upload",
		Path:      clean,
		Plugin:    plugin,
		User:      user,
		ExpiresAt: exp.UnixNano(),
		MaxBytes:  maxBytes,
		Mode:      int64(mode.Perm()),
		Overwrite: overwrite,
	})
	if e != nil {
		return nil, e
	}
	return map[string]any{
		"ok":         true,
		"url":        transferURLPrefix + token,
		"token":      token,
		"expires_at": exp.UTC().Format(time.RFC3339Nano),
		"method":     "PUT",
	}, nil
}

func (s *Service) resolveExpiry(args map[string]any) (time.Time, *errs.Error) {
	now := s.nowTime()
	raw, ok := args["expires_in_seconds"]
	if !ok || raw == nil {
		return now.Add(s.opts.TransferTTL), nil
	}
	v, e := int64Arg(args, "expires_in_seconds", int64(s.opts.TransferTTL/time.Second))
	if e != nil {
		return time.Time{}, e
	}
	if v <= 0 {
		return time.Time{}, errs.Invalid("expires_in_seconds must be positive")
	}
	maxSeconds := int64(s.opts.TransferTTL / time.Second)
	if maxSeconds < 1 {
		maxSeconds = 1
	}
	d := s.opts.TransferTTL
	if v <= maxSeconds {
		d = time.Duration(v) * time.Second
		if d > s.opts.TransferTTL {
			d = s.opts.TransferTTL
		}
	}
	return now.Add(d), nil
}

func (s *Service) signTransfer(t transferToken) (string, *errs.Error) {
	nonce, e := newRandomID()
	if e != nil {
		return "", errs.New(errs.Internal, "could not create transfer token")
	}
	t.Nonce = nonce
	raw, err := json.Marshal(t)
	if err != nil {
		return "", errs.New(errs.Internal, "could not create transfer token")
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, s.secret[:])
	_, _ = mac.Write([]byte(payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payload + "." + sig, nil
}

// verifyTransfer checks the HMAC in constant time before decoding the
// payload. Invalid, tampered and malformed tokens return NOT_FOUND; a valid
// signature with an elapsed expiry returns PERMISSION_DENIED. Both messages
// are intentionally identical and never include the token.
func (s *Service) verifyTransfer(token string) (*transferToken, *errs.Error) {
	invalid := errs.New(errs.NotFound, "transfer is not available")
	if token == "" || len(token) > maxTokenLength {
		return nil, invalid
	}
	dot := strings.IndexByte(token, '.')
	if dot <= 0 || dot >= len(token)-1 || strings.IndexByte(token[dot+1:], '.') >= 0 {
		return nil, invalid
	}
	payload, sigText := token[:dot], token[dot+1:]
	mac := hmac.New(sha256.New, s.secret[:])
	_, _ = mac.Write([]byte(payload))
	// Compare the encoded signature text, not decoded bytes: base64url has
	// unused trailing bits, so decoding would let a tampered final character
	// map to the same signature bytes. hmac.Equal is constant-time.
	expectedSig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(sigText), []byte(expectedSig)) {
		return nil, invalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return nil, invalid
	}
	var t transferToken
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, invalid
	}
	if (t.Direction != "download" && t.Direction != "upload") || t.Path == "" ||
		!strings.HasPrefix(t.Path, "/") || t.Nonce == "" || t.ExpiresAt == 0 {
		return nil, invalid
	}
	if s.nowTime().UnixNano() >= t.ExpiresAt {
		return nil, errs.New(errs.PermissionDenied, "transfer is not available")
	}
	return &t, nil
}

// consumeUploadNonce marks an upload token as used. The map is pruned against
// each token's expiry, so memory stays bounded by the number of upload tokens
// issued during the transfer TTL.
func (s *Service) consumeUploadNonce(nonce string, expiresAt int64) bool {
	now := s.nowTime().UnixNano()
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, exp := range s.usedUploads {
		if exp <= now {
			delete(s.usedUploads, k)
		}
	}
	if _, used := s.usedUploads[nonce]; used {
		return false
	}
	s.usedUploads[nonce] = expiresAt
	return true
}

// transferMode returns the permission bits stored in an upload token.
func transferMode(mode int64) os.FileMode {
	m := os.FileMode(mode).Perm()
	if m == 0 {
		return 0o644
	}
	return m
}
