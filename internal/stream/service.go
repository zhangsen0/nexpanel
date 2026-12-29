// Package stream implements NexPanel's core streaming and backup filesystem
// primitives: filesystem.stream, filesystem.archive, filesystem.copy,
// filesystem.hash and filesystem.transfer.
//
// Every operation goes through the OS adapter; the package never touches the
// host filesystem directly and never shells out. Large files are always
// processed in bounded chunks so they never have to fit the plugin VM's
// NVM-sized request/result limits.
package stream

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"math"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter"
)

const (
	// DefaultChunkSize is the default raw chunk size for stream reads/writes.
	DefaultChunkSize int64 = 512 * 1024
	// MaxChunkSize is the largest raw chunk accepted by the stream primitive.
	// A 512 KiB chunk base64-encodes to roughly 683 KiB, which fits the NVM
	// result/argument limits with room for the JSON envelope.
	MaxChunkSize int64 = 512 * 1024

	// DefaultMaxStreams bounds open stream handles per Service when Options
	// does not specify a limit.
	DefaultMaxStreams = 16
	// DefaultStreamIdleTimeout is the default idle expiry for stream handles.
	DefaultStreamIdleTimeout = 5 * time.Minute
	// DefaultTransferTTL is the default lifetime of a transfer token.
	DefaultTransferTTL = 5 * time.Minute
	// DefaultMaxTransferBytes is the default upload cap for a transfer token.
	DefaultMaxTransferBytes int64 = 4 * 1024 * 1024 * 1024

	// MaxArchiveEntries bounds the number of archive entries inspected during
	// create/extract. It is intentionally a package constant so callers cannot
	// raise it accidentally.
	MaxArchiveEntries = 100000
	// MaxArchiveBytes bounds the total uncompressed payload of an extracted
	// archive (64 GiB).
	MaxArchiveBytes int64 = 64 * 1024 * 1024 * 1024

	// backgroundWriteTimeout bounds the service-owned context used by write
	// streams and HTTP uploads. The context is independent of the Host call
	// that opened the stream, so a slow atomic write can finish after the
	// initiating call returns.
	backgroundWriteTimeout = 24 * time.Hour

	// maxArchiveDepth bounds recursive directory walking.
	maxArchiveDepth = 1024

	// maxTokenLength bounds the transfer token accepted by ServeHTTP.
	maxTokenLength = 4096
)

// Authorizer maps a plugin-supplied raw path to a normalized virtual path.
// It is called for every path argument entering the package. write is true
// for destinations, uploads and open_write. The authorizer returns an error
// when the path is outside the plugin's approved roots.
type Authorizer func(pluginID, rawPath string, write bool) (string, *errs.Error)

// Options configures a Service. Zero values fall back to the documented
// defaults.
type Options struct {
	// ChunkSize is the raw read/write chunk size in bytes. Values above
	// MaxChunkSize are clamped.
	ChunkSize int64
	// MaxStreams is the maximum number of open stream handles.
	MaxStreams int
	// StreamIdleTimeout expires a stream handle that is not used for this long.
	StreamIdleTimeout time.Duration
	// TransferTTL is the maximum lifetime of a signed transfer token.
	TransferTTL time.Duration
	// MaxTransferBytes is the upper bound for upload transfer tokens.
	MaxTransferBytes int64
}

// Service implements the filesystem streaming/backup primitives on top of an
// OS adapter. It is safe for concurrent use.
type Service struct {
	adapter   osadapter.Adapter
	authorize Authorizer
	opts      Options

	// secret signs transfer tokens. It is random per Service (process) and is
	// never persisted or logged.
	secret [32]byte

	mu          sync.Mutex
	streams     map[string]*streamHandle
	usedUploads map[string]int64 // upload token nonce -> expiry (unix nano)

	// now is a clock seam for tests; production always uses time.Now.
	now func() time.Time
}

