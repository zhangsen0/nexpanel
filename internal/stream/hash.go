package stream

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"hash"
	"io"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

func (s *Service) invokeHash(ctx context.Context, operation string, args map[string]any, plugin string) (any, *errs.Error) {
	if operation != "hash" {
		return nil, errs.Invalid("unknown filesystem.hash operation")
	}
	rawPath, e := requiredString(args, "path")
	if e != nil {
		return nil, e
	}
	algorithm, e := optionalString(args, "algorithm", "sha256")
	if e != nil {
		return nil, e
	}
	algorithm = strings.ToLower(strings.TrimSpace(algorithm))
	if algorithm == "" {
		algorithm = "sha256"
	}
	var h hash.Hash
	switch algorithm {
	case "sha256":
		h = sha256.New()
	case "sha512":
		h = sha512.New()
	default:
		return nil, errs.Invalid("unsupported hash algorithm")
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
	if st.Size < 0 {
		return nil, errs.Invalid("file has an invalid size")
	}
	if e := s.ensureRegularFile(ctx, clean); e != nil {
		return nil, e
	}
	r := newAdapterReader(ctx, s.adapter, clean, st.Size, s.opts.ChunkSize)
	defer r.Close()
	exact := newExactReader(r, st.Size)
	n, err := io.Copy(h, exact)
	if err != nil {
		if ee, ok := err.(*errs.Error); ok {
			return nil, ee
		}
		return nil, errs.New(errs.OSOperationFailed, "hashing failed")
	}
	if n != st.Size {
		return nil, errs.New(errs.OSOperationFailed, "file changed while hashing")
	}
	return map[string]any{
		"path":      clean,
		"algorithm": algorithm,
		"hash":      hex.EncodeToString(h.Sum(nil)),
		"size":      n,
	}, nil
}
