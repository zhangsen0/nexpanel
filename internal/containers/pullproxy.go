package containers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

const defaultPullProxyPrefix = "https://v4.gh-proxy.org/${url}"

// PullProxyConfig controls how docker/podman image pulls use a prefix mirror
// registry and/or an HTTP proxy. It mirrors the panel download proxy fields.
type PullProxyConfig struct {
	Prefix              string `json:"prefix"`
	PrefixUsername      string `json:"prefix_username,omitempty"`
	PrefixPassword      string `json:"prefix_password,omitempty"`
	HTTPProxy           string `json:"http_proxy,omitempty"`
	HTTPProxyUsername   string `json:"http_proxy_username,omitempty"`
	HTTPProxyPassword   string `json:"http_proxy_password,omitempty"`
	AllowDirectFallback bool   `json:"allow_direct_fallback"`
}

func defaultPullProxyConfig() PullProxyConfig {
	return PullProxyConfig{Prefix: defaultPullProxyPrefix, AllowDirectFallback: true}
}

func containerPullProxyRelPath() string {
	if runtime.GOOS == "windows" {
		return "ProgramData/NexPanel/container-pull-proxy.json"
	}
	return "etc/nexpanel/container-pull-proxy.json"
}

func (s *Service) pullProxyConfigPath() string {
	return s.hostPath("/" + containerPullProxyRelPath())
}

func (s *Service) loadPullProxyConfig() PullProxyConfig {
	cfg := defaultPullProxyConfig()
	data, err := os.ReadFile(s.pullProxyConfigPath())
	if err != nil {
		return cfg
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return defaultPullProxyConfig()
	}
	if strings.TrimSpace(cfg.Prefix) == "" && cfg.HTTPProxy == "" && !cfg.AllowDirectFallback && cfg.PrefixUsername == "" {
		// A file saved with all modes disabled is a valid explicit "direct only" state.
		return cfg
	}
	return cfg
}

func (s *Service) savePullProxyConfig(cfg PullProxyConfig) *errs.Error {
	path := s.pullProxyConfigPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return errs.New(errs.OSOperationFailed, "无法创建 Docker 拉取代理配置目录")
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return errs.New(errs.OSOperationFailed, "无法生成 Docker 拉取代理配置")
	}
	data = append(data, '\n')
	tmp := path + ".nexpanel.tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return errs.New(errs.OSOperationFailed, "无法写入 Docker 拉取代理配置")
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return errs.New(errs.OSOperationFailed, "无法保存 Docker 拉取代理配置")
	}
	return nil
}

func cleanProxyCredential(s string) bool {
	return !strings.ContainsAny(s, "\r\n\"\\")
}

func normalizePullProxyConfig(in PullProxyConfig) (PullProxyConfig, *errs.Error) {
	out := PullProxyConfig{AllowDirectFallback: in.AllowDirectFallback}
	prefix := strings.TrimSpace(in.Prefix)
	if prefix != "" {
		if !strings.Contains(prefix, "://") {
			prefix = "https://" + prefix
		}
		sample := strings.NewReplacer("${url}", "docker/nginx:latest", "${image}", "nginx:latest").Replace(prefix)
		u, err := url.Parse(sample)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return PullProxyConfig{}, errs.Invalid("前缀代理地址必须是 http(s) 绝对地址或 registry 前缀，可使用 ${url} 占位符（默认 %s）", defaultPullProxyPrefix)
		}
		if u.User != nil {
			return PullProxyConfig{}, errs.Invalid("前缀代理地址不要直接包含账号密码，请填写用户名和密码字段")
		}
		if u.RawQuery != "" || u.Fragment != "" {
			return PullProxyConfig{}, errs.Invalid("前缀代理地址不能包含查询参数或片段")
		}
		if strings.ContainsAny(prefix, " \t\r\n") {
			return PullProxyConfig{}, errs.Invalid("前缀代理地址不能包含空白字符")
		}
		// Preserve ${url}/${image} placeholders verbatim instead of URL-escaping them.
		prefix = strings.TrimRight(prefix, "/")
		out.Prefix = prefix
		out.PrefixUsername = strings.TrimSpace(in.PrefixUsername)
		out.PrefixPassword = in.PrefixPassword
		if out.PrefixPassword != "" && out.PrefixUsername == "" {
			return PullProxyConfig{}, errs.Invalid("填写前缀代理密码时必须同时填写用户名")
		}
		if !cleanProxyCredential(out.PrefixUsername) || !cleanProxyCredential(out.PrefixPassword) {
			return PullProxyConfig{}, errs.Invalid("前缀代理账号或密码包含非法字符")
		}
	}
	httpProxy := strings.TrimSpace(in.HTTPProxy)
	if httpProxy != "" {
		if !strings.Contains(httpProxy, "://") {
			httpProxy = "http://" + httpProxy
		}
		u, err := url.Parse(httpProxy)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return PullProxyConfig{}, errs.Invalid("HTTP 代理地址必须形如 http://host:port 或 https://host:port")
		}
		user := strings.TrimSpace(in.HTTPProxyUsername)
		pass := in.HTTPProxyPassword
		if u.User != nil {
			if user == "" && pass == "" {
				user = u.User.Username()
				pass, _ = u.User.Password()
			}
			u.User = nil
		}
		if !cleanProxyCredential(user) || !cleanProxyCredential(pass) {
			return PullProxyConfig{}, errs.Invalid("HTTP 代理账号或密码包含非法字符")
		}
		if pass != "" && user == "" {
			return PullProxyConfig{}, errs.Invalid("填写 HTTP 代理密码时必须同时填写用户名")
		}
		out.HTTPProxy = u.String()
		out.HTTPProxyUsername = user
		out.HTTPProxyPassword = pass
	}
	return out, nil
}