// New constructs a Service. The token signing secret is generated from
// crypto/rand for this instance.
func New(adapter osadapter.Adapter, authorize Authorizer, opts Options) *Service {
	opts = normalizeOptions(opts)
	s := &Service{
		adapter:     adapter,
		authorize:   authorize,
		opts:        opts,
		streams:     make(map[string]*streamHandle),
		usedUploads: make(map[string]int64),
		now:         time.Now,
	}
	if _, err := rand.Read(s.secret[:]); err != nil {
		// A predictable token secret would be worse than failing loudly.
		panic("stream: cannot initialize transfer token secret")
	}
	return s
}

func normalizeOptions(opts Options) Options {
	if opts.ChunkSize <= 0 {
		opts.ChunkSize = DefaultChunkSize
	}
	if opts.ChunkSize > MaxChunkSize {
		opts.ChunkSize = MaxChunkSize
	}
	if opts.MaxStreams <= 0 {
		opts.MaxStreams = DefaultMaxStreams
	}
	if opts.StreamIdleTimeout <= 0 {
		opts.StreamIdleTimeout = DefaultStreamIdleTimeout
	}
	if opts.TransferTTL <= 0 {
		opts.TransferTTL = DefaultTransferTTL
	}
	if opts.MaxTransferBytes <= 0 {
		opts.MaxTransferBytes = DefaultMaxTransferBytes
	}
	return opts
}

