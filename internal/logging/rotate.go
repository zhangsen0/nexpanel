package logging

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
)

// rotatingFile is a size-rotating log file. The active file is path; rotated
// backups are path.1 .. path.(maxFiles-1), so at most maxFiles files exist.
type rotatingFile struct {
	mu       sync.Mutex
	path     string
	maxSize  int64
	maxFiles int
	file     *os.File
	size     int64
	closed   bool
}

func newRotatingFile(path string, maxSize int64, maxFiles int) (*rotatingFile, error) {
	if maxSize <= 0 {
		maxSize = DefaultMaxSizeBytes
	}
	if maxFiles <= 0 {
		maxFiles = DefaultMaxFiles
	}
	rf := &rotatingFile{path: path, maxSize: maxSize, maxFiles: maxFiles}
	if err := rf.openLocked(); err != nil {
		return nil, err
	}
	return rf, nil
}

func (rf *rotatingFile) openLocked() error {
	f, err := os.OpenFile(rf.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	rf.file = f
	rf.size = info.Size()
	return nil
}

func (rf *rotatingFile) Write(p []byte) (int, error) {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	if rf.closed {
		return 0, os.ErrClosed
	}
	if rf.file == nil {
		return 0, errors.New("logging: file is not open")
	}
	if rf.maxSize > 0 && rf.size > 0 && rf.size+int64(len(p)) > rf.maxSize {
		if err := rf.rotateLocked(); err != nil {
			return 0, err
		}
	}
	n, err := rf.file.Write(p)
	rf.size += int64(n)
	return n, err
}

func (rf *rotatingFile) rotateLocked() error {
	if err := rf.file.Close(); err != nil {
		// Keep going: the file must be reopened even if close reported an error.
		rf.file = nil
	}
	rf.file = nil

	backup := func(i int) string { return rf.path + "." + strconv.Itoa(i) }
	if rf.maxFiles <= 1 {
		if err := os.Remove(rf.path); err != nil && !os.IsNotExist(err) {
			_ = rf.openLocked()
			return fmt.Errorf("logging: remove old log: %w", err)
		}
	} else {
		oldest := backup(rf.maxFiles - 1)
		if err := os.Remove(oldest); err != nil && !os.IsNotExist(err) {
			_ = rf.openLocked()
			return fmt.Errorf("logging: remove oldest log: %w", err)
		}
		for i := rf.maxFiles - 2; i >= 1; i-- {
			if err := os.Rename(backup(i), backup(i+1)); err != nil && !os.IsNotExist(err) {
				_ = rf.openLocked()
				return fmt.Errorf("logging: rotate log: %w", err)
			}
		}
		if err := os.Rename(rf.path, backup(1)); err != nil && !os.IsNotExist(err) {
			_ = rf.openLocked()
			return fmt.Errorf("logging: rotate active log: %w", err)
		}
	}
	if err := rf.openLocked(); err != nil {
		return fmt.Errorf("logging: reopen log: %w", err)
	}
	// Best-effort directory durability so rotated names survive power loss.
	if d, err := os.Open(filepath.Dir(rf.path)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func (rf *rotatingFile) Close() error {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	if rf.closed {
		return nil
	}
	rf.closed = true
	if rf.file == nil {
		return nil
	}
	err := rf.file.Close()
	rf.file = nil
	return err
}
