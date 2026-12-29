package stream

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

var errUploadTooLarge = errors.New("upload exceeds transfer limit")

// ServeHTTP serves /api/v1/transfers/{token}: GET streams a download, PUT
// streams an upload and OPTIONS answers CORS preflight. The token itself is
// the bearer credential; no panel session or cookie is consulted and the
// token is never placed in a response body or error message.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setTransferCORS(w)
	if s == nil || s.adapter == nil {
		writeTransferError(w, http.StatusServiceUnavailable, errs.Unsupported, "transfers are not available")
		return
	}
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !strings.HasPrefix(r.URL.Path, transferURLPrefix) {
		writeTransferError(w, http.StatusNotFound, errs.NotFound, "transfer is not available")
		return
	}
	token := strings.TrimPrefix(r.URL.Path, transferURLPrefix)
	if token == "" || strings.Contains(token, "/") {
		writeTransferError(w, http.StatusNotFound, errs.NotFound, "transfer is not available")
		return
	}
	t, e := s.verifyTransfer(token)
	if e != nil {
		status := http.StatusNotFound
		if e.Code == errs.PermissionDenied {
			status = http.StatusForbidden
		}
		writeTransferError(w, status, e.Code, "transfer is not available")
		return
	}
	switch r.Method {
	case http.MethodGet:
		if t.Direction != "download" {
			writeTransferError(w, http.StatusForbidden, errs.PermissionDenied, "transfer is not available")
			return
		}
		s.serveDownload(w, r, t)
	case http.MethodPut:
		if t.Direction != "upload" {
			writeTransferError(w, http.StatusForbidden, errs.PermissionDenied, "transfer is not available")
			return
		}
		s.serveUpload(w, r, t)
	default:
		w.Header().Set("Allow", "GET, PUT, OPTIONS")
		writeTransferError(w, http.StatusMethodNotAllowed, errs.InvalidArgument, "method not allowed")
	}
}

func setTransferCORS(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "GET, PUT, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Content-Range")
	h.Set("Access-Control-Expose-Headers", "Content-Length, Content-Disposition")
	h.Set("Access-Control-Max-Age", "600")
}

func writeTransferError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok": false,
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	})
}

func transferErrorStatus(e *errs.Error) int {
	if e == nil {
		return http.StatusInternalServerError
	}
	switch e.Code {
	case errs.NotFound:
		return http.StatusNotFound
	case errs.PermissionDenied, errs.CapabilityDenied, errs.AuthRequired, errs.AuthInvalid:
		return http.StatusForbidden
	case errs.InvalidArgument:
		return http.StatusBadRequest
	case errs.Conflict:
		return http.StatusConflict
	case errs.RequestTooLarge:
		return http.StatusRequestEntityTooLarge
	case errs.TaskTimeout:
		return http.StatusGatewayTimeout
	case errs.Unsupported:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func writeTransferErrorFrom(w http.ResponseWriter, e *errs.Error) {
	if e == nil {
		writeTransferError(w, http.StatusInternalServerError, errs.Internal, "transfer failed")
		return
	}
	message := e.Message
	if message == "" {
		message = "transfer failed"
	}
	writeTransferError(w, transferErrorStatus(e), e.Code, message)
}

func (s *Service) serveDownload(w http.ResponseWriter, r *http.Request, t *transferToken) {
	ctx := r.Context()
	clean, e := s.authorizePath(t.Plugin, t.Path, false)
	if e != nil {
		writeTransferErrorFrom(w, e)
		return
	}
	st, e := s.statPath(ctx, clean)
	if e != nil {
		writeTransferErrorFrom(w, e)
		return
	}
	if st.IsSymlink || st.IsDir {
		writeTransferError(w, http.StatusNotFound, errs.NotFound, "file is not available")
		return
	}
	size := st.Size
	if size < 0 {
		writeTransferError(w, http.StatusInternalServerError, errs.OSOperationFailed, "file is not available")
		return
	}
	chunk := s.opts.ChunkSize
	var first []byte
	if size > 0 {
		want := chunk
		if want > size {
			want = size
		}
		first = make([]byte, want)
		if e := s.readTransferChunk(ctx, clean, 0, first); e != nil {
			writeTransferErrorFrom(w, e)
			return
		}
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.Header().Set("Content-Disposition", contentDisposition(path.Base(clean)))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if size == 0 {
		return
	}
	if _, err := w.Write(first); err != nil {
		return
	}
	offset := int64(len(first))
	buf := make([]byte, chunk)
	for offset < size {
		want := chunk
		if remaining := size - offset; want > remaining {
			want = remaining
		}
		if e := s.readTransferChunk(ctx, clean, offset, buf[:want]); e != nil {
			// Headers and part of the body were already sent. Abort the
			// connection instead of appending a JSON error to binary data.
			panic(http.ErrAbortHandler)
		}
		if _, err := w.Write(buf[:want]); err != nil {
			return
		}
		offset += want
	}
}

func (s *Service) readTransferChunk(ctx context.Context, filePath string, offset int64, buf []byte) *errs.Error {
	rc, e := s.adapter.FilesystemRead(ctx, filePath, offset, int64(len(buf)))
	if e != nil {
		return e
	}
	defer rc.Close()
	if _, err := io.ReadFull(rc, buf); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return errs.New(errs.OSOperationFailed, "file changed during transfer")
		}
		if ee, ok := err.(*errs.Error); ok {
			return ee
		}
		return errs.New(errs.OSOperationFailed, "transfer read failed")
	}
	return nil
}

func contentDisposition(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r < 0x20 || r == 0x7f || r == '"' || r == '\\' || r == '/' {
			b.WriteByte('_')
			continue
		}
		b.WriteRune(r)
	}
	safe := b.String()
	if safe == "" || safe == "." || safe == ".." {
		safe = "download"
	}
	if len(safe) > 200 {
		safe = safe[:200]
	}
	return `attachment; filename="` + safe + `"`
}

