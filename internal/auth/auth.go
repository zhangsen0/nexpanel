// Package auth manages local users, PBKDF2 password hashes, login rate
// limiting and in-memory sessions with CSRF tokens and idle expiry.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/rbac"
	"github.com/zhangsen0/nexpanel/internal/storage"
)

const usersNS = "core.users"

type UserRecord struct {
	rbac.User
	PasswordHash string    `json:"password_hash"`
	TOTPSecret   string    `json:"totp_secret,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// PublicUser is the safe projection returned to HTTP clients.
type PublicUser struct {
	Username    string    `json:"username"`
	DisplayName string    `json:"display_name,omitempty"`
	Role        rbac.Role `json:"role"`
	Disabled    bool      `json:"disabled"`
	ExtraCaps   []string  `json:"extra_capabilities,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (r *UserRecord) Public() PublicUser {
	return PublicUser{
		Username: r.Username, DisplayName: r.DisplayName, Role: r.Role,
		Disabled: r.Disabled, ExtraCaps: append([]string(nil), r.ExtraCaps...),
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

type Options struct {
	IdleTimeout      time.Duration
	AbsoluteTimeout  time.Duration
	PBKDF2Iterations int
	MaxLoginFailures int
	LoginLockout     time.Duration
	Now              func() time.Time
}

type Session struct {
	TokenHash string
	User      rbac.User
	CSRF      string
	CreatedAt time.Time
	LastSeen  time.Time
	Source    string
}

type Manager struct {
	st   *storage.Store
	opts Options

	mu        sync.Mutex
	sessions  map[string]*Session
	failures  map[string]*failureBar
	bootstrap string // sha256 hex of one-time token
}

type failureBar struct {
	count int
	until time.Time
}

var usernameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{1,63}$`)

// NewManager builds an auth manager. It does not create a default user.
func NewManager(st *storage.Store, opts Options) *Manager {
	if opts.IdleTimeout <= 0 {
		opts.IdleTimeout = 30 * time.Minute
	}
	if opts.AbsoluteTimeout <= 0 {
		opts.AbsoluteTimeout = 12 * time.Hour
	}
	if opts.PBKDF2Iterations <= 0 {
		opts.PBKDF2Iterations = 210_000
	}
	if opts.MaxLoginFailures <= 0 {
		opts.MaxLoginFailures = 5
	}
	if opts.LoginLockout <= 0 {
		opts.LoginLockout = 5 * time.Minute
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Manager{
		st: st, opts: opts, sessions: map[string]*Session{}, failures: map[string]*failureBar{},
	}
}

// SetBootstrapToken enables one-time owner creation with the supplied token.
func (m *Manager) SetBootstrapToken(token string) {
	if token == "" {
		m.mu.Lock()
		m.bootstrap = ""
		m.mu.Unlock()
		return
	}
	sum := sha256.Sum256([]byte(token))
	m.mu.Lock()
	m.bootstrap = hex.EncodeToString(sum[:])
	m.mu.Unlock()
}

// FirstRun reports whether no user exists.
func (m *Manager) FirstRun() bool {
	items, err := m.st.List(usersNS, "")
	return err == nil && len(items) == 0
}

// CreateUser is used by the CLI and by the one-time bootstrap flow. It
// requires a valid fixed role and a password of at least 8 characters.
func (m *Manager) CreateUser(username, password string, role rbac.Role) (*UserRecord, error) {
	if !usernameRe.MatchString(username) {
		return nil, errs.Invalid("用户名只能包含字母、数字、下划线、点和连字符（2-64 位）")
	}
	if len(password) < 8 {
		return nil, errs.Invalid("密码至少需要 8 个字符")
	}
	if !rbac.ValidRole(role) {
		return nil, errs.Invalid("无效的角色")
	}
	if _, ok, _ := m.st.Get(usersNS, username); ok {
		return nil, errs.New(errs.Conflict, "用户已存在")
	}
	hash, err := HashPassword(password, m.opts.PBKDF2Iterations)
	if err != nil {
		return nil, errs.New(errs.Internal, "无法生成密码哈希")
	}
	now := m.opts.Now().UTC()
	rec := &UserRecord{
		User:         rbac.User{Username: username, Role: role},
		PasswordHash: hash, CreatedAt: now, UpdatedAt: now,
	}
	b, _ := json.Marshal(rec)
	if err := m.st.Put(usersNS, username, json.RawMessage(b)); err != nil {
		return nil, err
	}
	return rec, nil
}

// ConsumeBootstrap creates the first owner. The token is single use and only
// valid while no users exist.
func (m *Manager) ConsumeBootstrap(token, username, password string) (*UserRecord, error) {
	m.mu.Lock()
	expected := m.bootstrap
	m.mu.Unlock()
	if expected == "" {
		return nil, errs.New(errs.AuthRequired, "未配置引导令牌")
	}
	sum := sha256.Sum256([]byte(token))
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(expected)) != 1 {
		return nil, errs.New(errs.AuthInvalid, "引导令牌无效")
	}
	if !m.FirstRun() {
		m.SetBootstrapToken("")
		return nil, errs.New(errs.Conflict, "管理员已经初始化")
	}
	rec, err := m.CreateUser(username, password, rbac.RoleOwner)
	if err == nil {
		m.SetBootstrapToken("")
	}
	return rec, err
}

func (m *Manager) GetUser(username string) (*UserRecord, error) {
	raw, ok, err := m.st.Get(usersNS, username)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errs.New(errs.NotFound, "用户不存在")
	}
	var rec UserRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, errs.New(errs.StorageCorrupted, "用户记录损坏")
	}
	return &rec, nil
}

// ListUsers returns users sorted by username, without password hashes.
func (m *Manager) ListUsers() ([]PublicUser, error) {
	items, err := m.st.List(usersNS, "")
	if err != nil {
		return nil, err
	}
	out := make([]PublicUser, 0, len(items))
	for _, it := range items {
		var rec UserRecord
		if json.Unmarshal(it.Value, &rec) == nil {
			out = append(out, rec.Public())
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Username < out[j].Username })
	return out, nil
}

func (m *Manager) SaveUser(rec *UserRecord) error {
	if rec == nil || !usernameRe.MatchString(rec.Username) || !rbac.ValidRole(rec.Role) {
		return errs.Invalid("无效用户")
	}
	rec.UpdatedAt = m.opts.Now().UTC()
	b, _ := json.Marshal(rec)
	return m.st.Put(usersNS, rec.Username, json.RawMessage(b))
}

func (m *Manager) SetRole(username string, role rbac.Role) error {
	rec, err := m.GetUser(username)
	if err != nil {
		return err
	}
	if !rbac.ValidRole(role) {
		return errs.Invalid("无效的角色")
	}
	if rec.Role == rbac.RoleOwner && role != rbac.RoleOwner && m.ownerCount() <= 1 {
		return errs.New(errs.Conflict, "至少需要保留一个 Owner")
	}
	rec.Role = role
	if err := m.SaveUser(rec); err != nil {
		return err
	}
	m.revokeUserSessions(username)
	return nil
}

func (m *Manager) ownerCount() int {
	users, err := m.ListUsers()
	if err != nil {
		return 0
	}
	n := 0
	for _, u := range users {
		if u.Role == rbac.RoleOwner && !u.Disabled {
			n++
		}
	}
	return n
}

func (m *Manager) SetDisabled(username string, disabled bool) error {
	rec, err := m.GetUser(username)
	if err != nil {
		return err
	}
	if disabled && rec.Role == rbac.RoleOwner && m.ownerCount() <= 1 {
		return errs.New(errs.Conflict, "至少需要保留一个可用的 Owner")
	}
	rec.Disabled = disabled
	if err := m.SaveUser(rec); err != nil {
		return err
	}
	if disabled {
		m.revokeUserSessions(username)
	}
	return nil
}

func (m *Manager) ChangePassword(username, oldPassword, newPassword string) error {
	rec, err := m.GetUser(username)
	if err != nil {
		return err
	}
	if !VerifyPassword(oldPassword, rec.PasswordHash) {
		return errs.New(errs.AuthInvalid, "原密码错误")
	}
	if len(newPassword) < 8 {
		return errs.Invalid("密码至少需要 8 个字符")
	}
	hash, err := HashPassword(newPassword, m.opts.PBKDF2Iterations)
	if err != nil {
		return errs.New(errs.Internal, "无法生成密码哈希")
	}
	rec.PasswordHash = hash
	if err := m.SaveUser(rec); err != nil {
		return err
	}
	m.revokeUserSessions(username)
	return nil
}

// DeleteUser removes a user; the last owner cannot be deleted.
// ResetPassword sets a new password for an existing account on behalf of an
// administrator and revokes the account's active sessions.
func (m *Manager) ResetPassword(username, newPassword string) error {
	if len(newPassword) < 8 {
		return errs.Invalid("密码至少需要 8 个字符")
	}
	rec, err := m.GetUser(username)
	if err != nil {
		return err
	}
	hash, err := HashPassword(newPassword, m.opts.PBKDF2Iterations)
	if err != nil {
		return errs.New(errs.Internal, "无法生成密码哈希")
	}
	rec.PasswordHash = hash
	rec.UpdatedAt = m.opts.Now().UTC()
	if err := m.SaveUser(rec); err != nil {
		return err
	}
	m.revokeUserSessions(username)
	return nil
}

func (m *Manager) DeleteUser(username string) error {
	rec, err := m.GetUser(username)
	if err != nil {
		return err
	}
	if rec.Role == rbac.RoleOwner && m.ownerCount() <= 1 {
		return errs.New(errs.Conflict, "至少需要保留一个 Owner")
	}
	if err := m.st.Delete(usersNS, username); err != nil {
		return err
	}
	m.revokeUserSessions(username)
	return nil
}

// Authenticate verifies credentials and creates a session. It returns a
// random bearer token; only its hash is stored in memory.
func (m *Manager) Authenticate(source, username, password, totp string) (string, *Session, error) {
	if m.locked(source, username) {
		return "", nil, errs.New(errs.AuthRateLimited, "登录尝试过于频繁，请稍后再试")
	}
	rec, err := m.GetUser(username)
	if err != nil || rec.Disabled || !VerifyPassword(password, rec.PasswordHash) {
		m.recordFailure(source, username)
		return "", nil, errs.New(errs.AuthInvalid, "用户名或密码错误")
	}
	if rec.TOTPSecret != "" && !VerifyTOTP(rec.TOTPSecret, totp, m.opts.Now()) {
		m.recordFailure(source, username)
		return "", nil, errs.New(errs.AuthInvalid, "动态验证码错误")
	}
	m.clearFailures(source, username)
	token, err := randomToken(32)
	if err != nil {
		return "", nil, errs.New(errs.Internal, "无法创建会话")
	}
	csrf, err := randomToken(24)
	if err != nil {
		return "", nil, errs.New(errs.Internal, "无法创建 CSRF 令牌")
	}
	now := m.opts.Now()
	sess := &Session{
		TokenHash: hashToken(token), User: rec.User, CSRF: csrf,
		CreatedAt: now, LastSeen: now, Source: source,
	}
	m.mu.Lock()
	m.cleanupLocked(now)
	m.sessions[sess.TokenHash] = sess
	m.mu.Unlock()
	return token, sess, nil
}

// Lookup returns the session for a cookie token if it is still valid.
func (m *Manager) Lookup(token string) (*Session, bool) {
	if token == "" {
		return nil, false
	}
	now := m.opts.Now()
	key := hashToken(token)
	m.mu.Lock()
	defer m.mu.Unlock()
	sess, ok := m.sessions[key]
	if !ok {
		return nil, false
	}
	if now.Sub(sess.LastSeen) > m.opts.IdleTimeout || now.Sub(sess.CreatedAt) > m.opts.AbsoluteTimeout {
		delete(m.sessions, key)
		return nil, false
	}
	// Re-read the user on every request so disabling or role changes take
	// effect immediately.
	rec, err := m.GetUser(sess.User.Username)
	if err != nil || rec.Disabled {
		delete(m.sessions, key)
		return nil, false
	}
	sess.User = rec.User
	sess.LastSeen = now
	return sess, true
}

func (m *Manager) Logout(token string) {
	if token == "" {
		return
	}
	m.mu.Lock()
	delete(m.sessions, hashToken(token))
	m.mu.Unlock()
}

func (m *Manager) revokeUserSessions(username string) {
	m.mu.Lock()
	for k, s := range m.sessions {
		if s.User.Username == username {
			delete(m.sessions, k)
		}
	}
	m.mu.Unlock()
}

func (m *Manager) cleanupLocked(now time.Time) {
	for k, s := range m.sessions {
		if now.Sub(s.LastSeen) > m.opts.IdleTimeout || now.Sub(s.CreatedAt) > m.opts.AbsoluteTimeout {
			delete(m.sessions, k)
		}
	}
	for k, f := range m.failures {
		if !f.until.IsZero() && now.After(f.until) {
			delete(m.failures, k)
		}
		// Prevent unbounded failure-map growth from random usernames.
		if len(m.failures) > 10000 && f.count == 0 {
			delete(m.failures, k)
		}
	}
}

func (m *Manager) locked(source, username string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	f := m.failures[source+"|"+username]
	return f != nil && !f.until.IsZero() && m.opts.Now().Before(f.until)
}

func (m *Manager) recordFailure(source, username string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.opts.Now()
	key := source + "|" + username
	f := m.failures[key]
	if f == nil {
		f = &failureBar{}
		m.failures[key] = f
	}
	if !f.until.IsZero() && now.After(f.until) {
		f.count = 0
		f.until = time.Time{}
	}
	f.count++
	if f.count >= m.opts.MaxLoginFailures {
		f.until = now.Add(m.opts.LoginLockout)
		f.count = 0
	}
}

func (m *Manager) clearFailures(source, username string) {
	m.mu.Lock()
	delete(m.failures, source+"|"+username)
	m.mu.Unlock()
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Luhn is not relevant; keeping this file free of external dependencies is
// deliberate. The helpers below are used by tests and the CLI.
func ValidUsername(u string) bool { return usernameRe.MatchString(u) }
