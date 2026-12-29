package stream

import (
	"context"
	"encoding/base64"
	"io"
	"os"
	"path"
	"sync"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

type streamKind uint8

const (
	streamRead streamKind = iota + 1
	streamWrite
)

var errStreamExpired = errs.New(errs.NotFound, "stream expired")

type streamHandle struct {
	id     string
	plugin string
	user   string
	kind   streamKind
	path   string

	// Read state, guarded by opMu.
	offset int64
	size   int64

	// Write state.
	mode      os.FileMode
	pr        *io.PipeReader
	pw        *io.PipeWriter
	writeDone chan struct{}
	opMu      sync.Mutex // serializes read/write operations
	stateMu   sync.Mutex // guards writeErr and written
	writeErr  *errs.Error
	written   int64

	// Lifecycle, guarded by Service.mu.
	expiresAt time.Time
	timer     *time.Timer
	closed    bool
}

func (s *Service) invokeStream(ctx context.Context, operation string, args map[string]any, plugin, user string) (any, *errs.Error) {
	switch operation {
	case "open_read":
		return s.streamOpenRead(ctx, args, plugin, user)
	case "read":
		id, e := requiredString(args, "stream_id")
		if e != nil {
			return nil, e
		}
		maxBytes, e := int64Arg(args, "max_bytes", s.opts.ChunkSize)
		if e != nil {
			return nil, e
		}
		if maxBytes < 0 {
			return nil, errs.Invalid("max_bytes must not be negative")
		}
		if maxBytes == 0 || maxBytes > s.opts.ChunkSize {
			maxBytes = s.opts.ChunkSize
		}
		h, e := s.getStream(id, plugin, user, streamRead)
		if e != nil {
			return nil, e
		}
		return s.streamRead(ctx, h, maxBytes)
	case "open_write":
		return s.streamOpenWrite(ctx, args, plugin, user)
	case "write":
		id, e := requiredString(args, "stream_id")
		if e != nil {
			return nil, e
		}
		raw, ok := args["data_base64"]
		if !ok || raw == nil {
			return nil, errs.Invalid("missing required argument %q", "data_base64")
		}
		encoded, ok := raw.(string)
		if !ok {
			return nil, errs.Invalid("argument %q must be a string", "data_base64")
		}
		maxEncoded := base64.StdEncoding.EncodedLen(int(s.opts.ChunkSize))
		if len(encoded) > maxEncoded {
			return nil, errs.New(errs.RequestTooLarge, "write chunk exceeds the maximum chunk size")
		}
		data, derr := base64.StdEncoding.DecodeString(encoded)
		if derr != nil {
			return nil, errs.Invalid("data_base64 is not valid base64")
		}
		if int64(len(data)) > s.opts.ChunkSize {
			return nil, errs.New(errs.RequestTooLarge, "write chunk exceeds the maximum chunk size")
		}
		h, e := s.getStream(id, plugin, user, streamWrite)
		if e != nil {
			return nil, e
		}
		return s.streamWrite(h, data)
	case "close":
		id, e := requiredString(args, "stream_id")
		if e != nil {
			return nil, e
		}
		return s.streamClose(id, plugin, user)
	default:
		return nil, errs.Invalid("unknown filesystem.stream operation")
	}
}

func (s *Service) streamOpenRead(ctx context.Context, args map[string]any, plugin, user string) (any, *errs.Error) {
	raw, e := requiredString(args, "path")
	if e != nil {
		return nil, e
	}
	clean, e := s.authorizePath(plugin, raw, false)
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
	h := &streamHandle{
		plugin: plugin,
		user:   user,
		kind:   streamRead,
		path:   clean,
		size:   st.Size,
	}
	if e := s.registerStream(h); e != nil {
		return nil, e
	}
	return map[string]any{"stream_id": h.id, "size": h.size}, nil
}

func (s *Service) streamOpenWrite(ctx context.Context, args map[string]any, plugin, user string) (any, *errs.Error) {
	raw, e := requiredString(args, "path")
	if e != nil {
		return nil, e
	}
	clean, e := s.authorizePath(plugin, raw, true)
	if e != nil {
		return nil, e
	}
	mode, e := modeArg(args, "mode", 0o644)
	if e != nil {
		return nil, e
	}
	if e := s.validateWriteTarget(ctx, clean); e != nil {
		return nil, e
	}
	pr, pw := io.Pipe()
	h := &streamHandle{
		plugin:    plugin,
		user:      user,
		kind:      streamWrite,
		path:      clean,
		mode:      mode,
		pr:        pr,
		pw:        pw,
		writeDone: make(chan struct{}),
	}
	if e := s.registerStream(h); e != nil {
		_ = pw.CloseWithError(io.ErrClosedPipe)
		_ = pr.CloseWithError(io.ErrClosedPipe)
		return nil, e
	}
	go func() {
		// The write context is owned by the service, not by the Host call or
		// stream close, so a slow atomic write can still complete after the
		// initiating call returns.
		ctx, cancel := context.WithTimeout(context.Background(), backgroundWriteTimeout)
		defer cancel()
		writeErr := s.adapter.FilesystemWrite(ctx, clean, h.pr, mode)
		h.stateMu.Lock()
		h.writeErr = writeErr
		h.stateMu.Unlock()
		// Unblock any later writer if the adapter returned early.
		_ = h.pr.CloseWithError(io.ErrClosedPipe)
		close(h.writeDone)
	}()
	return map[string]any{"stream_id": h.id}, nil
}

// validateWriteTarget rejects obvious type conflicts early. A missing target
// is fine when its parent directory exists.
func (s *Service) validateWriteTarget(ctx context.Context, clean string) *errs.Error {
	if clean == "/" {
		return errs.Invalid("cannot write to the filesystem root")
	}
	st, e := s.statPath(ctx, clean)
	if e == nil {
		if st.IsSymlink {
			return errs.New(errs.PermissionDenied, "refusing to write through a symbolic link")
		}
		if st.IsDir {
			return errs.Invalid("path is a directory")
		}
		return nil
	}
	if e.Code != errs.NotFound {
		return e
	}
	parent := path.Dir(clean)
	if parent == clean {
		return nil
	}
	if parent == "/" {
		// The adapter treats the filesystem root as existing, but its
		// lstat-style stat cannot describe "/" itself when Root is a
		// temp directory. A missing parent can only be below "/".
		return nil
	}
	pst, pe := s.statPath(ctx, parent)
	if pe != nil {
		return pe
	}
	if pst.IsSymlink || !pst.IsDir {
		return errs.Invalid("parent path is not a directory")
	}
	return nil
}

func (s *Service) streamRead(ctx context.Context, h *streamHandle, maxBytes int64) (any, *errs.Error) {
	h.opMu.Lock()
	defer h.opMu.Unlock()

	if h.offset >= h.size {
		return map[string]any{
			"stream_id":   h.id,
			"data_base64": "",
			"read_bytes":  0,
			"eof":         true,
		}, nil
	}
	want := maxBytes
	if want <= 0 || want > s.opts.ChunkSize {
		want = s.opts.ChunkSize
	}
	if remaining := h.size - h.offset; want > remaining {
		want = remaining
	}
	rc, e := s.adapter.FilesystemRead(ctx, h.path, h.offset, want)
	if e != nil {
		return nil, e
	}
	data, rerr := io.ReadAll(io.LimitReader(rc, want))
	_ = rc.Close()
	if rerr != nil {
		if ee, ok := rerr.(*errs.Error); ok {
			return nil, ee
		}
		return nil, errs.New(errs.OSOperationFailed, "stream read failed")
	}
	h.offset += int64(len(data))
	eof := h.offset >= h.size || int64(len(data)) < want
	return map[string]any{
		"stream_id":   h.id,
		"data_base64": base64.StdEncoding.EncodeToString(data),
		"read_bytes":  len(data),
		"eof":         eof,
	}, nil
}

func (s *Service) streamWrite(h *streamHandle, data []byte) (any, *errs.Error) {
	h.opMu.Lock()
	defer h.opMu.Unlock()

	s.mu.Lock()
	closed := h.closed
	s.mu.Unlock()
	if closed {
		return nil, errs.New(errs.NotFound, "stream not found")
	}

	n, err := h.pw.Write(data)
	if err != nil {
		h.stateMu.Lock()
		writeErr := h.writeErr
		h.stateMu.Unlock()
		if writeErr != nil {
			return nil, writeErr
		}
		if ee, ok := err.(*errs.Error); ok {
			return nil, ee
		}
		return nil, errs.New(errs.OSOperationFailed, "stream write failed")
	}
	h.stateMu.Lock()
	h.written += int64(n)
	h.stateMu.Unlock()
	return map[string]any{"stream_id": h.id, "written": n}, nil
}

func (s *Service) streamClose(id, plugin, user string) (any, *errs.Error) {
	s.mu.Lock()
	h, ok := s.streams[id]
	if !ok {
		s.mu.Unlock()
		return nil, errs.New(errs.NotFound, "stream not found")
	}
	if h.plugin != plugin || h.user != user {
		s.mu.Unlock()
		return nil, errs.New(errs.NotFound, "stream not found")
	}
	now := s.nowTime()
	if !now.Before(h.expiresAt) {
		delete(s.streams, id)
		h.closed = true
		if h.timer != nil {
			h.timer.Stop()
		}
		s.mu.Unlock()
		s.abortWrite(h, errStreamExpired)
		return nil, errs.New(errs.NotFound, "stream expired")
	}
	delete(s.streams, id)
	h.closed = true
	if h.timer != nil {
		h.timer.Stop()
	}
	kind := h.kind
	s.mu.Unlock()

	if kind == streamRead {
		return map[string]any{"stream_id": id, "ok": true}, nil
	}

	// Serialize with an in-flight write before sending EOF so close does not
	// turn a live write into an aborted one.
	h.opMu.Lock()
	_ = h.pw.Close()
	h.opMu.Unlock()
	<-h.writeDone
	h.stateMu.Lock()
	writeErr := h.writeErr
	h.stateMu.Unlock()
	if writeErr != nil {
		return nil, writeErr
	}
	return map[string]any{"stream_id": id, "ok": true}, nil
}

// ---- handle registry and expiry --------------------------------------

func (s *Service) registerStream(h *streamHandle) *errs.Error {
	s.mu.Lock()
	now := s.nowTime()
	stale := s.pruneExpiredLocked(now)
	if len(s.streams) >= s.opts.MaxStreams {
		s.mu.Unlock()
		for _, old := range stale {
			s.abortWrite(old, errStreamExpired)
		}
		return errs.New(errs.Conflict, "maximum number of open streams reached")
	}
	id, e := newRandomID()
	if e != nil {
		s.mu.Unlock()
		for _, old := range stale {
			s.abortWrite(old, errStreamExpired)
		}
		return e
	}
	for {
		if _, exists := s.streams[id]; !exists {
			break
		}
		id, e = newRandomID()
		if e != nil {
			s.mu.Unlock()
			for _, old := range stale {
				s.abortWrite(old, errStreamExpired)
			}
			return e
		}
	}
	h.id = id
	h.expiresAt = now.Add(s.opts.StreamIdleTimeout)
	h.timer = time.AfterFunc(s.opts.StreamIdleTimeout, func() { s.expireHandle(id, h) })
	s.streams[id] = h
	s.mu.Unlock()
	for _, old := range stale {
		s.abortWrite(old, errStreamExpired)
	}
	return nil
}

func (s *Service) getStream(id, plugin, user string, kind streamKind) (*streamHandle, *errs.Error) {
	s.mu.Lock()
	h, ok := s.streams[id]
	if !ok {
		s.mu.Unlock()
		return nil, errs.New(errs.NotFound, "stream not found")
	}
	if h.plugin != plugin || h.user != user {
		s.mu.Unlock()
		return nil, errs.New(errs.NotFound, "stream not found")
	}
	now := s.nowTime()
	if !now.Before(h.expiresAt) {
		delete(s.streams, id)
		h.closed = true
		if h.timer != nil {
			h.timer.Stop()
		}
		s.mu.Unlock()
		s.abortWrite(h, errStreamExpired)
		return nil, errs.New(errs.NotFound, "stream expired")
	}
	if h.kind != kind {
		s.mu.Unlock()
		return nil, errs.Invalid("stream has the wrong type for this operation")
	}
	h.expiresAt = now.Add(s.opts.StreamIdleTimeout)
	if h.timer != nil {
		h.timer.Reset(s.opts.StreamIdleTimeout)
	}
	s.mu.Unlock()
	return h, nil
}

// pruneExpiredLocked removes expired handles. Caller must hold s.mu and abort
// the returned write handles after releasing the lock.
func (s *Service) pruneExpiredLocked(now time.Time) []*streamHandle {
	var stale []*streamHandle
	for id, h := range s.streams {
		if now.Before(h.expiresAt) {
			continue
		}
		delete(s.streams, id)
		h.closed = true
		if h.timer != nil {
			h.timer.Stop()
		}
		if h.kind == streamWrite {
			stale = append(stale, h)
		}
	}
	return stale
}

func (s *Service) expireHandle(id string, h *streamHandle) {
	s.mu.Lock()
	cur, ok := s.streams[id]
	if !ok || cur != h {
		s.mu.Unlock()
		return
	}
	now := s.nowTime()
	if now.Before(h.expiresAt) {
		// The handle was touched while the timer callback was waiting.
		if h.timer != nil {
			h.timer.Reset(h.expiresAt.Sub(now))
		}
		s.mu.Unlock()
		return
	}
	delete(s.streams, id)
	h.closed = true
	if h.timer != nil {
		h.timer.Stop()
	}
	s.mu.Unlock()
	s.abortWrite(h, errStreamExpired)
}

// abortWrite closes the pipe writer with an error so the adapter's atomic
// write is aborted and its temporary file is removed. It never blocks.
func (s *Service) abortWrite(h *streamHandle, cause error) {
	if h == nil || h.kind != streamWrite || h.pw == nil {
		return
	}
	_ = h.pw.CloseWithError(cause)
}
