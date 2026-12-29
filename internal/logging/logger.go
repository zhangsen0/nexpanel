// Package logging provides the core structured JSON logger. Records are
// written to a size-rotated file and optionally mirrored to the console.
// Sensitive keys (token, password, authorization, cookie, secret, ...) are
// redacted before encoding.
package logging

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	// DefaultMaxSizeBytes is the default size of one log file (5 MiB).
	DefaultMaxSizeBytes int64 = 5 << 20
	// DefaultMaxFiles is the default total number of files kept (active + 4).
	DefaultMaxFiles = 5
	// LogFileName is the active log file name inside the log directory.
	LogFileName = "nexpanel.log"
)

// Options controls logger creation.
type Options struct {
	// Level is one of debug, info, warn, error. Empty means info.
	Level string
	// Console mirrors records to ConsoleWriter (or stderr when ConsoleWriter
	// is nil).
	Console bool
	// ConsoleWriter overrides the console destination when Console is true.
	ConsoleWriter io.Writer
	// MaxSizeBytes is the maximum size of one file. Zero uses 5 MiB.
	MaxSizeBytes int64
	// MaxFiles is the total number of files kept. Zero uses 5.
	MaxFiles int
}

// Logger is a structured JSON logger writing to a rotating file. It is safe
// for concurrent use and implements io.Writer.
type Logger struct {
	file   *rotatingFile
	out    io.Writer
	slog   *slog.Logger
	level  slog.Level
	path   string
	closed sync.Once
	err    error
}

// Open opens (or creates) the logger directory and its active log file.
func Open(dir string, opts Options) (*Logger, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("logging: log directory is empty")
	}
	dir = filepath.Clean(dir)
	level, err := parseLevel(opts.Level)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("logging: create dir: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("logging: chmod dir: %w", err)
	}
	path := filepath.Join(dir, LogFileName)
	rf, err := newRotatingFile(path, opts.MaxSizeBytes, opts.MaxFiles)
	if err != nil {
		return nil, fmt.Errorf("logging: open file: %w", err)
	}
	var out io.Writer = rf
	if opts.Console {
		console := opts.ConsoleWriter
		if console == nil {
			console = os.Stderr
		}
		out = io.MultiWriter(rf, console)
	}
	handler := slog.NewJSONHandler(out, &slog.HandlerOptions{
		Level:       level,
		ReplaceAttr: redactAttr,
	})
	return &Logger{
		file:  rf,
		out:   out,
		slog:  slog.New(handler),
		level: level,
		path:  path,
	}, nil
}

func parseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("logging: invalid level %q", s)
	}
}

// Slog returns the underlying *slog.Logger.
func (l *Logger) Slog() *slog.Logger {
	if l == nil {
		return slog.Default()
	}
	return l.slog
}

// Path returns the active log file path.
func (l *Logger) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// Level returns the configured minimum level.
func (l *Logger) Level() slog.Level {
	if l == nil {
		return slog.LevelInfo
	}
	return l.level
}

// Debug logs a debug message.
func (l *Logger) Debug(msg string, args ...any) { l.log(slog.LevelDebug, msg, args...) }

// Info logs an info message.
func (l *Logger) Info(msg string, args ...any) { l.log(slog.LevelInfo, msg, args...) }

// Warn logs a warning message.
func (l *Logger) Warn(msg string, args ...any) { l.log(slog.LevelWarn, msg, args...) }

// Error logs an error message.
func (l *Logger) Error(msg string, args ...any) { l.log(slog.LevelError, msg, args...) }

// DebugContext logs a debug message with a context.
func (l *Logger) DebugContext(ctx context.Context, msg string, args ...any) {
	l.logContext(ctx, slog.LevelDebug, msg, args...)
}

// InfoContext logs an info message with a context.
func (l *Logger) InfoContext(ctx context.Context, msg string, args ...any) {
	l.logContext(ctx, slog.LevelInfo, msg, args...)
}

// WarnContext logs a warning message with a context.
func (l *Logger) WarnContext(ctx context.Context, msg string, args ...any) {
	l.logContext(ctx, slog.LevelWarn, msg, args...)
}

// ErrorContext logs an error message with a context.
func (l *Logger) ErrorContext(ctx context.Context, msg string, args ...any) {
	l.logContext(ctx, slog.LevelError, msg, args...)
}

func (l *Logger) log(level slog.Level, msg string, args ...any) {
	if l == nil || l.slog == nil {
		return
	}
	if !l.slog.Enabled(context.Background(), level) {
		return
	}
	l.slog.Log(context.Background(), level, msg, args...)
}

func (l *Logger) logContext(ctx context.Context, level slog.Level, msg string, args ...any) {
	if l == nil || l.slog == nil {
		return
	}
	if !l.slog.Enabled(ctx, level) {
		return
	}
	l.slog.Log(ctx, level, msg, args...)
}

// Write implements io.Writer for raw (already formatted) log bytes. Raw bytes
// bypass structured redaction; prefer the structured methods for sensitive
// fields.
func (l *Logger) Write(p []byte) (int, error) {
	if l == nil || l.out == nil {
		return 0, os.ErrClosed
	}
	return l.out.Write(p)
}

// Writer returns the logger as an io.Writer.
func (l *Logger) Writer() io.Writer { return l }

// Close closes the underlying log file. It is safe to call multiple times.
func (l *Logger) Close() error {
	if l == nil {
		return nil
	}
	l.closed.Do(func() {
		if l.file != nil {
			l.err = l.file.Close()
		}
	})
	return l.err
}

// redactAttr is used as slog.HandlerOptions.ReplaceAttr.
func redactAttr(_ []string, a slog.Attr) slog.Attr {
	if a.Key == "" {
		return a
	}
	if IsSensitiveKey(a.Key) {
		return slog.String(a.Key, RedactedValue)
	}
	switch a.Value.Kind() {
	case slog.KindAny:
		return slog.Any(a.Key, RedactAny(a.Value.Any()))
	case slog.KindGroup:
		attrs := a.Value.Group()
		out := make([]slog.Attr, len(attrs))
		for i, child := range attrs {
			out[i] = redactAttr(nil, child)
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(out...)}
	default:
		return a
	}
}
