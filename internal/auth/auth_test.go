package auth

import (
	"testing"
	"time"

	"github.com/zhangsen0/nexpanel/internal/rbac"
	"github.com/zhangsen0/nexpanel/internal/storage"
)

func newTestManager(t *testing.T) (*Manager, *storage.Store) {
	t.Helper()
	st, err := storage.Open(t.TempDir(), storage.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return NewManager(st, Options{PBKDF2Iterations: 1000}), st
}

func TestBootstrapAndSession(t *testing.T) {
	m, _ := newTestManager(t)
	if !m.FirstRun() {
		t.Fatal("fresh store should be first run")
	}
	m.SetBootstrapToken("one-time-secret")
	if _, err := m.ConsumeBootstrap("wrong", "admin", "password123"); err == nil {
		t.Fatal("wrong token accepted")
	}
	rec, err := m.ConsumeBootstrap("one-time-secret", "admin", "password123")
	if err != nil || rec.Role != rbac.RoleOwner {
		t.Fatalf("bootstrap failed: %v", err)
	}
	if _, err := m.ConsumeBootstrap("one-time-secret", "admin2", "password123"); err == nil {
		t.Fatal("bootstrap token must be single use")
	}
	if m.FirstRun() {
		t.Fatal("first run should be false")
	}
	token, sess, err := m.Authenticate("127.0.0.1", "admin", "password123", "")
	if err != nil {
		t.Fatalf("auth failed: %v", err)
	}
	if sess.CSRF == "" || sess.User.Username != "admin" {
		t.Fatal("session missing fields")
	}
	got, ok := m.Lookup(token)
	if !ok || got.User.Role != rbac.RoleOwner {
		t.Fatal("lookup failed")
	}
	m.Logout(token)
	if _, ok := m.Lookup(token); ok {
		t.Fatal("logout did not revoke")
	}
}

func TestLoginRateLimit(t *testing.T) {
	m, _ := newTestManager(t)
	if _, err := m.CreateUser("admin", "password123", rbac.RoleOwner); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if _, _, err := m.Authenticate("1.2.3.4", "admin", "bad-password", ""); err == nil {
			t.Fatal("bad password accepted")
		}
	}
	if _, _, err := m.Authenticate("1.2.3.4", "admin", "password123", ""); err == nil {
		t.Fatal("account should be locked")
	}
	// A different source is independent.
	if _, _, err := m.Authenticate("5.6.7.8", "admin", "password123", ""); err != nil {
		t.Fatalf("unrelated source locked: %v", err)
	}
}

func TestRoleChangeRevokesSessions(t *testing.T) {
	m, _ := newTestManager(t)
	if _, err := m.CreateUser("admin", "password123", rbac.RoleOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateUser("other-owner", "password123", rbac.RoleOwner); err != nil {
		t.Fatal(err)
	}
	token, _, err := m.Authenticate("local", "admin", "password123", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetRole("admin", rbac.RoleAuditor); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Lookup(token); ok {
		t.Fatal("session should be revoked after role change")
	}
}

func TestPasswordAndTOTP(t *testing.T) {
	hash, err := HashPassword("password123", 1000)
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyPassword("password123", hash) || VerifyPassword("wrong", hash) {
		t.Fatal("password hash verification failed")
	}
	// RFC 6238 SHA1 test secret and code at T=59s.
	if !VerifyTOTP("GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", "287082", time.Unix(59, 0)) {
		t.Fatal("TOTP verification failed")
	}
	if VerifyTOTP("GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", "000000", time.Unix(59, 0)) {
		t.Fatal("invalid TOTP accepted")
	}
}

func TestDisabledOwnerProtected(t *testing.T) {
	m, _ := newTestManager(t)
	if _, err := m.CreateUser("owner", "password123", rbac.RoleOwner); err != nil {
		t.Fatal(err)
	}
	if err := m.SetDisabled("owner", true); err == nil {
		t.Fatal("last owner must not be disabled")
	}
	if err := m.DeleteUser("owner"); err == nil {
		t.Fatal("last owner must not be deleted")
	}
}
