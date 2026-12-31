// Package httpserver exposes the versioned HTTP API, the embedded panel shell
// and sandboxed plugin UI files. It performs authentication, CSRF, request
// limits and stable response envelopes, then delegates to the core.
package httpserver

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/zhangsen0/nexpanel/internal/audit"
	"github.com/zhangsen0/nexpanel/internal/auth"
	"github.com/zhangsen0/nexpanel/internal/capability"
	"github.com/zhangsen0/nexpanel/internal/core"
	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/hostapi"
	"github.com/zhangsen0/nexpanel/internal/rbac"
)

const sessionCookie = "np_session"

const transferPathPrefix = "/api/v1/transfers/"

type Server struct {
	app     *core.App
	static  fs.FS
	version string
	mux     *http.ServeMux
}

// New builds the HTTP server. The app must be initialized.
func New(app *core.App, static fs.FS, version string) *Server {
	s := &Server{app: app, static: static, version: version, mux: http.NewServeMux()}
	s.routes()
	return s
}

// Handler returns the middleware-wrapped HTTP handler.
func (s *Server) Handler() http.Handler {
	return s.commonMiddleware(s.mux)
}

func (s *Server) routes() {
	m := s.mux
	m.HandleFunc("GET /api/v1/bootstrap", s.handleBootstrap)
	m.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	m.HandleFunc("POST /api/v1/auth/bootstrap", s.handleBootstrapOwner)
	m.HandleFunc("GET /api/v1/auth/session", s.withAuth(s.handleSession))
	m.HandleFunc("POST /api/v1/auth/logout", s.withAuth(s.handleLogout))
	m.HandleFunc("POST /api/v1/auth/password", s.withAuth(s.handleChangePassword))

	// Signed large-file transfer endpoints authenticate with the transfer
	// token itself; they are intentionally registered outside session auth and
	// CSRF checks.
	m.HandleFunc("GET /api/v1/transfers/{token}", s.handleTransfer)
	m.HandleFunc("PUT /api/v1/transfers/{token}", s.handleTransfer)

	m.HandleFunc("GET /api/v1/navigation", s.withAuth(s.handleNavigation))
	m.HandleFunc("GET /api/v1/system/identity", s.withAuth(s.handleIdentity))
	m.HandleFunc("GET /api/v1/system/capabilities", s.withAuth(s.handleCapabilities))
	m.HandleFunc("GET /api/v1/system/metrics", s.withAuth(s.handleMetrics))
	m.HandleFunc("GET /api/v1/system/download-settings", s.withAuth(s.handleDownloadSettingsGet))
	m.HandleFunc("POST /api/v1/system/download-settings", s.withAuth(s.handleDownloadSettingsSave))
	m.HandleFunc("GET /api/v1/system/update/check", s.withAuth(s.handleUpdateCheck))
	m.HandleFunc("POST /api/v1/system/update/apply", s.withAuth(s.handleUpdateApply))

	m.HandleFunc("GET /api/v1/plugins", s.withAuth(s.handlePlugins))
	m.HandleFunc("POST /api/v1/plugins/upload", s.withAuth(s.handlePluginUpload))
	m.HandleFunc("GET /api/v1/plugins/{id}", s.withAuth(s.handlePluginGet))
	m.HandleFunc("POST /api/v1/plugins/{id}/invoke/{method}", s.withAuth(s.handlePluginInvoke))
	m.HandleFunc("POST /api/v1/plugins/{id}/enable", s.withAuth(s.handlePluginEnable))
	m.HandleFunc("POST /api/v1/plugins/{id}/disable", s.withAuth(s.handlePluginDisable))
	m.HandleFunc("POST /api/v1/plugins/{id}/rollback", s.withAuth(s.handlePluginRollback))
	m.HandleFunc("POST /api/v1/plugins/{id}/update", s.withAuth(s.handlePluginUpdate))
	m.HandleFunc("POST /api/v1/plugins/{id}/uninstall", s.withAuth(s.handlePluginUninstall))

	m.HandleFunc("GET /api/v1/tasks", s.withAuth(s.handleTasks))
	m.HandleFunc("GET /api/v1/tasks/{id}", s.withAuth(s.handleTaskGet))
	m.HandleFunc("POST /api/v1/tasks/{id}/cancel", s.withAuth(s.handleTaskCancel))
	m.HandleFunc("GET /api/v1/tasks/{id}/logs", s.withAuth(s.handleTaskLogs))

	m.HandleFunc("GET /api/v1/market/sources", s.withAuth(s.handleMarketSources))
	m.HandleFunc("POST /api/v1/market/sources", s.withAuth(s.handleMarketAddSource))
	m.HandleFunc("DELETE /api/v1/market/sources/{id}", s.withAuth(s.handleMarketRemoveSource))
	m.HandleFunc("POST /api/v1/market/refresh", s.withAuth(s.handleMarketRefresh))
	m.HandleFunc("GET /api/v1/market/plugins", s.withAuth(s.handleMarketPlugins))
	m.HandleFunc("POST /api/v1/market/plugins/{id}/install", s.withAuth(s.handleMarketInstall))

	m.HandleFunc("GET /api/v1/events/stream", s.withAuth(s.handleEvents))
	m.HandleFunc("GET /api/v1/audit", s.withAuth(s.handleAudit))
	m.HandleFunc("GET /api/v1/users", s.withAuth(s.handleUsers))
	m.HandleFunc("POST /api/v1/users", s.withAuth(s.handleUserCreate))
	m.HandleFunc("PATCH /api/v1/users/{username}", s.withAuth(s.handleUserUpdate))
	m.HandleFunc("DELETE /api/v1/users/{username}", s.withAuth(s.handleUserDelete))

	m.HandleFunc("GET /static/{path...}", s.handleStatic)
	m.HandleFunc("GET /plugins/{id}/ui/{path...}", s.handlePluginUI)
	m.HandleFunc("GET /plugins/{id}/assets/{path...}", s.handlePluginAsset)
	m.HandleFunc("GET /", s.handleShell)
}