func prefixRegistryHost(prefix string) string {
	if prefix == "" {
		return ""
	}
	sample := strings.NewReplacer("${url}", "docker/nginx:latest", "${image}", "nginx:latest").Replace(prefix)
	u, err := url.Parse(sample)
	if err != nil {
		return ""
	}
	return u.Host
}

// dockerHubImagePath returns the repository path (with tag/digest) for a
// Docker Hub image, or false when the image belongs to another registry.
func dockerHubImagePath(image string) (string, bool) {
	img := strings.TrimSpace(image)
	if img == "" {
		return "", false
	}
	for _, h := range []string{"docker.io/", "index.docker.io/", "registry-1.docker.io/"} {
		if strings.HasPrefix(img, h) {
			img = strings.TrimPrefix(img, h)
			break
		}
	}
	if i := strings.IndexByte(img, '/'); i >= 0 {
		first := img[:i]
		if strings.ContainsAny(first, ".:") || first == "localhost" {
			return "", false
		}
		if strings.HasPrefix(img, "library/") {
			img = strings.TrimPrefix(img, "library/")
		}
	}
	return img, true
}

// rewritePullImage maps Docker Hub image references through the configured
// prefix mirror (for example nginx:latest -> v4.gh-proxy.org/docker/nginx:latest).
func rewritePullImage(prefix, image string) (string, bool) {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		return image, false
	}
	repoPath, ok := dockerHubImagePath(image)
	if !ok {
		return image, false
	}
	mirrorHost := prefixRegistryHost(prefix)
	if mirrorHost != "" && strings.HasPrefix(strings.TrimSpace(image), mirrorHost+"/") {
		return image, false
	}
	dockerPath := "docker/" + repoPath
	rendered := prefix
	switch {
	case strings.Contains(rendered, "${url}"):
		rendered = strings.ReplaceAll(rendered, "${url}", dockerPath)
	case strings.Contains(rendered, "${image}"):
		rendered = strings.ReplaceAll(rendered, "${image}", repoPath)
	default:
		base := strings.TrimRight(rendered, "/")
		if strings.HasSuffix(base, "/docker") {
			rendered = base + "/" + repoPath
		} else {
			rendered = base + "/" + dockerPath
		}
	}
	rendered = strings.TrimRight(rendered, "/")
	if !strings.Contains(rendered, "://") {
		rendered = "https://" + rendered
	}
	u, err := url.Parse(rendered)
	if err != nil || u.Host == "" {
		return image, false
	}
	target := strings.TrimSuffix(u.Host+u.Path, "/")
	if target == "" || target == image || !validImageRef(target) {
		return image, false
	}
	return target, true
}

func (s *Service) resolvePullImage(image string) (string, bool) {
	cfg := s.loadPullProxyConfig()
	return rewritePullImage(cfg.Prefix, image)
}

