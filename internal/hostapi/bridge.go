package hostapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/zhangsen0/nexpanel/internal/capability"
	"github.com/zhangsen0/nexpanel/internal/config"
	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/plugin/nvm"
	"github.com/zhangsen0/nexpanel/internal/rbac"
	"github.com/zhangsen0/nexpanel/internal/storage"
)

const (
	maxStorageValue = 1 << 20
	maxLogMessage   = 8 << 10
	maxHostArgBytes = 2 << 20
)

// CoreBridge converts NVM host calls into constrained core operations. The
// caller supplies the RequestContext; plugins cannot influence those fields.
type CoreBridge struct {
	Broker *capability.Broker
	Store  *storage.Store

	// Callbacks keep the host bridge independent from the concrete job,
	// event and logging implementations.
	EnqueueJob   func(ctx context.Context, rc RequestContext, handler string, args map[string]any, schedule string) (string, *errs.Error)
	PublishEvent func(rc RequestContext, topic string, payload any) *errs.Error
	WriteLog     func(rc RequestContext, level, message string, fields map[string]any) *errs.Error
	AuditHost    func(rc RequestContext, capability, operation string, args map[string]any, elapsed time.Duration, e *errs.Error)
	HTTP         *HTTPBroker
}

// Call executes one NVM host call. Only the documented panel.* API is
// available; everything else is rejected.
func (b *CoreBridge) Call(ctx context.Context, rc RequestContext, name string, args []nvm.Value) (nvm.Value, *errs.Error) {
	if b == nil {
		return nvm.Null(), errs.New(errs.PluginHostDenied, "宿主桥不可用")
	}
	switch name {
	case "panel.core.invoke":
		if len(args) != 3 {
			return nvm.Null(), errs.Invalid("panel.core.invoke 需要 capability、operation 和 args 三个参数")
		}
		capName, ok1 := valueString(args[0])
		op, ok2 := valueString(args[1])
		argMap, ok3 := valueMap(args[2])
		if !ok1 || !ok2 || !ok3 {
			return nvm.Null(), errs.Invalid("panel.core.invoke 参数类型无效")
		}
		if b.Broker == nil {
			return nvm.Null(), errs.New(errs.Unsupported, "能力代理不可用")
		}
		start := time.Now()
		res, e := b.Broker.Invoke(ctx, capability.Context{
			PluginID: rc.PluginID, PluginVer: rc.PluginVer,
			FileRootsPluginID: rc.FileRootsPluginID,
			UserID:            rc.UserID,
			Role:              rbacRole(rc.Role), RequestID: rc.RequestID,
			Capabilities: rc.Capabilities, ApprovedCaps: rc.ApprovedCaps,
		}, capName, op, argMap)
		if b.AuditHost != nil {
			b.AuditHost(rc, capName, op, argMap, time.Since(start), e)
		}
		if e != nil {
			return nvm.Null(), e
		}
		return nvmFromJSON(res), nil
	case "panel.storage.get":
		if len(args) != 2 {
			return nvm.Null(), errs.Invalid("panel.storage.get 需要 namespace 和 key")
		}
		ns, ok1 := valueString(args[0])
		key, ok2 := valueString(args[1])
		if !ok1 || !ok2 {
			return nvm.Null(), errs.Invalid("storage 参数类型无效")
		}
		fullNS, e := pluginNamespace(rc.PluginID, ns)
		if e != nil {
			return nvm.Null(), e
		}
		if b.Store == nil {
			return nvm.Null(), errs.New(errs.Unsupported, "存储不可用")
		}
		raw, found, err := b.Store.Get(fullNS, key)
		if err != nil {
			return nvm.Null(), errs.Wrap(err)
		}
		if !found {
			return nvm.Null(), nil
		}
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return nvm.Null(), errs.New(errs.StorageCorrupted, "插件存储值损坏")
		}
		return nvm.FromInterface(v), nil
	case "panel.storage.put":
		if len(args) != 3 {
			return nvm.Null(), errs.Invalid("panel.storage.put 需要 namespace、key 和 value")
		}
		ns, ok1 := valueString(args[0])
		key, ok2 := valueString(args[1])
		if !ok1 || !ok2 {
			return nvm.Null(), errs.Invalid("storage 参数类型无效")
		}
		fullNS, e := pluginNamespace(rc.PluginID, ns)
		if e != nil {
			return nvm.Null(), e
		}
		raw, err := json.Marshal(args[2].Interface())
		if err != nil {
			return nvm.Null(), errs.Invalid("value 无法编码")
		}
		if len(raw) > maxStorageValue {
			return nvm.Null(), errs.New(errs.RequestTooLarge, "插件存储值超过 1MiB")
		}
		if b.Store == nil {
			return nvm.Null(), errs.New(errs.Unsupported, "存储不可用")
		}
		if err := b.Store.Put(fullNS, key, json.RawMessage(raw)); err != nil {
			return nvm.Null(), errs.Wrap(err)
		}
		return nvm.Map(map[string]nvm.Value{"ok": nvm.Bool(true)}), nil
	case "panel.storage.delete":
		if len(args) != 2 {
			return nvm.Null(), errs.Invalid("panel.storage.delete 需要 namespace 和 key")
		}
		ns, ok1 := valueString(args[0])
		key, ok2 := valueString(args[1])
		if !ok1 || !ok2 {
			return nvm.Null(), errs.Invalid("storage 参数类型无效")
		}
		fullNS, e := pluginNamespace(rc.PluginID, ns)
		if e != nil {
			return nvm.Null(), e
		}
		if b.Store == nil {
			return nvm.Null(), errs.New(errs.Unsupported, "存储不可用")
		}
		if err := b.Store.Delete(fullNS, key); err != nil {
			return nvm.Null(), errs.Wrap(err)
		}
		return nvm.Map(map[string]nvm.Value{"ok": nvm.Bool(true)}), nil
	case "panel.jobs.enqueue":
		if len(args) != 3 {
			return nvm.Null(), errs.Invalid("panel.jobs.enqueue 需要 handler、args 和 schedule")
		}
		handler, ok := valueString(args[0])
		if !ok || handler == "" {
			return nvm.Null(), errs.Invalid("handler 不能为空")
		}
		jobArgs, _ := valueMap(args[1])
		schedule, _ := valueString(args[2])
		if b.EnqueueJob == nil {
			return nvm.Null(), errs.New(errs.Unsupported, "任务系统不可用")
		}
		id, e := b.EnqueueJob(ctx, rc, handler, jobArgs, schedule)
		if e != nil {
			return nvm.Null(), e
		}
		return nvm.String(id), nil
	case "panel.events.publish":
		if len(args) != 2 {
			return nvm.Null(), errs.Invalid("panel.events.publish 需要 topic 和 payload")
		}
		topic, ok := valueString(args[0])
		if !ok || topic == "" || len(topic) > 128 {
			return nvm.Null(), errs.Invalid("topic 无效")
		}
		if strings.HasPrefix(topic, "core.") || strings.HasPrefix(topic, "system.") {
			return nvm.Null(), errs.New(errs.PluginHostDenied, "插件不能发布核心事件")
		}
		if !strings.HasPrefix(topic, "plugin.") {
			topic = "plugin." + rc.PluginID + "." + topic
		} else if !strings.HasPrefix(topic, "plugin."+rc.PluginID+".") {
			return nvm.Null(), errs.New(errs.PluginHostDenied, "插件不能发布其他插件命名空间的事件")
		}
		if b.PublishEvent == nil {
			return nvm.Null(), errs.New(errs.Unsupported, "事件总线不可用")
		}
		if e := b.PublishEvent(rc, topic, args[1].Interface()); e != nil {
			return nvm.Null(), e
		}
		return nvm.Map(map[string]nvm.Value{"ok": nvm.Bool(true)}), nil
	case "panel.logs.write":
		if len(args) != 3 {
			return nvm.Null(), errs.Invalid("panel.logs.write 需要 level、message 和 fields")
		}
		level, _ := valueString(args[0])
		msg, ok := valueString(args[1])
		if !ok {
			return nvm.Null(), errs.Invalid("message 必须是字符串")
		}
		if len(msg) > maxLogMessage {
			msg = msg[:maxLogMessage]
		}
		fields, _ := valueMap(args[2])
		switch strings.ToLower(level) {
		case "debug", "info", "warn", "warning", "error":
		default:
			return nvm.Null(), errs.Invalid("日志级别无效")
		}
		if b.WriteLog == nil {
			return nvm.Null(), errs.New(errs.Unsupported, "日志不可用")
		}
		if e := b.WriteLog(rc, strings.ToLower(level), msg, fields); e != nil {
			return nvm.Null(), e
		}
		return nvm.Map(map[string]nvm.Value{"ok": nvm.Bool(true)}), nil
	case "panel.http.request":
		if len(args) != 2 {
			return nvm.Null(), errs.Invalid("panel.http.request 需要 profile 和 request")
		}
		profile, ok1 := valueString(args[0])
		reqMap, ok2 := valueMap(args[1])
		if !ok1 || !ok2 {
			return nvm.Null(), errs.Invalid("http 参数类型无效")
		}
		if b.HTTP == nil {
			return nvm.Null(), errs.New(errs.PluginHostDenied, "未配置出站 HTTP 配置档")
		}
		req := HTTPRequest{
			Method: strFrom(reqMap, "method", "GET"), URL: strFrom(reqMap, "url", ""),
			MaxBytes: int64(numFrom(reqMap, "max_bytes", 0)), TimeoutMS: int(numFrom(reqMap, "timeout_ms", 0)),
		}
		if headers, ok := reqMap["headers"].(map[string]any); ok {
			req.Headers = map[string]string{}
			for k, v := range headers {
				if s, ok := v.(string); ok {
					req.Headers[k] = s
				}
			}
		}
		if body, ok := reqMap["body"]; ok {
			switch v := body.(type) {
			case string:
				req.Body = []byte(v)
			case []byte:
				req.Body = v
			}
		}
		if len(req.Body) > maxHostArgBytes {
			return nvm.Null(), errs.New(errs.RequestTooLarge, "HTTP 请求体过大")
		}
		resp, e := b.HTTP.Request(ctx, rc.PluginID, profile, req)
		if e != nil {
			return nvm.Null(), e
		}
		return nvm.FromInterface(map[string]any{
			"status": resp.Status, "headers": resp.Headers,
			"body_base64": resp.Body, "elapsed_ms": resp.Elapsed.Milliseconds(),
		}), nil
	default:
		return nvm.Null(), errs.New(errs.PluginHostDenied, "未注册的宿主 API: "+name)
	}
}