// ---------- middleware ----------

type ctxKey string

const (
	ctxRequestID ctxKey = "request_id"
	ctxSession   ctxKey = "session"
)

func (s *Server) commonMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		reqID := randomID(12)
		if h := r.Header.Get("X-Request-Id"); h != "" && validReqID(h) {
			reqID = h
		}
		ctx := context.WithValue(r.Context(), ctxRequestID, reqID)
		ctx = context.WithValue(ctx, ctxMaxBody, s.app.Cfg.MaxJSONBodyBytes)
		r = r.WithContext(ctx)
		w.Header().Set("X-Request-ID", reqID)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if isHTTPSRequest(r) {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			for _, allowed := range s.app.Cfg.AllowedOrigins {
				if origin == allowed {
					w.Header().Set("Access-Control-Allow-Origin", origin)
					w.Header().Set("Vary", "Origin")
					w.Header().Set("Access-Control-Allow-Credentials", "true")
					w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-CSRF-Token, X-Request-Id")
					w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
					break
				}
			}
		}
		if r.Method == http.MethodOptions {
			if strings.HasPrefix(r.URL.Path, transferPathPrefix) {
				// CORS preflight headers for bearer-token transfer URLs come
				// from the stream service handler.
				s.handleTransfer(w, r)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		sw := &statusWriter{ResponseWriter: w, status: 200}
		defer func() {
			if rec := recover(); rec != nil {
				if s.app.Log != nil {
					s.app.Log.Error("http handler panic", "request_id", reqID, "panic", fmt.Sprint(rec))
				}
				if !sw.wrote {
					writeErr(sw, r, errs.New(errs.Internal, "内部错误"))
				}
			}
			if s.app.Log != nil {
				s.app.Log.Info("http request", "request_id", reqID, "method", r.Method, "path", redactRequestPath(r.URL.Path), "status", sw.status, "duration_ms", time.Since(start).Milliseconds())
			}
		}()
		next.ServeHTTP(sw, r)
	})
}

// handleTransfer delegates a signed transfer request to the streaming service.
// The token in the path is the bearer credential; no session or CSRF check is
// applied.
func (s *Server) handleTransfer(w http.ResponseWriter, r *http.Request) {
	if s.app == nil || s.app.FileStream == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{
			"ok":         false,
			"error":      errs.New(errs.Unsupported, "文件传输服务不可用"),
			"request_id": requestIDFrom(r),
		})
		return
	}
	s.app.FileStream.ServeHTTP(w, r)
}

// redactRequestPath removes transfer tokens from paths written to logs.
func redactRequestPath(p string) string {
	if strings.HasPrefix(p, transferPathPrefix) {
		return transferPathPrefix + "[redacted]"
	}
	return p
}

type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.wrote {
		w.status = code
		w.wrote = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if !w.wrote {
		w.wrote = true
	}
	return w.ResponseWriter.Write(p)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// withAuth authenticates the session cookie and enforces the CSRF header on
// all unsafe methods. Login and bootstrap are registered without this wrapper.
func (s *Server) withAuth(next func(http.ResponseWriter, *http.Request, *auth.Session)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, err := r.Cookie(sessionCookie)
		if err != nil || token.Value == "" {
			writeErr(w, r, errs.New(errs.AuthRequired, "需要登录"))
			return
		}
		sess, ok := s.app.Auth.Lookup(token.Value)
		if !ok {
			clearSessionCookie(w, r)
			writeErr(w, r, errs.New(errs.AuthRequired, "会话已过期，请重新登录"))
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			csrf := r.Header.Get("X-CSRF-Token")
			if csrf == "" || subtle.ConstantTimeCompare([]byte(csrf), []byte(sess.CSRF)) != 1 {
				writeErr(w, r, errs.New(errs.CSRFInvalid, "CSRF 校验失败"))
				return
			}
		}
		ctx := context.WithValue(r.Context(), ctxSession, sess)
		next(w, r.WithContext(ctx), sess)
	}
}

func sessionFrom(r *http.Request) *auth.Session {
	s, _ := r.Context().Value(ctxSession).(*auth.Session)
	return s
}

func requestIDFrom(r *http.Request) string {
	id, _ := r.Context().Value(ctxRequestID).(string)
	return id
}

// ---------- response helpers ----------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeOK(w http.ResponseWriter, r *http.Request, data any) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "data": data, "request_id": requestIDFrom(r),
	})
}

func writeErr(w http.ResponseWriter, r *http.Request, e *errs.Error) {
	if e == nil {
		e = errs.New(errs.Internal, "内部错误")
	}
	writeJSON(w, statusForError(e.Code), map[string]any{
		"ok": false, "error": e, "request_id": requestIDFrom(r),
	})
}