// Invoke executes one capability operation. ownerPlugin and ownerUser bind
// stream handles and are recorded in transfer tokens.
func (s *Service) Invoke(ctx context.Context, capability, operation string, args map[string]any, ownerPlugin, ownerUser string) (any, *errs.Error) {
	if s == nil || s.adapter == nil {
		return nil, errs.New(errs.Unsupported, "filesystem adapter is not available")
	}
	if s.authorize == nil {
		return nil, errs.New(errs.PermissionDenied, "filesystem authorization is not available")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if args == nil {
		args = map[string]any{}
	}
	switch capability {
	case "filesystem.stream":
		return s.invokeStream(ctx, operation, args, ownerPlugin, ownerUser)
	case "filesystem.archive":
		return s.invokeArchive(ctx, operation, args, ownerPlugin)
	case "filesystem.copy":
		return s.invokeCopy(ctx, operation, args, ownerPlugin)
	case "filesystem.hash":
		return s.invokeHash(ctx, operation, args, ownerPlugin)
	case "filesystem.transfer":
		return s.invokeTransfer(ctx, operation, args, ownerPlugin, ownerUser)
	default:
		return nil, errs.New(errs.Unsupported, "unsupported capability")
	}
}

// authorizePath applies the Authorizer and validates its answer. The
// normalized path must be absolute and free of NUL.
func (s *Service) authorizePath(pluginID, raw string, write bool) (string, *errs.Error) {
	if raw == "" {
		return "", errs.Invalid("path must not be empty")
	}
	if strings.IndexByte(raw, 0) >= 0 {
		return "", errs.Invalid("path must not contain NUL")
	}
	if s.authorize == nil {
		return "", errs.New(errs.PermissionDenied, "filesystem authorization is not available")
	}
	clean, e := s.authorize(pluginID, raw, write)
	if e != nil {
		if e.Code == "" {
			e.Code = errs.PermissionDenied
		}
		return "", e
	}
	if clean == "" || strings.IndexByte(clean, 0) >= 0 || !strings.HasPrefix(clean, "/") {
		return "", errs.New(errs.PermissionDenied, "path is not authorized")
	}
	return clean, nil
}

func (s *Service) nowTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// statPath wraps adapter stat with a synthetic view of the virtual root.
// The Linux adapter's lstat-style stat cannot describe "/" itself when Root
// is a temp directory (it treats it as a child of Root), while operations on
// children below "/" work normally. The virtual root always exists.
func (s *Service) statPath(ctx context.Context, clean string) (osadapter.FileEntry, *errs.Error) {
	if clean == "/" {
		return osadapter.FileEntry{
			Name:  "/",
			Path:  "/",
			IsDir: true,
			Mode:  "0755",
		}, nil
	}
	return s.adapter.FilesystemStat(ctx, clean)
}

func newRandomID() (string, *errs.Error) {
	var b [18]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", errs.New(errs.Internal, "could not allocate identifier")
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// ---- argument helpers -------------------------------------------------

func requiredString(args map[string]any, key string) (string, *errs.Error) {
	v, ok := args[key]
	if !ok || v == nil {
		return "", errs.Invalid("missing required argument %q", key)
	}
	s, ok := v.(string)
	if !ok {
		return "", errs.Invalid("argument %q must be a string", key)
	}
	if s == "" {
		return "", errs.Invalid("argument %q must not be empty", key)
	}
	return s, nil
}

func optionalString(args map[string]any, key string, def string) (string, *errs.Error) {
	v, ok := args[key]
	if !ok || v == nil {
		return def, nil
	}
	s, ok := v.(string)
	if !ok {
		return "", errs.Invalid("argument %q must be a string", key)
	}
	return s, nil
}

func boolArg(args map[string]any, key string, def bool) (bool, *errs.Error) {
	v, ok := args[key]
	if !ok || v == nil {
		return def, nil
	}
	b, ok := v.(bool)
	if !ok {
		return false, errs.Invalid("argument %q must be a boolean", key)
	}
	return b, nil
}

func int64Arg(args map[string]any, key string, def int64) (int64, *errs.Error) {
	v, ok := args[key]
	if !ok || v == nil {
		return def, nil
	}
	switch n := v.(type) {
	case int:
		return int64(n), nil
	case int8:
		return int64(n), nil
	case int16:
		return int64(n), nil
	case int32:
		return int64(n), nil
	case int64:
		return n, nil
	case uint:
		if uint64(n) > math.MaxInt64 {
			return 0, errs.Invalid("argument %q is out of range", key)
		}
		return int64(n), nil
	case uint8:
		return int64(n), nil
	case uint16:
		return int64(n), nil
	case uint32:
		return int64(n), nil
	case uint64:
		if n > math.MaxInt64 {
			return 0, errs.Invalid("argument %q is out of range", key)
		}
		return int64(n), nil
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || n != math.Trunc(n) || n < float64(math.MinInt64) || n > float64(math.MaxInt64) {
			return 0, errs.Invalid("argument %q must be an integer", key)
		}
		return int64(n), nil
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			return 0, errs.Invalid("argument %q must be an integer", key)
		}
		return i, nil
	default:
		return 0, errs.Invalid("argument %q must be an integer", key)
	}
}

func pathsArg(args map[string]any, key string) ([]string, *errs.Error) {
	v, ok := args[key]
	if !ok || v == nil {
		return nil, errs.Invalid("missing required argument %q", key)
	}
	var out []string
	switch list := v.(type) {
	case []string:
		out = append(out, list...)
	case []any:
		for _, item := range list {
			s, ok := item.(string)
			if !ok {
				return nil, errs.Invalid("argument %q must be a list of strings", key)
			}
			out = append(out, s)
		}
	default:
		return nil, errs.Invalid("argument %q must be a list of strings", key)
	}
	if len(out) == 0 {
		return nil, errs.Invalid("argument %q must not be empty", key)
	}
	for _, p := range out {
		if p == "" {
			return nil, errs.Invalid("argument %q must not contain empty paths", key)
		}
	}
	return out, nil
}

// modeArg parses an optional file mode and keeps only permission bits.
func modeArg(args map[string]any, key string, def os.FileMode) (os.FileMode, *errs.Error) {
	full, e := int64Arg(args, key, int64(def.Perm()))
	if e != nil {
		return 0, e
	}
	if full < 0 || full > 0o777 {
		return 0, errs.Invalid("argument %q must be between 0 and 0777", key)
	}
	mode := os.FileMode(full).Perm()
	if mode == 0 {
		mode = def.Perm()
	}
	if mode == 0 {
		mode = 0o644
	}
	return mode, nil
}

func parseModeString(s string, def os.FileMode) os.FileMode {
	var v uint64
	for _, r := range strings.TrimSpace(s) {
		if r < '0' || r > '7' {
			return def
		}
		v = v*8 + uint64(r-'0')
		if v > 0o777 {
			return def
		}
	}
	if v == 0 {
		return def
	}
	return os.FileMode(v).Perm()
}
