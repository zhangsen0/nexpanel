// Package sshsession provides audited interactive SSH terminal sessions for
// the ssh.session host capability. On Linux it runs the system OpenSSH client
// attached to a real PTY; credentials live only in core memory for the life of
// a session and are never written to plugin storage or returned to callers.
package sshsession

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

const (
	maxSessions       = 16
	maxSessionsPerOwn = 4
	maxBufferBytes    = 1 << 20
	maxWriteBytes     = 64 << 10
	maxReadBytes      = 64 << 10
	idleTimeout       = 30 * time.Minute
)

type session struct {
	id          string
	ownerPlugin string
	ownerUser   string
	mu          sync.Mutex
	buf         bytes.Buffer
	closed      bool
	exitCode    int
	closeReason string
	notify      chan struct{}
	ptmx        *os.File
	cmd         *exec.Cmd
	tmpDir      string
	lastUsed    time.Time
	closedAt    time.Time
	closeOnce   sync.Once
	cols        int
	rows        int
}

type Manager struct {
	mu       sync.Mutex
	sessions map[string]*session
	seq      uint64
}

func New() *Manager { return &Manager{sessions: make(map[string]*session)} }

func (m *Manager) Invoke(ctx context.Context, ownerPlugin, ownerUser, operation string, args map[string]any) (any, *errs.Error) {
	if args == nil {
		args = map[string]any{}
	}
	m.cleanup()
	switch operation {
	case "open":
		return m.open(ctx, ownerPlugin, ownerUser, args)
	case "write":
		s, e := m.getOwned(ownerPlugin, ownerUser, strArg(args, "session_id"))
		if e != nil {
			return nil, e
		}
		return s.write(args)
	case "read":
		s, e := m.getOwned(ownerPlugin, ownerUser, strArg(args, "session_id"))
		if e != nil {
			return nil, e
		}
		return s.read(args)
	case "resize":
		s, e := m.getOwned(ownerPlugin, ownerUser, strArg(args, "session_id"))
		if e != nil {
			return nil, e
		}
		return s.resize(args)
	case "close":
		id := strArg(args, "session_id")
		s, e := m.getOwned(ownerPlugin, ownerUser, id)
		if e != nil {
			return nil, e
		}
		s.terminate()
		m.mu.Lock()
		delete(m.sessions, id)
		m.mu.Unlock()
		return map[string]any{"session_id": id, "closed": true}, nil
	default:
		return nil, errs.Invalid("未知 SSH 会话操作")
	}
}