func statusForError(code string) int {
	switch code {
	case errs.AuthRequired, errs.AuthInvalid:
		return http.StatusUnauthorized
	case errs.AuthRateLimited, errs.RateLimited:
		return http.StatusTooManyRequests
	case errs.CSRFInvalid, errs.PermissionDenied, errs.CapabilityDenied, errs.PluginHostDenied:
		return http.StatusForbidden
	case errs.InvalidArgument, errs.PluginInvalid, errs.PluginIncompatible, errs.PluginSignatureInvalid, errs.ChecksumMismatch:
		return http.StatusUnprocessableEntity
	case errs.NotFound:
		return http.StatusNotFound
	case errs.Conflict, errs.TaskCancelled:
		return http.StatusConflict
	case errs.RequestTooLarge:
		return http.StatusRequestEntityTooLarge
	case errs.Unsupported:
		return http.StatusNotImplemented
	case errs.TaskTimeout, errs.PluginTimeout:
		return http.StatusGatewayTimeout
	case errs.DownloadFailed:
		return http.StatusBadGateway
	case errs.StorageCorrupted:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) *errs.Error {
	if r.Body == nil {
		return errs.Invalid("缺少请求体")
	}
	limit := sMaxBody(r)
	defer r.Body.Close()
	body := http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return errs.New(errs.RequestTooLarge, "请求体超过大小限制")
		}
		if errors.Is(err, io.EOF) {
			return errs.Invalid("请求体不能为空")
		}
		return errs.Invalid("请求体不是合法的 JSON: %v", err)
	}
	if dec.More() {
		return errs.Invalid("请求体只能包含一个 JSON 对象")
	}
	return nil
}

// decodeOptional accepts an empty body.
func decodeOptional(w http.ResponseWriter, r *http.Request, dst any) *errs.Error {
	if r.Body == nil || r.ContentLength == 0 {
		return nil
	}
	limit := sMaxBody(r)
	body := http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return errs.New(errs.RequestTooLarge, "请求体超过大小限制")
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		return errs.Invalid("请求体不是合法的 JSON: %v", err)
	}
	return nil
}

func sMaxBody(r *http.Request) int64 {
	if v, ok := r.Context().Value(ctxMaxBody).(int64); ok {
		return v
	}
	return 4 * 1024 * 1024
}

const ctxMaxBody ctxKey = "max_body"

func decodeMap(w http.ResponseWriter, r *http.Request) (map[string]any, *errs.Error) {
	if r.Body == nil || r.ContentLength == 0 {
		return map[string]any{}, nil
	}
	defer r.Body.Close()
	body := http.MaxBytesReader(w, r.Body, sMaxBody(r))
	dec := json.NewDecoder(body)
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, errs.New(errs.RequestTooLarge, "请求体超过大小限制")
		}
		if errors.Is(err, io.EOF) {
			return map[string]any{}, nil
		}
		return nil, errs.Invalid("请求体不是合法的 JSON 对象")
	}
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}

// ---------- auth ----------

func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	authenticated := false
	if c, err := r.Cookie(sessionCookie); err == nil {
		if _, ok := s.app.Auth.Lookup(c.Value); ok {
			authenticated = true
		}
	}
	writeOK(w, r, map[string]any{
		"product": "NexPanel", "version": s.version,
		"first_run": s.app.Auth.FirstRun(), "authenticated": authenticated,
		"secure": isHTTPSRequest(r),
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		TOTP     string `json:"totp,omitempty"`
	}
	if e := decodeJSON(w, r, &req); e != nil {
		writeErr(w, r, e)
		return
	}
	src := s.clientIP(r)
	token, sess, err := s.app.Auth.Authenticate(src, req.Username, req.Password, req.TOTP)
	if err != nil {
		ec := errs.Wrap(err)
		s.auditLogin(r, req.Username, "failure", ec.Code, src)
		writeErr(w, r, ec)
		return
	}
	setSessionCookie(w, r, token)
	s.auditLogin(r, sess.User.Username, "success", "", src)
	writeOK(w, r, map[string]any{"user": publicSessionUser(sess.User), "csrf_token": sess.CSRF})
}

