//go:build linux

package stream

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

func doTransferRequest(t *testing.T, serverURL, method, path string, body io.Reader) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, serverURL+path, body)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp, data
}

func errorCodeFromBody(t *testing.T, body []byte) string {
	t.Helper()
	var parsed struct {
		OK    bool `json:"ok"`
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("response is not JSON: %v: %q", err, body)
	}
	if parsed.OK {
		t.Fatalf("error response claims ok: %q", body)
	}
	return parsed.Error.Code
}

func checkCORS(t *testing.T, header http.Header) {
	t.Helper()
	if got := header.Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want *", got)
	}
	methods := header.Get("Access-Control-Allow-Methods")
	for _, m := range []string{"GET", "PUT", "OPTIONS"} {
		if !strings.Contains(methods, m) {
			t.Fatalf("Access-Control-Allow-Methods %q missing %s", methods, m)
		}
	}
	if header.Get("Access-Control-Allow-Credentials") != "" {
		t.Fatal("CORS must not allow credentials for bearer-token URLs")
	}
}

func TestTransferDownload(t *testing.T) {
	env := newEnv(t, Options{})
	big := makePattern(5*1024*1024 + 321)
	env.writeFile("/files/big.bin", big)
	env.writeFile("/files/vanish.bin", []byte("temporary"))

	create := env.mustInvoke("filesystem.transfer", "create_download", map[string]any{
		"path": "/files/big.bin", "expires_in_seconds": 60,
	})
	if create["ok"] != true || create["method"] != "GET" {
		t.Fatalf("create_download = %#v", create)
	}
	token, _ := create["token"].(string)
	url, _ := create["url"].(string)
	if token == "" || url != "/api/v1/transfers/"+token {
		t.Fatalf("token/url = %q %q", token, url)
	}
	if _, err := time.Parse(time.RFC3339Nano, create["expires_at"].(string)); err != nil {
		t.Fatalf("expires_at is not RFC3339: %v", err)
	}

	srv := httptest.NewServer(env.svc)
	defer srv.Close()

	resp, body := doTransferRequest(t, srv.URL, http.MethodGet, url, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET status = %d body=%s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/octet-stream" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if cl := resp.Header.Get("Content-Length"); cl != strconv.Itoa(len(big)) {
		t.Fatalf("Content-Length = %q, want %d", cl, len(big))
	}
	if !bytes.Equal(body, big) {
		t.Fatalf("download body mismatch: got %d want %d", len(body), len(big))
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, `filename="big.bin"`) {
		t.Fatalf("Content-Disposition = %q", cd)
	}
	checkCORS(t, resp.Header)

	// Download tokens are reusable until they expire.
	resp2, body2 := doTransferRequest(t, srv.URL, http.MethodGet, url, nil)
	if resp2.StatusCode != http.StatusOK || !bytes.Equal(body2, big) {
		t.Fatalf("second GET status=%d len=%d", resp2.StatusCode, len(body2))
	}

	// Tampering with the token is rejected without leaking it.
	tampered := flipTokenChar(token)
	resp, body = doTransferRequest(t, srv.URL, http.MethodGet, "/api/v1/transfers/"+tampered, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("tampered token status = %d, want 404", resp.StatusCode)
	}
	if errorCodeFromBody(t, body) != errs.NotFound {
		t.Fatalf("tampered token error code = %s", errorCodeFromBody(t, body))
	}
	if strings.Contains(string(body), token) || strings.Contains(string(body), tampered) {
		t.Fatal("error response leaked the transfer token")
	}

	// Expired tokens are rejected.
	now := time.Now()
	env.svc.now = func() time.Time { return now }
	expiring := env.mustInvoke("filesystem.transfer", "create_download", map[string]any{
		"path": "/files/big.bin", "expires_in_seconds": 30,
	})
	expToken := expiring["token"].(string)
	now = now.Add(31 * time.Second)
	resp, body = doTransferRequest(t, srv.URL, http.MethodGet, expiring["url"].(string), nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expired token status = %d, want 403", resp.StatusCode)
	}
	if errorCodeFromBody(t, body) != errs.PermissionDenied {
		t.Fatalf("expired token error code = %s", errorCodeFromBody(t, body))
	}
	if strings.Contains(string(body), expToken) {
		t.Fatal("expired-token error leaked the token")
	}
	env.svc.now = time.Now

	// Missing file and malformed tokens.
	vanishing := env.mustInvoke("filesystem.transfer", "create_download", map[string]any{
		"path": "/files/vanish.bin",
	})
	if err := os.Remove(env.hostPath("/files/vanish.bin")); err != nil {
		t.Fatalf("remove vanish file: %v", err)
	}
	resp, body = doTransferRequest(t, srv.URL, http.MethodGet, vanishing["url"].(string), nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing file status = %d body=%s", resp.StatusCode, body)
	}
	for _, badPath := range []string{"/api/v1/transfers/", "/api/v1/transfers/not-a-token", "/api/v1/transfers/a/b"} {
		resp, body = doTransferRequest(t, srv.URL, http.MethodGet, badPath, nil)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s status = %d body=%s", badPath, resp.StatusCode, body)
		}
	}

	// Method and direction checks.
	resp, body = doTransferRequest(t, srv.URL, http.MethodPost, url, nil)
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d body=%s", resp.StatusCode, body)
	}
	if resp.Header.Get("Allow") == "" {
		t.Fatal("405 response missing Allow header")
	}
	resp, body = doTransferRequest(t, srv.URL, http.MethodPut, url, bytes.NewReader([]byte("x")))
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("PUT on download token status = %d body=%s", resp.StatusCode, body)
	}
	uploadTokenRes := env.mustInvoke("filesystem.transfer", "create_upload", map[string]any{
		"path": "/files/not-written.bin",
	})
	resp, body = doTransferRequest(t, srv.URL, http.MethodGet, uploadTokenRes["url"].(string), nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("GET on upload token status = %d body=%s", resp.StatusCode, body)
	}
	// OPTIONS preflight succeeds without a valid session.
	req, _ := http.NewRequest(http.MethodOptions, srv.URL+url, nil)
	optResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("OPTIONS: %v", err)
	}
	optResp.Body.Close()
	if optResp.StatusCode != http.StatusNoContent {
		t.Fatalf("OPTIONS status = %d", optResp.StatusCode)
	}
	checkCORS(t, optResp.Header)
	if h := optResp.Header.Get("Access-Control-Allow-Headers"); !strings.Contains(h, "Content-Type") {
		t.Fatalf("Access-Control-Allow-Headers = %q", h)
	}
}