func (m *Manager) CloseAll() {
	m.mu.Lock()
	list := make([]*session, 0, len(m.sessions))
	for id, s := range m.sessions {
		list = append(list, s)
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	for _, s := range list {
		s.terminate()
	}
}

func (m *Manager) cleanup() {
	now := time.Now()
	var stale []*session
	m.mu.Lock()
	for id, s := range m.sessions {
		s.mu.Lock()
		closedLong := s.closed && now.Sub(s.closedAt) > 5*time.Minute
		idle := !s.closed && now.Sub(s.lastUsed) > idleTimeout
		s.mu.Unlock()
		if closedLong || idle {
			stale = append(stale, s)
			delete(m.sessions, id)
		}
	}
	m.mu.Unlock()
	for _, s := range stale {
		s.terminate()
	}
}

func (m *Manager) getOwned(plugin, user, id string) (*session, *errs.Error) {
	if strings.TrimSpace(id) == "" {
		return nil, errs.Invalid("session_id 不能为空")
	}
	m.mu.Lock()
	s := m.sessions[id]
	m.mu.Unlock()
	if s == nil || s.ownerPlugin != plugin || s.ownerUser != user {
		return nil, errs.New(errs.NotFound, "SSH 会话不存在或已关闭")
	}
	return s, nil
}

func (m *Manager) open(_ context.Context, plugin, user string, args map[string]any) (any, *errs.Error) {
	host := strings.TrimSpace(strArg(args, "host"))
	username := strings.TrimSpace(strArg(args, "username"))
	password := strArg(args, "password")
	privateKey := strArg(args, "private_key")
	passphrase := strArg(args, "passphrase")
	port := intArg(args, "port", 22)
	if port < 1 || port > 65535 {
		return nil, errs.Invalid("端口无效")
	}
	if host == "" || !validHost(host) {
		return nil, errs.Invalid("主机地址无效")
	}
	if username == "" || !validUser(username) {
		return nil, errs.Invalid("用户名无效")
	}
	if password == "" && strings.TrimSpace(privateKey) == "" {
		return nil, errs.Invalid("需要密码或私钥")
	}
	cols := clampInt(intArg(args, "cols", 120), 20, 400)
	rows := clampInt(intArg(args, "rows", 32), 5, 200)

	sshPath, err := findSSH()
	if err != nil {
		return nil, errs.New(errs.Unsupported, "系统未安装 OpenSSH 客户端")
	}
	m.mu.Lock()
	ownerCount := 0
	for _, s := range m.sessions {
		if s.ownerPlugin == plugin && s.ownerUser == user {
			ownerCount++
		}
	}
	if len(m.sessions) >= maxSessions || ownerCount >= maxSessionsPerOwn {
		m.mu.Unlock()
		return nil, errs.New(errs.RequestTooLarge, "SSH 会话数量已达上限，请先关闭空闲会话")
	}
	m.seq++
	id := "ssh-" + strconv.FormatUint(m.seq, 10)
	m.mu.Unlock()

	tmpDir, err := os.MkdirTemp("", "nexpanel-ssh-*")
	if err != nil {
		return nil, errs.Wrap(err)
	}
	cleanupTmp := func() { _ = os.RemoveAll(tmpDir) }
	knownHosts := filepath.Join(tmpDir, "known_hosts")
	sshArgs := []string{
		"-tt", "-p", strconv.Itoa(port),
		"-o", "StrictHostKeyChecking=accept-new",
		"-o", "UserKnownHostsFile=" + knownHosts,
		"-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "ConnectTimeout=12",
		"-o", "ServerAliveInterval=30",
		"-o", "ServerAliveCountMax=3",
		"-o", "NumberOfPasswordPrompts=1",
		"-o", "LogLevel=ERROR",
	}
	env := append(os.Environ(),
		"TERM=xterm-256color",
		"DISPLAY=nexpanel:0",
		"SSH_ASKPASS_REQUIRE=force",
		"LC_ALL=C.UTF-8",
	)
	askpassSecret := password
	if strings.TrimSpace(privateKey) != "" {
		keyPath := filepath.Join(tmpDir, "id_key")
		keyData := privateKey
		if !strings.HasSuffix(keyData, "\n") {
			keyData += "\n"
		}
		if err := os.WriteFile(keyPath, []byte(keyData), 0o600); err != nil {
			cleanupTmp()
			return nil, errs.Wrap(err)
		}
		sshArgs = append(sshArgs, "-i", keyPath, "-o", "IdentitiesOnly=yes",
			"-o", "PubkeyAuthentication=yes", "-o", "PreferredAuthentications=publickey",
			"-o", "PasswordAuthentication=no")
		if passphrase != "" {
			askpassSecret = passphrase
		} else {
			sshArgs = append(sshArgs, "-o", "BatchMode=yes")
		}
	} else {
		sshArgs = append(sshArgs, "-o", "PubkeyAuthentication=no",
			"-o", "PreferredAuthentications=password,keyboard-interactive")
	}
	if askpassSecret != "" {
		askpass := filepath.Join(tmpDir, "askpass.sh")
		script := "#!/bin/sh\nprintf '%s\\n' \"$NEXPANEL_SSH_SECRET\"\n"
		if err := os.WriteFile(askpass, []byte(script), 0o700); err != nil {
			cleanupTmp()
			return nil, errs.Wrap(err)
		}
		env = append(env, "SSH_ASKPASS="+askpass, "NEXPANEL_SSH_SECRET="+askpassSecret)
	}

	master, slave, err := openPTY()
	if err != nil {
		cleanupTmp()
		return nil, errs.New(errs.Unsupported, "无法创建 PTY 终端: "+err.Error())
	}
	if err := setWinsize(master, cols, rows); err != nil {
		master.Close()
		slave.Close()
		cleanupTmp()
		return nil, errs.Wrap(err)
	}
	sshArgs = append(sshArgs, username+"@"+host)
	cmd := exec.Command(sshPath, sshArgs...)
	cmd.Env = env
	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		master.Close()
		slave.Close()
		cleanupTmp()
		return nil, errs.Wrap(err)
	}
	_ = slave.Close()

	s := &session{
		id: id, ownerPlugin: plugin, ownerUser: user,
		notify: make(chan struct{}, 1), ptmx: master, cmd: cmd, tmpDir: tmpDir,
		lastUsed: time.Now(), cols: cols, rows: rows,
	}
	m.mu.Lock()
	m.sessions[id] = s
	m.mu.Unlock()

	go s.readLoop()
	go s.waitLoop()
	return map[string]any{
		"session_id": id, "host": host, "port": port, "username": username,
		"cols": cols, "rows": rows,
	}, nil
}

func (s *session) readLoop() {
	buf := make([]byte, 32*1024)
	for {
		n, err := s.ptmx.Read(buf)
		if n > 0 {
			s.mu.Lock()
			if s.buf.Len()+n > maxBufferBytes {
				// Drop oldest bytes to keep the terminal responsive on tiny VPS.
				drop := s.buf.Len() + n - maxBufferBytes
				old := s.buf.Bytes()
				s.buf.Reset()
				s.buf.Write(old[drop:])
			}
			s.buf.Write(buf[:n])
			s.lastUsed = time.Now()
			s.mu.Unlock()
			s.signal()
		}
		if err != nil {
			return
		}
	}
}