func rbacRole(role string) rbac.Role {
	return rbac.Role(role)
}

func pluginNamespace(pluginID, ns string) (string, *errs.Error) {
	if pluginID == "" {
		return "", errs.New(errs.PluginHostDenied, "插件身份缺失")
	}
	if ns == "" || len(ns) > 64 {
		return "", errs.Invalid("namespace 无效")
	}
	for _, c := range ns {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			return "", errs.Invalid("namespace 只允许字母、数字、点、下划线和连字符")
		}
	}
	return "plugin." + pluginID + "." + ns, nil
}

func valueString(v nvm.Value) (string, bool) {
	if v.Kind != nvm.KindString {
		return "", false
	}
	return v.Str, true
}

func valueMap(v nvm.Value) (map[string]any, bool) {
	if v.Kind == nvm.KindNull {
		return map[string]any{}, true
	}
	if v.Kind != nvm.KindMap {
		return nil, false
	}
	out := make(map[string]any, len(v.Map))
	for k := range v.Map {
		out[k] = v.Map[k].Interface()
	}
	return out, true
}

func strFrom(m map[string]any, key, def string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return def
}

// nvmFromJSON converts arbitrary Go structs/slices returned by the core into
// the VM's JSON-compatible value model. Struct fields become maps and numbers
// become 64-bit integers because NVM v1 has no float type.
func nvmFromJSON(v any) nvm.Value {
	b, err := json.Marshal(v)
	if err != nil {
		return nvm.FromInterface(v)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var raw any
	if err := dec.Decode(&raw); err != nil {
		return nvm.FromInterface(v)
	}
	return decodeJSONValue(raw)
}

func decodeJSONValue(v any) nvm.Value {
	switch t := v.(type) {
	case nil:
		return nvm.Null()
	case bool:
		return nvm.Bool(t)
	case string:
		return nvm.String(t)
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return nvm.Int(i)
		}
		if f, err := t.Float64(); err == nil {
			return nvm.Int(int64(f))
		}
		return nvm.String(t.String())
	case []any:
		out := make([]nvm.Value, len(t))
		for i := range t {
			out[i] = decodeJSONValue(t[i])
		}
		return nvm.List(out)
	case map[string]any:
		out := make(map[string]nvm.Value, len(t))
		for k := range t {
			out[k] = decodeJSONValue(t[k])
		}
		return nvm.Map(out)
	default:
		return nvm.FromInterface(t)
	}
}