func (s *Service) getPullProxyConfig() map[string]any {
	cfg := s.loadPullProxyConfig()
	return map[string]any{
		"config":           cfg,
		"default_prefix":   defaultPullProxyPrefix,
		"docker_auth_path": "/root/.docker/config.json",
		"http_proxy_file":  "/etc/systemd/system/docker.service.d/nexpanel-http-proxy.conf",
	}
}

func proxyURLWithAuth(raw, user, pass string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if user != "" || pass != "" {
		u.User = url.UserPassword(user, pass)
	} else {
		u.User = nil
	}
	return u.String()
}

func desiredDockerProxyFile(cfg PullProxyConfig) string {
	if cfg.HTTPProxy == "" {
		return ""
	}
	proxyURL := proxyURLWithAuth(cfg.HTTPProxy, cfg.HTTPProxyUsername, cfg.HTTPProxyPassword)
	noProxy := []string{"localhost", "127.0.0.1", "::1"}
	if host := prefixRegistryHost(cfg.Prefix); host != "" {
		noProxy = append(noProxy, host)
	}
	sort.Strings(noProxy)
	// Keep loopback entries first for readability while including mirror host.
	ordered := []string{"localhost", "127.0.0.1", "::1"}
	seen := map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true}
	for _, item := range noProxy {
		if !seen[item] {
			seen[item] = true
			ordered = append(ordered, item)
		}
	}
	var b strings.Builder
	b.WriteString("# Managed by NexPanel containers.app-store\n[Service]\n")
	b.WriteString("Environment=\"HTTP_PROXY=" + proxyURL + "\"\n")
	b.WriteString("Environment=\"HTTPS_PROXY=" + proxyURL + "\"\n")
	b.WriteString("Environment=\"NO_PROXY=" + strings.Join(ordered, ",") + "\"\n")
	return b.String()
}

func (s *Service) writeDockerAuth(cfg PullProxyConfig) (bool, string) {
	if runtime.GOOS == "windows" {
		return false, ""
	}
	host := prefixRegistryHost(cfg.Prefix)
	if host == "" {
		return false, ""
	}
	path := s.hostPath("/root/.docker/config.json")
	doc := map[string]any{}
	if data, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(data))) > 0 {
		if err := json.Unmarshal(data, &doc); err != nil {
			return false, "现有 Docker 凭据文件不是合法 JSON，未写入镜像站账号密码"
		}
	} else if err != nil && !os.IsNotExist(err) {
		return false, "无法读取 Docker 凭据文件，未写入镜像站账号密码"
	}
	auths, _ := doc["auths"].(map[string]any)
	if auths == nil {
		auths = map[string]any{}
	}
	changed := false
	if cfg.PrefixUsername != "" {
		token := base64.StdEncoding.EncodeToString([]byte(cfg.PrefixUsername + ":" + cfg.PrefixPassword))
		next := map[string]any{"auth": token}
		if old, ok := auths[host].(map[string]any); !ok || old["auth"] != token {
			auths[host] = next
			changed = true
		}
	} else if _, exists := auths[host]; exists {
		delete(auths, host)
		changed = true
	}
	if !changed {
		return false, ""
	}
	doc["auths"] = auths
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, "无法创建 Docker 凭据目录"
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return false, "无法生成 Docker 凭据文件"
	}
	data = append(data, '\n')
	tmp := path + ".nexpanel.tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return false, "无法写入 Docker 凭据文件"
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return false, "无法保存 Docker 凭据文件"
	}
	return true, ""
}