func (s *session) waitLoop() {
	err := s.cmd.Wait()
	code := 0
	reason := ""
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
			reason = ee.Error()
		} else {
			code = -1
			reason = err.Error()
		}
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.exitCode = code
	s.closeReason = reason
	s.closedAt = time.Now()
	s.mu.Unlock()
	// Give the reader a moment to drain remaining output, then close the PTY.
	time.Sleep(30 * time.Millisecond)
	_ = s.ptmx.Close()
	_ = os.RemoveAll(s.tmpDir)
	s.signal()
}

func (s *session) signal() {
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *session) write(args map[string]any) (any, *errs.Error) {
	data := strArg(args, "data")
	enc := strings.ToLower(strings.TrimSpace(strArg(args, "encoding")))
	var raw []byte
	if enc == "base64" {
		b, err := base64.StdEncoding.DecodeString(data)
		if err != nil {
			return nil, errs.Invalid("data 不是有效的 base64")
		}
		raw = b
	} else {
		raw = []byte(data)
	}
	if len(raw) > maxWriteBytes {
		return nil, errs.New(errs.RequestTooLarge, "单次终端输入超过 64KiB")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return map[string]any{"session_id": s.id, "closed": true, "exit_code": s.exitCode}, nil
	}
	if _, err := s.ptmx.Write(raw); err != nil {
		return nil, errs.New(errs.OSOperationFailed, "写入终端失败: "+err.Error())
	}
	s.lastUsed = time.Now()
	return map[string]any{"session_id": s.id, "written": len(raw)}, nil
}

func (s *session) read(args map[string]any) (any, *errs.Error) {
	timeout := time.Duration(clampInt(intArg(args, "timeout_ms", 1000), 0, 5000)) * time.Millisecond
	maxBytes := clampInt(intArg(args, "max_bytes", maxReadBytes), 1, maxReadBytes)
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		s.mu.Lock()
		if s.buf.Len() > 0 {
			n := s.buf.Len()
			if n > maxBytes {
				n = maxBytes
			}
			b := make([]byte, n)
			_, _ = s.buf.Read(b)
			s.lastUsed = time.Now()
			s.mu.Unlock()
			return map[string]any{
				"session_id": s.id, "data": string(b), "closed": false,
			}, nil
		}
		if s.closed {
			code := s.exitCode
			reason := s.closeReason
			s.mu.Unlock()
			return map[string]any{
				"session_id": s.id, "data": "", "closed": true,
				"exit_code": code, "reason": reason,
			}, nil
		}
		s.mu.Unlock()
		select {
		case <-s.notify:
		case <-deadline.C:
			return map[string]any{"session_id": s.id, "data": "", "closed": false}, nil
		}
	}
}

func (s *session) resize(args map[string]any) (any, *errs.Error) {
	cols := clampInt(intArg(args, "cols", s.cols), 20, 400)
	rows := clampInt(intArg(args, "rows", s.rows), 5, 200)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return map[string]any{"session_id": s.id, "closed": true}, nil
	}
	if err := setWinsize(s.ptmx, cols, rows); err != nil {
		return nil, errs.Wrap(err)
	}
	s.cols, s.rows = cols, rows
	s.lastUsed = time.Now()
	return map[string]any{"session_id": s.id, "cols": cols, "rows": rows}, nil
}

func (s *session) terminate() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		closed := s.closed
		s.mu.Unlock()
		if !closed {
			// SIGHUP to the session process group mirrors closing a real terminal.
			if s.cmd.Process != nil {
				_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGHUP)
			}
			go func() {
				time.Sleep(500 * time.Millisecond)
				if s.cmd.Process != nil {
					_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGKILL)
				}
				_ = s.ptmx.Close()
			}()
		}
	})
}

func findSSH() (string, error) {
	if p, err := exec.LookPath("ssh"); err == nil {
		return p, nil
	}
	for _, p := range []string{"/usr/bin/ssh", "/usr/local/bin/ssh"} {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", fmt.Errorf("ssh client not found")
}

func validHost(h string) bool {
	if len(h) > 255 || strings.HasPrefix(h, "-") {
		return false
	}
	for _, r := range h {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '.' || r == '-' || r == '_' || r == ':' || r == '[' || r == ']' {
			continue
		}
		return false
	}
	return true
}

func validUser(u string) bool {
	if len(u) > 128 || strings.HasPrefix(u, "-") {
		return false
	}
	for _, r := range u {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '.' || r == '-' || r == '_' || r == '@' {
			continue
		}
		return false
	}
	return true
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func strArg(args map[string]any, key string) string {
	if v, ok := args[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func intArg(args map[string]any, key string, def int) int {
	v, ok := args[key]
	if !ok {
		return def
	}
	switch t := v.(type) {
	case float64:
		return int(t)
	case int:
		return t
	case int64:
		return int(t)
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(t)); err == nil {
			return n
		}
	}
	return def
}