func TestTransferUpload(t *testing.T) {
	env := newEnv(t, Options{})
	big := makePattern(5*1024*1024 + 654)
	env.mkdir("/up")
	srv := httptest.NewServer(env.svc)
	defer srv.Close()

	create := env.mustInvoke("filesystem.transfer", "create_upload", map[string]any{
		"path": "/up/big.bin", "mode": 0o600, "expires_in_seconds": 60,
	})
	if create["ok"] != true || create["method"] != "PUT" {
		t.Fatalf("create_upload = %#v", create)
	}
	token := create["token"].(string)
	url := create["url"].(string)
	if url != "/api/v1/transfers/"+token {
		t.Fatalf("url = %q", url)
	}

	resp, body := doTransferRequest(t, srv.URL, http.MethodPut, url, bytes.NewReader(big))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload status = %d body=%s", resp.StatusCode, body)
	}
	checkCORS(t, resp.Header)
	var uploaded struct {
		OK    bool   `json:"ok"`
		Path  string `json:"path"`
		Bytes int64  `json:"bytes"`
	}
	if err := json.Unmarshal(body, &uploaded); err != nil {
		t.Fatalf("upload response JSON: %v: %s", err, body)
	}
	if !uploaded.OK || uploaded.Path != "/up/big.bin" || uploaded.Bytes != int64(len(big)) {
		t.Fatalf("upload response = %#v", uploaded)
	}
	if got := env.readFile("/up/big.bin"); !bytes.Equal(got, big) {
		t.Fatalf("uploaded file mismatch: got %d want %d", len(got), len(big))
	}
	if st, err := os.Stat(env.hostPath("/up/big.bin")); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("uploaded mode: %v %v", st, err)
	}

	// Upload tokens are one-time.
	resp, body = doTransferRequest(t, srv.URL, http.MethodPut, url, bytes.NewReader([]byte("second")))
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("reused upload token status = %d body=%s", resp.StatusCode, body)
	}
	if errorCodeFromBody(t, body) != errs.PermissionDenied {
		t.Fatalf("reuse error code = %s", errorCodeFromBody(t, body))
	}
	if strings.Contains(string(body), token) {
		t.Fatal("one-time token error leaked the token")
	}
	if got := env.readFile("/up/big.bin"); !bytes.Equal(got, big) {
		t.Fatal("second upload modified the file")
	}

	t.Run("overwrite controls", func(t *testing.T) {
		env.writeFile("/up/existing.bin", []byte("old"))
		createRes := env.mustInvoke("filesystem.transfer", "create_upload", map[string]any{
			"path": "/up/existing.bin", "overwrite": false,
		})
		resp, body := doTransferRequest(t, srv.URL, http.MethodPut, createRes["url"].(string), bytes.NewReader([]byte("new")))
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("overwrite=false status = %d body=%s", resp.StatusCode, body)
		}
		if errorCodeFromBody(t, body) != errs.Conflict {
			t.Fatalf("overwrite=false error code = %s", errorCodeFromBody(t, body))
		}
		if got := env.readFile("/up/existing.bin"); string(got) != "old" {
			t.Fatalf("existing file changed: %q", got)
		}
		// The rejected attempt still consumed the one-time token.
		resp, _ = doTransferRequest(t, srv.URL, http.MethodPut, createRes["url"].(string), bytes.NewReader([]byte("new")))
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("conflicted token reuse status = %d", resp.StatusCode)
		}

		createRes = env.mustInvoke("filesystem.transfer", "create_upload", map[string]any{
			"path": "/up/existing.bin", "overwrite": true,
		})
		resp, body = doTransferRequest(t, srv.URL, http.MethodPut, createRes["url"].(string), bytes.NewReader([]byte("new")))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("overwrite=true status = %d body=%s", resp.StatusCode, body)
		}
		if got := env.readFile("/up/existing.bin"); string(got) != "new" {
			t.Fatalf("overwrite content = %q", got)
		}

		// Existing directories and symlinks are not overwritten.
		env.mkdir("/up/adir")
		createRes = env.mustInvoke("filesystem.transfer", "create_upload", map[string]any{
			"path": "/up/adir", "overwrite": true,
		})
		resp, _ = doTransferRequest(t, srv.URL, http.MethodPut, createRes["url"].(string), bytes.NewReader([]byte("x")))
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("upload to directory status = %d", resp.StatusCode)
		}
		env.symlink("/up/existing.bin", "/up/link")
		createRes = env.mustInvoke("filesystem.transfer", "create_upload", map[string]any{
			"path": "/up/link", "overwrite": true,
		})
		resp, _ = doTransferRequest(t, srv.URL, http.MethodPut, createRes["url"].(string), bytes.NewReader([]byte("x")))
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("upload to symlink status = %d", resp.StatusCode)
		}
	})

	t.Run("size limits", func(t *testing.T) {
		createRes := env.mustInvoke("filesystem.transfer", "create_upload", map[string]any{
			"path": "/up/limited.bin", "max_bytes": 1024,
		})
		resp, body := doTransferRequest(t, srv.URL, http.MethodPut, createRes["url"].(string), bytes.NewReader(make([]byte, 2048)))
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized upload status = %d body=%s", resp.StatusCode, body)
		}
		if errorCodeFromBody(t, body) != errs.RequestTooLarge {
			t.Fatalf("oversized upload error code = %s", errorCodeFromBody(t, body))
		}
		if env.exists("/up/limited.bin") {
			t.Fatal("oversized upload committed a file")
		}
		// A rejected oversized upload still consumed its one-time token.
		resp, _ = doTransferRequest(t, srv.URL, http.MethodPut, createRes["url"].(string), bytes.NewReader([]byte("small")))
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("oversized token reuse status = %d", resp.StatusCode)
		}

		// Unknown Content-Length (chunked request) is enforced against actual bytes.
		createRes = env.mustInvoke("filesystem.transfer", "create_upload", map[string]any{
			"path": "/up/chunked-limited.bin", "max_bytes": 2048,
		})
		hiddenLen := struct{ io.Reader }{bytes.NewReader(make([]byte, 4096))}
		resp, body = doTransferRequest(t, srv.URL, http.MethodPut, createRes["url"].(string), hiddenLen)
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("chunked oversized upload status = %d body=%s", resp.StatusCode, body)
		}
		if env.exists("/up/chunked-limited.bin") {
			t.Fatal("chunked oversized upload committed a file")
		}

		// Exactly the limit succeeds.
		createRes = env.mustInvoke("filesystem.transfer", "create_upload", map[string]any{
			"path": "/up/exact.bin", "max_bytes": 2048,
		})
		exact := makePattern(2048)
		resp, body = doTransferRequest(t, srv.URL, http.MethodPut, createRes["url"].(string), bytes.NewReader(exact))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("exact-size upload status = %d body=%s", resp.StatusCode, body)
		}
		if got := env.readFile("/up/exact.bin"); !bytes.Equal(got, exact) {
			t.Fatal("exact-size upload content mismatch")
		}
	})

	t.Run("expiry and tampering", func(t *testing.T) {
		now := time.Now()
		env.svc.now = func() time.Time { return now }
		createRes := env.mustInvoke("filesystem.transfer", "create_upload", map[string]any{
			"path": "/up/expired.bin", "expires_in_seconds": 30,
		})
		now = now.Add(31 * time.Second)
		resp, body := doTransferRequest(t, srv.URL, http.MethodPut, createRes["url"].(string), bytes.NewReader([]byte("late")))
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expired upload status = %d body=%s", resp.StatusCode, body)
		}
		if env.exists("/up/expired.bin") {
			t.Fatal("expired upload created a file")
		}
		env.svc.now = time.Now

		createRes = env.mustInvoke("filesystem.transfer", "create_upload", map[string]any{
			"path": "/up/tamper.bin",
		})
		token := createRes["token"].(string)
		tampered := flipTokenChar(token)
		resp, body = doTransferRequest(t, srv.URL, http.MethodPut, "/api/v1/transfers/"+tampered, bytes.NewReader([]byte("x")))
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("tampered upload status = %d body=%s", resp.StatusCode, body)
		}
		if env.exists("/up/tamper.bin") {
			t.Fatal("tampered upload created a file")
		}
		if strings.Contains(string(body), token) || strings.Contains(string(body), tampered) {
			t.Fatal("tampered upload error leaked the token")
		}
	})
}