func numFrom(m map[string]any, key string, def int64) int64 {
	switch v := m[key].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	return def
}

// HTTPBroker is the constrained outbound HTTP client. Profiles are configured
// by the administrator and list exactly which plugins may use them.
type HTTPBroker struct {
	Profiles map[string]config.HTTPProfile
}

// Request sends one bounded HTTPS request. HTTP, redirects to non-allowed
// hosts, private addresses and oversized responses are rejected.
func (h *HTTPBroker) Request(ctx context.Context, pluginID, profileName string, req HTTPRequest) (*HTTPResponse, *errs.Error) {
	profile, ok := h.Profiles[profileName]
	if !ok {
		return nil, errs.New(errs.PluginHostDenied, "HTTP 配置档不存在")
	}
	allowed := false
	for _, p := range profile.AllowedPlugins {
		if p == pluginID {
			allowed = true
			break
		}
	}
	if !allowed {
		return nil, errs.New(errs.PluginHostDenied, "当前插件不在该 HTTP 配置档的允许列表内")
	}
	if req.URL == "" {
		return nil, errs.Invalid("URL 不能为空")
	}
	u, err := url.Parse(req.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, errs.Invalid("只允许 HTTPS URL")
	}
	host := strings.ToLower(u.Hostname())
	if !hostAllowed(host, profile.AllowedHosts) {
		return nil, errs.New(errs.PluginHostDenied, "目标主机不在配置档白名单内")
	}
	if !profile.AllowPrivate {
		if e := checkHostIPs(ctx, host, profile.AllowPrivate); e != nil {
			return nil, e
		}
	}
	method := strings.ToUpper(req.Method)
	switch method {
	case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD":
	default:
		return nil, errs.Invalid("不支持的 HTTP 方法")
	}
	maxBytes := req.MaxBytes
	if maxBytes <= 0 || maxBytes > profile.MaxBytes {
		maxBytes = profile.MaxBytes
	}
	if maxBytes <= 0 || maxBytes > 16<<20 {
		maxBytes = 4 << 20
	}
	timeout := time.Duration(profile.TimeoutSeconds) * time.Second
	if profile.TimeoutSeconds <= 0 {
		timeout = 15 * time.Second
	}
	if req.TimeoutMS > 0 && time.Duration(req.TimeoutMS)*time.Millisecond < timeout {
		timeout = time.Duration(req.TimeoutMS) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	body := bytes.NewReader(req.Body)
	httpReq, err := http.NewRequestWithContext(ctx, method, req.URL, body)
	if err != nil {
		return nil, errs.Invalid("无法构造请求")
	}
	for k, v := range req.Headers {
		lk := strings.ToLower(k)
		if lk == "host" || lk == "cookie" || lk == "connection" || lk == "content-length" {
			continue
		}
		httpReq.Header.Set(k, v)
	}
	tr := &http.Transport{
		Proxy:               nil,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        4,
		IdleConnTimeout:     30 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
			Control: func(network, address string, _ syscall.RawConn) error {
				if profile.AllowPrivate {
					return nil
				}
				host, _, err := net.SplitHostPort(address)
				if err != nil {
					return err
				}
				ip, err := netip.ParseAddr(host)
				if err != nil || blockedIP(ip) {
					return errors.New("blocked address")
				}
				return nil
			},
		}).DialContext,
	}
	client := &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if r.URL.Scheme != "https" {
				return errors.New("redirect to non-HTTPS")
			}
			rh := strings.ToLower(r.URL.Hostname())
			if !hostAllowed(rh, profile.AllowedHosts) {
				return errors.New("redirect host not allowed")
			}
			if !profile.AllowPrivate {
				if err := checkHostIPs(r.Context(), rh, profile.AllowPrivate); err != nil {
					return err
				}
			}
			// Do not forward explicit credentials to another host.
			if len(via) > 0 && !strings.EqualFold(r.URL.Host, via[0].URL.Host) {
				r.Header.Del("Authorization")
				r.Header.Del("Cookie")
			}
			return nil
		},
	}
	start := time.Now()
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, &errs.Error{Code: errs.DownloadFailed, Message: "出站 HTTP 请求失败", Retryable: true}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, &errs.Error{Code: errs.DownloadFailed, Message: "读取响应失败", Retryable: true}
	}
	if int64(len(data)) > maxBytes {
		return nil, errs.New(errs.RequestTooLarge, "响应超过配置档大小限制")
	}
	headers := make(map[string]string, len(resp.Header))
	for k, vs := range resp.Header {
		if len(vs) > 0 {
			headers[k] = strings.Join(vs, ", ")
		}
	}
	return &HTTPResponse{Status: resp.StatusCode, Headers: headers, Body: data, Elapsed: time.Since(start)}, nil
}