func (s *Server) handleBootstrapOwner(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token    string `json:"token"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if e := decodeJSON(w, r, &req); e != nil {
		writeErr(w, r, e)
		return
	}
	rec, err := s.app.Auth.ConsumeBootstrap(req.Token, req.Username, req.Password)
	if err != nil {
		writeErr(w, r, errs.Wrap(err))
		return
	}
	token, sess, err := s.app.Auth.Authenticate(s.clientIP(r), req.Username, req.Password, "")
	if err != nil {
		writeOK(w, r, map[string]any{"user": rec.Public(), "csrf_token": ""})
		return
	}
	setSessionCookie(w, r, token)
	s.app.Audit.Record(audit.Event{
		Time: time.Now().UTC(), RequestID: requestIDFrom(r), UserID: rec.Username,
		Role: string(rec.Role), Capability: "auth.bootstrap", Operation: "bootstrap",
		Target: rec.Username, Result: "success",
	})
	writeOK(w, r, map[string]any{"user": rec.Public(), "csrf_token": sess.CSRF})
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	rec, err := s.app.Auth.GetUser(sess.User.Username)
	if err != nil {
		writeErr(w, r, errs.Wrap(err))
		return
	}
	capsMap := rbac.CapabilityMap(rec.User)
	caps := make([]string, 0, len(capsMap))
	for c, ok := range capsMap {
		if ok {
			caps = append(caps, c)
		}
	}
	sort.Strings(caps)
	writeOK(w, r, map[string]any{
		"user": rec.Public(), "csrf_token": sess.CSRF, "capabilities": caps,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.app.Auth.Logout(c.Value)
	}
	clearSessionCookie(w, r)
	s.record(r, "auth.logout", "logout", sess.User.Username, "success", "")
	writeOK(w, r, map[string]any{"logged_out": true})
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	var req struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if e := decodeJSON(w, r, &req); e != nil {
		writeErr(w, r, e)
		return
	}
	if err := s.app.Auth.ChangePassword(sess.User.Username, req.OldPassword, req.NewPassword); err != nil {
		writeErr(w, r, errs.Wrap(err))
		return
	}
	clearSessionCookie(w, r)
	s.record(r, "auth.password", "change", sess.User.Username, "success", "")
	writeOK(w, r, map[string]any{"changed": true})
}

func (s *Server) auditLogin(r *http.Request, username, result, code, source string) {
	s.app.Audit.Record(audit.Event{
		Time: time.Now().UTC(), RequestID: requestIDFrom(r), UserID: username,
		Capability: "auth.login", Operation: "login", Target: username,
		Result: result, ErrorCode: code,
	})
}

func (s *Server) record(r *http.Request, capability, operation, target, result, errorCode string) {
	sess := sessionFrom(r)
	ev := audit.Event{
		Time: time.Now().UTC(), RequestID: requestIDFrom(r),
		Capability: capability, Operation: operation, Target: target,
		Result: result, ErrorCode: errorCode,
	}
	if sess != nil {
		ev.UserID = sess.User.Username
		ev.Role = string(sess.User.Role)
	}
	s.app.Audit.Record(ev)
}

// ---------- navigation/system ----------

func (s *Server) handleNavigation(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	writeOK(w, r, s.app.Navigation(sess.User))
}

func (s *Server) handleIdentity(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "system.info.read") {
		return
	}
	id, e := s.app.OS.Identity(r.Context())
	if e != nil {
		writeErr(w, r, e)
		return
	}
	writeOK(w, r, id)
}

func (s *Server) handleCapabilities(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "system.info.read") {
		return
	}
	rep, e := s.app.OS.Capabilities(r.Context())
	if e != nil {
		writeErr(w, r, e)
		return
	}
	writeOK(w, r, rep)
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "system.metrics.read") {
		return
	}
	m, e := s.app.OS.Metrics(r.Context())
	if e != nil {
		writeErr(w, r, e)
		return
	}
	writeOK(w, r, m)
}

func requireCap(w http.ResponseWriter, r *http.Request, sess *auth.Session, cap string) bool {
	if !rbac.HasCapability(sess.User, cap) {
		writeErr(w, r, errs.New(errs.PermissionDenied, "当前用户没有该操作权限"))
		return false
	}
	return true
}

// ---------- plugins ----------

func (s *Server) handlePlugins(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "plugin.read") {
		return
	}
	writeOK(w, r, s.app.Plugins.List())
}

func (s *Server) handlePluginGet(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "plugin.read") {
		return
	}
	e, ok := s.app.Plugins.Get(r.PathValue("id"))
	if !ok {
		writeErr(w, r, errs.New(errs.NotFound, "插件不存在"))
		return
	}
	writeOK(w, r, e)
}

func (s *Server) handlePluginInvoke(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id := r.PathValue("id")
	method := r.PathValue("method")
	if id == "" || method == "" || len(method) > 128 {
		writeErr(w, r, errs.Invalid("插件或方法无效"))
		return
	}
	args, e := decodeMap(w, r)
	if e != nil {
		writeErr(w, r, e)
		return
	}
	start := time.Now()
	out, ierr := s.app.Plugins.Invoke(r.Context(), sess.User, requestIDFrom(r), id, method, args)
	if ierr != nil {
		s.record(r, "plugin.invoke", method, id, "failure", ierr.Code)
		writeErr(w, r, ierr)
		return
	}
	s.record(r, "plugin.invoke", method, id, "success", "")
	_ = start
	writeOK(w, r, out)
}

func (s *Server) handlePluginEnable(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	s.pluginSetEnabled(w, r, sess, true)
}

func (s *Server) handlePluginDisable(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	s.pluginSetEnabled(w, r, sess, false)
}

func (s *Server) pluginSetEnabled(w http.ResponseWriter, r *http.Request, sess *auth.Session, enabled bool) {
	if !requireCap(w, r, sess, "plugin.update") {
		return
	}
	id := r.PathValue("id")
	rc := s.pluginRC(r, sess, id)
	out, e := s.app.Plugins.SetEnabled(r.Context(), rc, id, enabled)
	if e != nil {
		writeErr(w, r, e)
		return
	}
	s.record(r, "plugin.update", map[bool]string{true: "enable", false: "disable"}[enabled], id, "success", "")
	writeOK(w, r, out)
}

func (s *Server) handlePluginRollback(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "plugin.update") {
		return
	}
	id := r.PathValue("id")
	out, e := s.app.Plugins.Rollback(r.Context(), s.pluginRC(r, sess, id), id)
	if e != nil {
		writeErr(w, r, e)
		return
	}
	s.record(r, "plugin.update", "rollback", id, "success", "")
	writeOK(w, r, out)
}

func (s *Server) handlePluginUpdate(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "plugin.update") {
		return
	}
	var req struct {
		Version             string          `json:"version,omitempty"`
		ApproveCapabilities json.RawMessage `json:"approve_capabilities,omitempty"`
		ApproveAll          bool            `json:"approve_all,omitempty"`
	}
	if e := decodeOptional(w, r, &req); e != nil {
		writeErr(w, r, e)
		return
	}
	approve, ae := parseApprovals(req.ApproveCapabilities)
	if ae != nil {
		writeErr(w, r, ae)
		return
	}
	if req.ApproveAll {
		approve = append(approve, "*")
	}
	id := r.PathValue("id")
	out, e := s.app.Market.Install(r.Context(), s.securityCtx(r, sess, id), id, req.Version, approve)
	if e != nil {
		s.record(r, "plugin.update", "update", id, "failure", e.Code)
		writeErr(w, r, e)
		return
	}
	s.record(r, "plugin.update", "update", id, "success", "")
	writeOK(w, r, out)
}

func (s *Server) handlePluginUninstall(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "plugin.update") {
		return
	}
	id := r.PathValue("id")
	out, e := s.app.Plugins.Remove(r.Context(), id)
	if e != nil {
		writeErr(w, r, e)
		return
	}
	s.record(r, "plugin.update", "uninstall", id, "success", "")
	writeOK(w, r, out)
}

func (s *Server) pluginRC(r *http.Request, sess *auth.Session, pluginID string) hostapi.RequestContext {
	rc := hostapi.RequestContext{
		PluginID: pluginID, UserID: sess.User.Username, Role: string(sess.User.Role),
		RequestID: requestIDFrom(r), Capabilities: rbac.CapabilityMap(sess.User),
	}
	if e, ok := s.app.Plugins.Get(pluginID); ok {
		rc.PluginVer = e.Manifest.Version
		rc.ApprovedCaps = map[string]bool{}
		for _, c := range e.Granted {
			rc.ApprovedCaps[c] = true
		}
	}
	return rc
}

func (s *Server) securityCtx(r *http.Request, sess *auth.Session, pluginID string) capability.Context {
	return capability.Context{
		PluginID: pluginID, UserID: sess.User.Username, Role: sess.User.Role,
		RequestID: requestIDFrom(r), Capabilities: rbac.CapabilityMap(sess.User),
	}
}

// ---------- tasks ----------

func (s *Server) handleTasks(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "tasks.read") {
		return
	}
	limit := atoiDefault(r.URL.Query().Get("limit"), 100)
	items, err := s.app.Jobs.List(limit)
	if err != nil {
		writeErr(w, r, errs.Wrap(err))
		return
	}
	writeOK(w, r, items)
}

func (s *Server) handleTaskGet(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "tasks.read") {
		return
	}
	job, err := s.app.Jobs.Get(r.PathValue("id"))
	if err != nil {
		writeErr(w, r, errs.Wrap(err))
		return
	}
	writeOK(w, r, job)
}

func (s *Server) handleTaskCancel(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "tasks.cancel") {
		return
	}
	if err := s.app.Jobs.Cancel(r.PathValue("id")); err != nil {
		writeErr(w, r, errs.Wrap(err))
		return
	}
	writeOK(w, r, map[string]any{"cancelled": true})
}

func (s *Server) handleTaskLogs(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "logs.read") {
		return
	}
	id := r.PathValue("id")
	offset := int64(atoiDefault(r.URL.Query().Get("offset"), 0))
	limit := int64(atoiDefault(r.URL.Query().Get("limit"), 64*1024))
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 || limit > 1<<20 {
		limit = 64 * 1024
	}
	data, err := s.app.Jobs.Logs(id, offset, limit)
	if err != nil {
		writeErr(w, r, errs.Wrap(err))
		return
	}
	writeOK(w, r, map[string]any{"id": id, "offset": offset, "content": string(data)})
}

// ---------- market ----------

func (s *Server) handleMarketSources(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "market.read") {
		return
	}
	out, e := s.app.Market.Sources(r.Context())
	if e != nil {
		writeErr(w, r, e)
		return
	}
	writeOK(w, r, out)
}

func (s *Server) handleMarketAddSource(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "market.manage") {
		return
	}
	raw, e := decodeMap(w, r)
	if e != nil {
		writeErr(w, r, e)
		return
	}
	out, e := s.app.Market.AddSource(r.Context(), raw)
	if e != nil {
		s.record(r, "market.manage", "add_source", fmt.Sprint(raw["id"]), "failure", e.Code)
		writeErr(w, r, e)
		return
	}
	s.record(r, "market.manage", "add_source", fmt.Sprint(raw["id"]), "success", "")
	writeOK(w, r, out)
}

func (s *Server) handleMarketRemoveSource(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "market.manage") {
		return
	}
	id := r.PathValue("id")
	out, e := s.app.Market.RemoveSource(r.Context(), id)
	if e != nil {
		writeErr(w, r, e)
		return
	}
	s.record(r, "market.manage", "remove_source", id, "success", "")
	writeOK(w, r, out)
}

func (s *Server) handleMarketRefresh(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "market.refresh") {
		return
	}
	var req struct {
		SourceID string `json:"source_id,omitempty"`
	}
	if e := decodeOptional(w, r, &req); e != nil {
		writeErr(w, r, e)
		return
	}
	out, e := s.app.Market.Refresh(r.Context(), req.SourceID)
	if e != nil {
		writeErr(w, r, e)
		return
	}
	writeOK(w, r, out)
}

func (s *Server) handleMarketPlugins(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "market.read") {
		return
	}
	out, e := s.app.Market.Plugins(r.Context())
	if e != nil {
		writeErr(w, r, e)
		return
	}
	writeOK(w, r, out)
}

// handlePluginUpload installs an administrator-uploaded .nxp package from
// local disk. It validates archive safety, signature-independent package
// structure and manifest rules, rejects core.* namespaces, and still requires
// explicit capability approval from the administrator.
func (s *Server) handlePluginUpload(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "plugin.install") {
		return
	}
	uploadMax := int64(128 << 20)
	if s.app.Cfg.Download.MaxPackageBytes > 0 && s.app.Cfg.Download.MaxPackageBytes < uploadMax {
		uploadMax = s.app.Cfg.Download.MaxPackageBytes
	}
	r.Body = http.MaxBytesReader(w, r.Body, uploadMax+1<<20)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeErr(w, r, errs.New(errs.RequestTooLarge, "插件包超过上传大小限制"))
			return
		}
		writeErr(w, r, errs.Invalid("上传内容不是有效的 multipart 表单"))
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeErr(w, r, errs.Invalid("缺少插件包文件字段 file"))
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, uploadMax+1))
	if err != nil {
		writeErr(w, r, errs.Invalid("读取上传文件失败"))
		return
	}
	if int64(len(data)) > uploadMax {
		writeErr(w, r, errs.New(errs.RequestTooLarge, "插件包超过上传大小限制"))
		return
	}
	approve := []string(nil)
	if raw := strings.TrimSpace(r.FormValue("approve_capabilities")); raw != "" {
		var list []string
		if e := json.Unmarshal([]byte(raw), &list); e != nil {
			writeErr(w, r, errs.Invalid("approve_capabilities 必须是字符串数组"))
			return
		}
		approve = list
	}
	if strings.EqualFold(strings.TrimSpace(r.FormValue("approve_all")), "true") {
		approve = []string{"*"}
	}
	out, e := s.app.Market.InstallUpload(r.Context(), s.securityCtx(r, sess, "upload"), header.Filename, data, approve)
	if e != nil {
		s.record(r, "plugin.install", "upload", header.Filename, "failure", e.Code)
		writeErr(w, r, e)
		return
	}
	id := header.Filename
	if m, ok := out.(map[string]any); ok {
		if v, ok := m["id"].(string); ok && v != "" {
			id = v
		}
	}
	s.record(r, "plugin.install", "upload", id, "success", "")
	writeOK(w, r, out)
}

func (s *Server) handleMarketInstall(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "plugin.install") {
		return
	}
	var req struct {
		Version             string          `json:"version,omitempty"`
		ApproveCapabilities json.RawMessage `json:"approve_capabilities,omitempty"`
		ApproveAll          bool            `json:"approve_all,omitempty"`
	}
	if e := decodeOptional(w, r, &req); e != nil {
		writeErr(w, r, e)
		return
	}
	approve, ae := parseApprovals(req.ApproveCapabilities)
	if ae != nil {
		writeErr(w, r, ae)
		return
	}
	if req.ApproveAll {
		approve = append(approve, "*")
	}
	id := r.PathValue("id")
	out, e := s.app.Market.Install(r.Context(), s.securityCtx(r, sess, id), id, req.Version, approve)
	if e != nil {
		s.record(r, "plugin.install", "install", id, "failure", e.Code)
		writeErr(w, r, e)
		return
	}
	s.record(r, "plugin.install", "install", id, "success", "")
	writeOK(w, r, out)
}

// parseApprovals accepts either an explicit list of capabilities or the
// boolean true used by the built-in UI after the administrator confirms the
// permission dialog. The boolean means "approve all capabilities declared by
// the verified package manifest"; the core still checks every capability.
func parseApprovals(raw json.RawMessage) ([]string, *errs.Error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		if b {
			return []string{"*"}, nil
		}
		return nil, nil
	}
	var xs []string
	if err := json.Unmarshal(raw, &xs); err != nil {
		return nil, errs.Invalid("approve_capabilities 必须是字符串数组或布尔值")
	}
	return xs, nil
}

// ---------- events ----------

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, r, errs.New(errs.Unsupported, "当前连接不支持流式响应"))
		return
	}
	ch, cancel := s.app.Bus.Subscribe("job", "notification", "audit")
	defer cancel()
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, "event: ready\ndata: %s\n\n", mustJSON(map[string]any{"request_id": requestIDFrom(r), "user": sess.User.Username}))
	flusher.Flush()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			fmt.Fprint(w, ": keep-alive\n\n")
			flusher.Flush()
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if ev.Topic == "audit" && !rbac.HasCapability(sess.User, "audit.read") {
				continue
			}
			data := mustJSON(map[string]any{
				"type": ev.Topic, "id": ev.ID, "timestamp": ev.Timestamp, "payload": ev.Payload,
			})
			fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", ev.ID, ev.Topic, data)
			flusher.Flush()
		}
	}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// ---------- audit/users ----------

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "audit.read") {
		return
	}
	limit := atoiDefault(r.URL.Query().Get("limit"), 100)
	evs, err := s.app.Audit.List(limit)
	if err != nil {
		writeErr(w, r, errs.Wrap(err))
		return
	}
	writeOK(w, r, evs)
}

func (s *Server) handleUsers(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "user.manage") {
		return
	}
	users, err := s.app.Auth.ListUsers()
	if err != nil {
		writeErr(w, r, errs.Wrap(err))
		return
	}
	writeOK(w, r, users)
}

func (s *Server) handleUserCreate(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "user.manage") {
		return
	}
	var req struct {
		Username    string `json:"username"`
		Password    string `json:"password"`
		Role        string `json:"role"`
		DisplayName string `json:"display_name,omitempty"`
	}
	if e := decodeJSON(w, r, &req); e != nil {
		writeErr(w, r, e)
		return
	}
	rec, err := s.app.Auth.CreateUser(req.Username, req.Password, rbac.Role(req.Role))
	if err != nil {
		writeErr(w, r, errs.Wrap(err))
		return
	}
	rec.DisplayName = req.DisplayName
	_ = s.app.Auth.SaveUser(rec)
	s.record(r, "user.manage", "create", req.Username, "success", "")
	writeOK(w, r, rec.Public())
}

func (s *Server) handleUserUpdate(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "user.manage") {
		return
	}
	var req struct {
		Role        *string `json:"role,omitempty"`
		Disabled    *bool   `json:"disabled,omitempty"`
		DisplayName *string `json:"display_name,omitempty"`
		Password    *string `json:"password,omitempty"`
	}
	if e := decodeJSON(w, r, &req); e != nil {
		writeErr(w, r, e)
		return
	}
	username := r.PathValue("username")
	if req.Role != nil {
		if err := s.app.Auth.SetRole(username, rbac.Role(*req.Role)); err != nil {
			writeErr(w, r, errs.Wrap(err))
			return
		}
	}
	if req.Disabled != nil {
		if err := s.app.Auth.SetDisabled(username, *req.Disabled); err != nil {
			writeErr(w, r, errs.Wrap(err))
			return
		}
	}
	if req.DisplayName != nil {
		rec, err := s.app.Auth.GetUser(username)
		if err != nil {
			writeErr(w, r, errs.Wrap(err))
			return
		}
		rec.DisplayName = *req.DisplayName
		if err := s.app.Auth.SaveUser(rec); err != nil {
			writeErr(w, r, errs.Wrap(err))
			return
		}
	}
	if req.Password != nil && *req.Password != "" {
		if err := s.app.Auth.ResetPassword(username, *req.Password); err != nil {
			writeErr(w, r, errs.Wrap(err))
			return
		}
	}
	rec, err := s.app.Auth.GetUser(username)
	if err != nil {
		writeErr(w, r, errs.Wrap(err))
		return
	}
	s.record(r, "user.manage", "update", username, "success", "")
	writeOK(w, r, rec.Public())
}

func (s *Server) handleUserDelete(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "user.manage") {
		return
	}
	username := r.PathValue("username")
	if username == sess.User.Username {
		writeErr(w, r, errs.New(errs.Conflict, "不能删除当前登录用户"))
		return
	}
	if err := s.app.Auth.DeleteUser(username); err != nil {
		writeErr(w, r, errs.Wrap(err))
		return
	}
	s.record(r, "user.manage", "delete", username, "success", "")
	writeOK(w, r, map[string]any{"deleted": username})
}

// ---------- update ----------

func (s *Server) handleDownloadSettingsGet(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "system.settings.read") {
		return
	}
	writeOK(w, r, s.app.DownloadSettings())
}

func (s *Server) handleDownloadSettingsSave(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "system.settings.write") {
		return
	}
	var req core.DownloadSettings
	if e := decodeJSON(w, r, &req); e != nil {
		writeErr(w, r, e)
		return
	}
	out, e := s.app.SaveDownloadSettings(req)
	if e != nil {
		writeErr(w, r, e)
		return
	}
	s.record(r, "system.settings.write", "download", "download", "success", "")
	writeOK(w, r, out)
}

func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "update.read") {
		return
	}
	if s.app.Update == nil {
		writeErr(w, r, errs.New(errs.Unsupported, "更新器未启用"))
		return
	}
	out, e := s.app.Update.Check(r.Context())
	if e != nil {
		writeErr(w, r, e)
		return
	}
	writeOK(w, r, out)
}

func (s *Server) handleUpdateApply(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	if !requireCap(w, r, sess, "update.apply") {
		return
	}
	if s.app.Update == nil {
		writeErr(w, r, errs.New(errs.Unsupported, "更新器未启用"))
		return
	}
	var req struct {
		Version string `json:"version"`
	}
	if e := decodeJSON(w, r, &req); e != nil {
		writeErr(w, r, e)
		return
	}
	out, e := s.app.Update.Apply(r.Context(), req.Version)
	if e != nil {
		s.record(r, "update.apply", "apply", req.Version, "failure", e.Code)
		writeErr(w, r, e)
		return
	}
	s.record(r, "update.apply", "apply", req.Version, "success", "")
	writeOK(w, r, out)
}

// ---------- static and plugin UI ----------

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(path.Clean("/"+r.PathValue("path")), "/")
	if name == "" || name == "." {
		name = "index.html"
	}
	// UI assets are revalidated so a core upgrade cannot leave a stale shell
	// (http.ServeContent answers with 304 when unchanged).
	s.serveFile(w, r, s.static, name, "no-cache")
}

func (s *Server) handlePluginUI(w http.ResponseWriter, r *http.Request) {
	s.servePluginFile(w, r, r.PathValue("id"), "ui", r.PathValue("path"))
}

func (s *Server) handlePluginAsset(w http.ResponseWriter, r *http.Request) {
	s.servePluginFile(w, r, r.PathValue("id"), "assets", r.PathValue("path"))
}

func (s *Server) servePluginFile(w http.ResponseWriter, r *http.Request, pluginID, prefix, rel string) {
	rel = path.Clean("/" + rel)
	rel = strings.TrimPrefix(rel, "/")
	if rel == "" || rel == "." {
		if prefix == "ui" {
			rel = "index.html"
		} else {
			writeErr(w, r, errs.New(errs.NotFound, "资源不存在"))
			return
		}
	}
	// The panel iframe always requests plugin UI with a one-time _np nonce.
	// Direct visits (old cached tabs, bookmarks, or standalone links) lack it
	// and would render without the host bridge, appearing blank; send them to
	// the full panel route instead.
	if prefix == "ui" && rel == "index.html" {
		if _, embedded := r.URL.Query()["_np"]; !embedded {
			route := r.URL.Query().Get("route")
			if route == "" {
				route = "main"
			}
			http.Redirect(w, r, "/#/plugins/"+url.PathEscape(pluginID)+"/"+url.PathEscape(route), http.StatusFound)
			return
		}
	}
	full := prefix + "/" + rel
	f, name, e := s.app.Plugins.UIFile(pluginID, full)
	if e != nil {
		writeErr(w, r, e)
		return
	}
	defer f.Close()
	setPluginCSP(w, r, pluginID)
	w.Header().Set("Cache-Control", "no-cache")
	s.serveOpenedFile(w, r, f, name, "no-cache")
}

func (s *Server) serveFile(w http.ResponseWriter, r *http.Request, root fs.FS, name, cache string) {
	f, err := root.Open(name)
	if err != nil {
		writeErr(w, r, errs.New(errs.NotFound, "资源不存在"))
		return
	}
	defer f.Close()
	s.serveOpenedFile(w, r, f, name, cache)
}

func (s *Server) serveOpenedFile(w http.ResponseWriter, r *http.Request, f fs.File, name, cache string) {
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		writeErr(w, r, errs.New(errs.NotFound, "资源不存在"))
		return
	}
	ct := mime.TypeByExtension(path.Ext(name))
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if cache != "" {
		w.Header().Set("Cache-Control", cache)
	}
	if rs, ok := f.(io.ReadSeeker); ok {
		http.ServeContent(w, r, name, info.ModTime(), rs)
		return
	}
	w.Header().Set("Content-Length", fmt.Sprintf("%d", info.Size()))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = io.Copy(w, f)
	}
}

// handleShell serves the SPA index for all non-API GETs. Unknown API paths
// return a JSON error instead of HTML.
func (s *Server) handleShell(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeErr(w, r, errs.New(errs.NotFound, "API 不存在"))
		return
	}
	if strings.HasPrefix(r.URL.Path, "/static/") || strings.HasPrefix(r.URL.Path, "/plugins/") && (strings.Contains(r.URL.Path, "/ui/") || strings.Contains(r.URL.Path, "/assets/")) {
		writeErr(w, r, errs.New(errs.NotFound, "资源不存在"))
		return
	}
	setShellCSP(w)
	w.Header().Set("Cache-Control", "no-cache")
	s.serveFile(w, r, s.static, "index.html", "no-cache")
}

func setShellCSP(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy",
		"default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
}

// setPluginCSP allows only inline scripts and same-panel-origin UI assets.
// Plugin pages run in a sandboxed iframe with an opaque origin, so 'self'
// cannot be relied on; an explicit origin plus restricted paths is used.
func setPluginCSP(w http.ResponseWriter, r *http.Request, pluginID string) {
	scheme := "http"
	if isHTTPSRequest(r) {
		scheme = "https"
	}
	base := scheme + "://" + r.Host
	ui := base + "/plugins/" + pluginID + "/ui/"
	assets := base + "/plugins/" + pluginID + "/assets/"
	static := base + "/static/"
	w.Header().Set("Content-Security-Policy",
		fmt.Sprintf("default-src 'none'; script-src 'unsafe-inline' %s %s %s; style-src 'unsafe-inline' %s %s %s; img-src data: %s %s %s; font-src %s %s %s; connect-src 'none'; media-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'; sandbox allow-scripts",
			static, ui, assets, static, ui, assets, static, ui, assets, static, ui, assets))
}

// ---------- cookies and request helpers ----------

func setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/", HttpOnly: true,
		Secure: isHTTPSRequest(r), SameSite: http.SameSiteStrictMode,
		MaxAge: 12 * 60 * 60, Expires: time.Now().Add(12 * time.Hour),
	})
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: "", Path: "/", HttpOnly: true,
		Secure: isHTTPSRequest(r), SameSite: http.SameSiteStrictMode,
		MaxAge: -1, Expires: time.Unix(0, 0),
	})
}

func isHTTPSRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if r.Header.Get("X-Forwarded-Proto") == "https" {
		// Accepted only from a configured trusted proxy configured at the
		// listener layer; the plain loopback default has no proxy.
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err == nil && (host == "127.0.0.1" || host == "::1") {
			return true
		}
	}
	return false
}

func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if len(s.app.Cfg.TrustedProxies) > 0 {
		for _, p := range s.app.Cfg.TrustedProxies {
			if p == host {
				if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
					parts := strings.Split(xff, ",")
					return strings.TrimSpace(parts[0])
				}
			}
		}
	}
	return host
}

func randomID(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func validReqID(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

func atoiDefault(s string, def int) int {
	if s == "" {
		return def
	}
	var n int
	for _, c := range s {
		if c < '0' || c > '9' {
			return def
		}
		n = n*10 + int(c-'0')
		if n > 1<<30 {
			return def
		}
	}
	return n
}

func publicSessionUser(u rbac.User) map[string]any {
	capsMap := rbac.CapabilityMap(u)
	caps := make([]string, 0, len(capsMap))
	for c, ok := range capsMap {
		if ok {
			caps = append(caps, c)
		}
	}
	sort.Strings(caps)
	return map[string]any{
		"username": u.Username, "display_name": u.DisplayName, "role": u.Role,
		"disabled": u.Disabled, "capabilities": caps,
	}
}
