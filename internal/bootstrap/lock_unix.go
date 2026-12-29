//go:build !windows

package bootstrap

import (
	"errors"
	"os"
	"syscall"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

// Lock is an exclusive, non-blocking OS process lock.
type Lock struct {
	f    *os.File
	path string
}

// Acquire takes an exclusive advisory lock. It never waits.
func Acquire(path string) (*Lock, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, errs.New(errs.Conflict, "已有另一个 NexPanel 进程在运行")
		}
		return nil, errs.Wrap(err)
	}
	_ = f.Truncate(0)
	_, _ = f.WriteString("locked\n")
	return &Lock{f: f, path: path}, nil
}

func (l *Lock) Release() {
	if l == nil || l.f == nil {
		return
	}
	_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	_ = l.f.Close()
	_ = os.Remove(l.path)
	l.f = nil
}