func (s *Service) serveUpload(w http.ResponseWriter, r *http.Request, t *transferToken) {
	// A verified upload token is consumed on its first PUT, even if the body
	// is later rejected, so a token can never be retried or replayed.
	if !s.consumeUploadNonce(t.Nonce, t.ExpiresAt) {
		writeTransferError(w, http.StatusForbidden, errs.PermissionDenied, "transfer is not available")
		return
	}
	ctx := r.Context()
	clean, e := s.authorizePath(t.Plugin, t.Path, true)
	if e != nil {
		writeTransferErrorFrom(w, e)
		return
	}
	st, e := s.statPath(ctx, clean)
	if e == nil {
		if st.IsDir {
			writeTransferError(w, http.StatusConflict, errs.Conflict, "destination is a directory")
			return
		}
		if st.IsSymlink {
			writeTransferError(w, http.StatusConflict, errs.Conflict, "destination is a symbolic link")
			return
		}
		if !t.Overwrite {
			writeTransferError(w, http.StatusConflict, errs.Conflict, "destination already exists")
			return
		}
	} else if e.Code != errs.NotFound {
		writeTransferErrorFrom(w, e)
		return
	}
	maxBytes := t.MaxBytes
	if maxBytes <= 0 {
		maxBytes = s.opts.MaxTransferBytes
	}
	if r.ContentLength > maxBytes {
		writeTransferError(w, http.StatusRequestEntityTooLarge, errs.RequestTooLarge, "upload exceeds the size limit")
		return
	}
	mode := transferMode(t.Mode)

	pr, pw := io.Pipe()
	writeResult := make(chan *errs.Error, 1)
	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), backgroundWriteTimeout)
		defer cancel()
		writeErr := s.adapter.FilesystemWrite(bgCtx, clean, pr, mode)
		_ = pr.CloseWithError(io.ErrClosedPipe)
		writeResult <- writeErr
	}()

	var (
		total      int64
		tooLarge   bool
		bodyErr    error
		pipeClosed bool
	)
	buf := make([]byte, 32*1024)
	for {
		n, err := r.Body.Read(buf)
		if n > 0 {
			if total+int64(n) > maxBytes {
				tooLarge = true
				_ = pw.CloseWithError(errUploadTooLarge)
				pipeClosed = true
				break
			}
			if _, werr := pw.Write(buf[:n]); werr != nil {
				_ = pw.CloseWithError(io.ErrClosedPipe)
				pipeClosed = true
				break
			}
			total += int64(n)
		}
		if err == io.EOF {
			_ = pw.Close()
			pipeClosed = true
			break
		}
		if err != nil {
			bodyErr = err
			_ = pw.CloseWithError(err)
			pipeClosed = true
			break
		}
	}
	if !pipeClosed {
		_ = pw.CloseWithError(io.ErrClosedPipe)
	}
	writeErr := <-writeResult

	if tooLarge {
		writeTransferError(w, http.StatusRequestEntityTooLarge, errs.RequestTooLarge, "upload exceeds the size limit")
		return
	}
	if bodyErr != nil {
		if errors.Is(bodyErr, context.Canceled) || errors.Is(bodyErr, context.DeadlineExceeded) {
			return
		}
		writeTransferError(w, http.StatusBadRequest, errs.InvalidArgument, "upload body could not be read")
		return
	}
	if writeErr != nil {
		writeTransferErrorFrom(w, writeErr)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":    true,
		"path":  clean,
		"bytes": total,
	})
}