func hostAllowed(host string, allowed []string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, a := range allowed {
		a = strings.ToLower(strings.TrimSuffix(a, "."))
		if a == "*" {
			return true
		}
		if a == host {
			return true
		}
		if strings.HasPrefix(a, "*.") && strings.HasSuffix(host, a[1:]) && len(host) > len(a)-1 {
			return true
		}
	}
	return false
}

func checkHostIPs(ctx context.Context, host string, allowPrivate bool) *errs.Error {
	if ip, err := netip.ParseAddr(host); err == nil {
		if blockedIP(ip) && !allowPrivate {
			return errs.New(errs.PluginHostDenied, "拒绝访问内网或保留地址")
		}
		return nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(lookupCtx, host)
	if err != nil || len(addrs) == 0 {
		return errs.New(errs.DownloadFailed, "目标主机解析失败")
	}
	for _, a := range addrs {
		ip, ok := netip.AddrFromSlice(a.IP)
		if !ok || (blockedIP(ip) && !allowPrivate) {
			return errs.New(errs.PluginHostDenied, "拒绝访问内网或保留地址")
		}
	}
	return nil
}

func blockedIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || ip.IsInterfaceLocalMulticast() {
		return true
	}
	// Carrier-grade NAT, documentation, benchmark and metadata ranges.
	for _, p := range []netip.Prefix{
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("2001:db8::/32"),
	} {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}