func TestTransferInvalidArgs(t *testing.T) {
	env := newEnv(t, Options{MaxTransferBytes: 10 * 1024 * 1024})
	env.writeFile("/file.bin", []byte("x"))
	env.mkdir("/dir")
	env.symlink("/file.bin", "/link")

	cases := []struct {
		op   string
		args map[string]any
		code string
	}{
		{"create_download", map[string]any{}, errs.InvalidArgument},
		{"create_download", map[string]any{"path": "/dir"}, errs.InvalidArgument},
		{"create_download", map[string]any{"path": "/link"}, errs.PermissionDenied},
		{"create_download", map[string]any{"path": "/forbidden/file"}, errs.PermissionDenied},
		{"create_download", map[string]any{"path": "/missing"}, errs.NotFound},
		{"create_download", map[string]any{"path": "/file.bin", "expires_in_seconds": 0}, errs.InvalidArgument},
		{"create_download", map[string]any{"path": "/file.bin", "expires_in_seconds": -5}, errs.InvalidArgument},
		{"create_download", map[string]any{"path": "/file.bin", "expires_in_seconds": "60"}, errs.InvalidArgument},
		{"create_upload", map[string]any{}, errs.InvalidArgument},
		{"create_upload", map[string]any{"path": "/"}, errs.InvalidArgument},
		{"create_upload", map[string]any{"path": "/forbidden/x"}, errs.PermissionDenied},
		{"create_upload", map[string]any{"path": "/x", "mode": 0o1000}, errs.InvalidArgument},
		{"create_upload", map[string]any{"path": "/x", "mode": "0644"}, errs.InvalidArgument},
		{"create_upload", map[string]any{"path": "/x", "overwrite": "yes"}, errs.InvalidArgument},
		{"create_upload", map[string]any{"path": "/x", "max_bytes": 0}, errs.InvalidArgument},
		{"create_upload", map[string]any{"path": "/x", "max_bytes": -1}, errs.InvalidArgument},
		{"create_upload", map[string]any{"path": "/x", "expires_in_seconds": 0}, errs.InvalidArgument},
		{"bogus", map[string]any{}, errs.InvalidArgument},
	}
	for _, tc := range cases {
		er := env.mustErr("filesystem.transfer", tc.op, tc.args)
		if er.Code != tc.code {
			t.Errorf("%s %v code = %s, want %s", tc.op, tc.args, er.Code, tc.code)
		}
	}

	// TTL requests above the configured maximum are clamped, not rejected.
	res := env.mustInvoke("filesystem.transfer", "create_download", map[string]any{
		"path": "/file.bin", "expires_in_seconds": 999999,
	})
	expires, err := time.Parse(time.RFC3339Nano, res["expires_at"].(string))
	if err != nil {
		t.Fatalf("parse expires_at: %v", err)
	}
	if d := time.Until(expires); d > env.svc.opts.TransferTTL+time.Second {
		t.Fatalf("token TTL %s exceeds configured %s", d, env.svc.opts.TransferTTL)
	}
}

func flipTokenChar(token string) string {
	if token == "" {
		return "x"
	}
	last := token[len(token)-1]
	replacement := byte('A')
	if last == 'A' {
		replacement = 'B'
	}
	return token[:len(token)-1] + string(replacement)
}
