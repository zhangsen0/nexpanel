//go:build windows

package bootstrap

import (
	"os"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

// Lock is a simple exclusive-create lock file on Windows.
type Lock struct {
	f    *os.File
	path string
}

func Acquire(path string) (*Lock, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return nil, errs.New(errs.Conflict, "已有另一个 NexPanel 进程在运行")
		}
		return nil, errs.Wrap(err)
	}
	_, _ = f.WriteString("locked\n")
	return &Lock{f: f, path: path}, nil
}

func (l *Lock) Release() {
	if l == nil || l.f == nil {
		return
	}
	_ = l.f.Close()
	_ = os.Remove(l.path)
	l.f = nil
}
