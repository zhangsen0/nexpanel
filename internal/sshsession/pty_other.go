//go:build !linux

package sshsession

import (
	"errors"
	"os"
)

func openPTY() (*os.File, *os.File, error) {
	return nil, nil, errors.New("当前平台不支持 PTY 终端")
}

func setWinsize(_ *os.File, _, _ int) error {
	return errors.New("当前平台不支持 PTY 终端")
}
