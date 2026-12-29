package stream

import (
	"context"
	"io"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter"
)

// maxAdapterReadChunk mirrors the Linux adapter's per-call read cap. The
// adapter rejects larger lengths; callers must issue repeated offset reads.
const maxAdapterReadChunk int64 = 4 * 1024 * 1024

// adapterReader presents a regular file as a sequential io.Reader using
// repeated Adapter.FilesystemRead calls at increasing offsets. Each call opens
// at most chunk bytes, so memory stays bounded and files larger than the
// adapter's 4 MiB read cap stream correctly.
type adapterReader struct {
	ctx     context.Context
	adapter osadapter.Adapter
	path    string
	offset  int64
	size    int64
	chunk   int64
	// chunkLeft is how many bytes of the current chunk have not been read
	// yet. It distinguishes the end of one bounded chunk from an underlying
	// file that ended early.
	chunkLeft int64
	rc        io.ReadCloser
}

func newAdapterReader(ctx context.Context, adapter osadapter.Adapter, path string, size, chunk int64) *adapterReader {
	if chunk <= 0 || chunk > maxAdapterReadChunk {
		chunk = maxAdapterReadChunk
	}
	return &adapterReader{ctx: ctx, adapter: adapter, path: path, size: size, chunk: chunk}
}

func (r *adapterReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if r.offset >= r.size {
			return 0, io.EOF
		}
		if r.rc == nil {
			remaining := r.size - r.offset
			want := r.chunk
			if want > remaining {
				want = remaining
			}
			if want > maxAdapterReadChunk {
				want = maxAdapterReadChunk
			}
			rc, e := r.adapter.FilesystemRead(r.ctx, r.path, r.offset, want)
			if e != nil {
				return 0, e
			}
			r.rc = rc
			r.chunkLeft = want
		}
		n, err := r.rc.Read(p)
		if n > 0 {
			r.offset += int64(n)
			r.chunkLeft -= int64(n)
		}
		if err == io.EOF {
			_ = r.rc.Close()
			r.rc = nil
			if n > 0 {
				return n, nil
			}
			if r.chunkLeft > 0 {
				// The underlying file ended before the requested chunk was
				// read; return EOF so callers requiring an exact length fail.
				return 0, io.EOF
			}
			if r.offset >= r.size {
				return 0, io.EOF
			}
			// End of a full chunk: open the next offset on the next loop.
			continue
		}
		if err != nil {
			_ = r.rc.Close()
			r.rc = nil
			return n, err
		}
		if n == 0 {
			continue
		}
		return n, nil
	}
}

func (r *adapterReader) Close() error {
	if r.rc != nil {
		err := r.rc.Close()
		r.rc = nil
		return err
	}
	return nil
}

// exactReader turns a short read into an error so an atomic adapter write is
// aborted instead of committing a truncated file when a source shrinks.
type exactReader struct {
	r         io.Reader
	remaining int64
}

func newExactReader(r io.Reader, size int64) *exactReader {
	return &exactReader{r: r, remaining: size}
}

func (e *exactReader) Read(p []byte) (int, error) {
	if e.remaining <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > e.remaining {
		p = p[:e.remaining]
	}
	n, err := e.r.Read(p)
	e.remaining -= int64(n)
	if err == io.EOF && e.remaining > 0 {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}

// adapterReaderAt presents a regular file as an io.ReaderAt for archive/zip.
// It caches one bounded chunk at a time and fetches chunks through
// Adapter.FilesystemRead.
type adapterReaderAt struct {
	ctx        context.Context
	adapter    osadapter.Adapter
	path       string
	size       int64
	chunk      int64
	blockStart int64
	block      []byte
}

func newAdapterReaderAt(ctx context.Context, adapter osadapter.Adapter, path string, size, chunk int64) *adapterReaderAt {
	if chunk <= 0 || chunk > maxAdapterReadChunk {
		chunk = maxAdapterReadChunk
	}
	return &adapterReaderAt{ctx: ctx, adapter: adapter, path: path, size: size, chunk: chunk}
}

func (r *adapterReaderAt) loadBlock(off int64) error {
	if off >= r.size {
		return io.EOF
	}
	want := r.chunk
	if remaining := r.size - off; want > remaining {
		want = remaining
	}
	if want > maxAdapterReadChunk {
		want = maxAdapterReadChunk
	}
	rc, e := r.adapter.FilesystemRead(r.ctx, r.path, off, want)
	if e != nil {
		return e
	}
	defer rc.Close()
	data := make([]byte, want)
	n, err := io.ReadFull(rc, data)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return err
	}
	if n == 0 {
		return io.EOF
	}
	r.blockStart = off
	r.block = data[:n]
	return nil
}

func (r *adapterReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errs.Invalid("negative read offset")
	}
	if len(p) == 0 {
		return 0, nil
	}
	if off >= r.size {
		return 0, io.EOF
	}
	total := 0
	for total < len(p) {
		pos := off + int64(total)
		if pos >= r.size {
			return total, io.EOF
		}
		if r.block == nil || pos < r.blockStart || pos >= r.blockStart+int64(len(r.block)) {
			if err := r.loadBlock(pos); err != nil {
				if err == io.EOF {
					if total > 0 {
						return total, io.EOF
					}
					return 0, io.EOF
				}
				return total, err
			}
		}
		idx := pos - r.blockStart
		n := copy(p[total:], r.block[idx:])
		if n == 0 {
			return total, io.EOF
		}
		total += n
	}
	return total, nil
}

// ensureRegularFile verifies through the adapter that path is a readable
// regular file. FileEntry metadata does not expose every special-file type,
// so a tiny bounded read is the portable check.
func (s *Service) ensureRegularFile(ctx context.Context, path string) *errs.Error {
	rc, e := s.adapter.FilesystemRead(ctx, path, 0, 1)
	if e != nil {
		return e
	}
	_ = rc.Close()
	return nil
}