func (s *Service) applyDockerHTTPProxy(ctx context.Context, cfg PullProxyConfig) (changed, restarted bool, warning string) {
	if runtime.GOOS == "windows" {
		if cfg.HTTPProxy != "" {
			warning = "Windows 请在 Docker Desktop 设置中配置 HTTP 代理"
		}
		return false, false, warning
	}
	path := s.hostPath("/etc/systemd/system/docker.service.d/nexpanel-http-proxy.conf")
	want := desiredDockerProxyFile(cfg)
	existing, readErr := os.ReadFile(path)
	exists := readErr == nil
	if want == "" {
		if !exists {
			return false, false, ""
		}
		if err := os.Remove(path); err != nil {
			return false, false, "移除 Docker 代理配置失败"
		}
		changed = true
	} else {
		if exists && string(existing) == want {
			return false, false, ""
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return false, false, "无法创建 Docker systemd 代理配置目录"
		}
		tmp := path + ".nexpanel.tmp"
		if err := os.WriteFile(tmp, []byte(want), 0o600); err != nil {
			return false, false, "无法写入 Docker 代理配置"
		}
		if err := os.Rename(tmp, path); err != nil {
			_ = os.Remove(tmp)
			return false, false, "无法保存 Docker 代理配置"
		}
		changed = true
	}
	if _, ok := s.detectRuntimeNamed("docker"); !ok {
		return changed, false, "未检测到 Docker，代理配置将在 Docker 启动后生效"
	}
	tool, toolPath, ok := s.serviceTool()
	if !ok {
		return changed, false, "未检测到 systemd/service，代理配置已写入文件，请手动重启 Docker"
	}
	steps := []installStep{}
	if tool == "systemctl" {
		if okStep, _ := s.runInstallStep(ctx, &steps, toolPath, "systemctl", "重载 systemd", 60*time.Second, []string{"daemon-reload"}, nil); !okStep {
			return changed, false, "Docker 代理配置已保存，但重载 systemd 失败"
		}
	}
	var argv []string
	switch tool {
	case "systemctl":
		argv = []string{"restart", "docker"}
	case "service":
		argv = []string{"docker", "restart"}
	case "rc-service":
		argv = []string{"docker", "restart"}
	case "sv":
		argv = []string{"restart", "docker"}
	}
	if len(argv) == 0 {
		return changed, false, "Docker 代理配置已保存，请手动重启 Docker"
	}
	okStep, msg := s.runInstallStep(ctx, &steps, toolPath, "service", "重启 Docker 服务", serviceRestartTimeout, argv, nil)
	if !okStep {
		if tool == "systemctl" {
			_, _ = s.runInstallStep(ctx, &steps, toolPath, "service", "清理 Docker 服务失败计数", serviceRestartTimeout, []string{"reset-failed", "docker"}, nil)
			okStep, _ = s.runInstallStep(ctx, &steps, toolPath, "service", "重新启动 Docker 服务", serviceRestartTimeout, []string{"start", "docker"}, nil)
		}
	}
	if !okStep {
		return changed, false, "Docker 代理配置已保存，但重启 Docker 服务失败：" + msg
	}
	return changed, true, ""
}

func (s *Service) opRuntimePullProxyGet(ctx context.Context, args map[string]any) (any, *errs.Error) {
	if err := allowArgs("runtime_pull_proxy_get", args); err != nil {
		return nil, err
	}
	return s.getPullProxyConfig(), nil
}

func (s *Service) opRuntimePullProxySet(ctx context.Context, args map[string]any) (any, *errs.Error) {
	if err := allowArgs("runtime_pull_proxy_set", args,
		"prefix", "prefix_username", "prefix_password",
		"http_proxy", "http_proxy_username", "http_proxy_password",
		"allow_direct_fallback",
	); err != nil {
		return nil, err
	}
	in := PullProxyConfig{
		Prefix:            stringArgDefault(args, "prefix"),
		PrefixUsername:    stringArgDefault(args, "prefix_username"),
		PrefixPassword:    stringArgDefault(args, "prefix_password"),
		HTTPProxy:         stringArgDefault(args, "http_proxy"),
		HTTPProxyUsername: stringArgDefault(args, "http_proxy_username"),
		HTTPProxyPassword: stringArgDefault(args, "http_proxy_password"),
	}
	if v, ok := args["allow_direct_fallback"]; ok {
		b, isBool := v.(bool)
		if !isBool {
			return nil, errs.Invalid("allow_direct_fallback 必须是布尔值")
		}
		in.AllowDirectFallback = b
	}
	cfg, err := normalizePullProxyConfig(in)
	if err != nil {
		return nil, err
	}
	if err := s.savePullProxyConfig(cfg); err != nil {
		return nil, err
	}
	authChanged, authWarning := s.writeDockerAuth(cfg)
	proxyChanged, restarted, warning := s.applyDockerHTTPProxy(ctx, cfg)
	if warning == "" {
		warning = authWarning
	}
	return map[string]any{
		"ok":             true,
		"config":         cfg,
		"default_prefix": defaultPullProxyPrefix,
		"saved":          true,
		"auth_written":   authChanged,
		"proxy_changed":  proxyChanged,
		"restarted":      restarted,
		"warning":        warning,
	}, nil
}

func stringArgDefault(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	if v, ok := args[key]; ok && v != nil {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}
