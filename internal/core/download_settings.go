package core

import (
	"net/url"
	"path/filepath"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/config"
	"github.com/zhangsen0/nexpanel/internal/errs"
)

// DownloadSettings is the administrator-facing unified proxy configuration
// used by panel updates, the plugin market and plugin package downloads.
type DownloadSettings struct {
	Prefix              string `json:"prefix"`
	PrefixUsername      string `json:"prefix_username,omitempty"`
	PrefixPassword      string `json:"prefix_password,omitempty"`
	HTTPProxy           string `json:"http_proxy,omitempty"`
	HTTPProxyUsername   string `json:"http_proxy_username,omitempty"`
	HTTPProxyPassword   string `json:"http_proxy_password,omitempty"`
	AllowDirectFallback bool   `json:"allow_direct_fallback"`
	DefaultPrefix       string `json:"default_prefix,omitempty"`
}

func (a *App) currentDownloadSettings() DownloadSettings {
	out := DownloadSettings{
		AllowDirectFallback: a.Cfg.Download.AllowDirectFallback,
		DefaultPrefix:       config.DefaultDownloadProxyPrefix,
	}
	// Prefer the built-in gh-proxy entry; otherwise expose the first enabled
	// prefix proxy so older installs can be migrated through the UI.
	for _, p := range a.Cfg.Download.Proxies {
		if p.ID == "gh-proxy" {
			out.Prefix, out.PrefixUsername, out.PrefixPassword = p.Prefix, p.Username, p.Password
			break
		}
	}
	if out.Prefix == "" {
		for _, p := range a.Cfg.Download.Proxies {
			if p.Enabled && p.Prefix != "" {
				out.Prefix, out.PrefixUsername, out.PrefixPassword = p.Prefix, p.Username, p.Password
				break
			}
		}
	}
	if raw := strings.TrimSpace(a.Cfg.Download.HTTPProxy); raw != "" {
		if u, err := url.Parse(raw); err == nil && u.Host != "" {
			if u.User != nil {
				out.HTTPProxyUsername = u.User.Username()
				out.HTTPProxyPassword, _ = u.User.Password()
				u.User = nil
			}
			out.HTTPProxy = u.String()
		} else {
			out.HTTPProxy = raw
		}
	}
	return out
}

// DownloadSettings returns the current unified proxy settings.
func (a *App) DownloadSettings() DownloadSettings { return a.currentDownloadSettings() }

// SaveDownloadSettings validates, persists and hot-applies download proxy
// settings to the market/plugin downloader and the panel updater.
func (a *App) SaveDownloadSettings(in DownloadSettings) (DownloadSettings, *errs.Error) {
	prefix := strings.TrimSpace(in.Prefix)
	prefixUser := strings.TrimSpace(in.PrefixUsername)
	prefixPass := in.PrefixPassword
	if prefix != "" {
		test := strings.ReplaceAll(prefix, "${url}", "https://github.com/example/release")
		u, err := url.Parse(test)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return DownloadSettings{}, errs.Invalid("前缀代理地址必须是以 https:// 开头的绝对地址，可使用 ${url} 占位符（默认 " + config.DefaultDownloadProxyPrefix + "）")
		}
		if u.User != nil {
			return DownloadSettings{}, errs.Invalid("前缀代理地址不要直接包含账号密码，请填写用户名和密码字段")
		}
	} else {
		prefixUser, prefixPass = "", ""
	}
	httpProxy := strings.TrimSpace(in.HTTPProxy)
	httpUser := strings.TrimSpace(in.HTTPProxyUsername)
	httpPass := in.HTTPProxyPassword
	if httpProxy != "" {
		if !strings.Contains(httpProxy, "://") {
			httpProxy = "http://" + httpProxy
		}
		u, err := url.Parse(httpProxy)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return DownloadSettings{}, errs.Invalid("HTTP 代理地址必须形如 http://host:port 或 https://host:port")
		}
		existingUser := ""
		existingPass := ""
		if u.User != nil {
			existingUser = u.User.Username()
			existingPass, _ = u.User.Password()
		}
		if httpUser == "" && httpPass == "" && existingUser != "" {
			httpUser, httpPass = existingUser, existingPass
		}
		if httpUser != "" || httpPass != "" {
			u.User = url.UserPassword(httpUser, httpPass)
		} else {
			u.User = nil
		}
		httpProxy = u.String()
	} else {
		httpUser, httpPass = "", ""
	}
	allowDirect := in.AllowDirectFallback
	if prefix == "" && !allowDirect {
		if httpProxy == "" {
			return DownloadSettings{}, errs.Invalid("未配置任何代理时必须允许直连回退")
		}
	}
	next := a.Cfg
	next.Download.AllowDirectFallback = allowDirect
	next.Download.HTTPProxy = httpProxy
	next.Download.Proxies = []config.Proxy{}
	if prefix != "" {
		next.Download.Proxies = []config.Proxy{{
			ID: "gh-proxy", Prefix: prefix, Enabled: true, Priority: 10,
			Hosts:    []string{"github.com", "githubusercontent.com"},
			Username: prefixUser, Password: prefixPass,
		}}
	}
	path := next.ConfigPath
	if path == "" {
		path = filepath.Join(next.ConfigDir, "paneld.json")
	}
	if err := config.Save(path, next); err != nil {
		return DownloadSettings{}, errs.Wrap(err)
	}
	a.Cfg = next
	if a.Market != nil {
		a.Market.UpdateDownloadConfig(next.Download)
	}
	if a.Update != nil {
		a.Update.ReloadDownloadConfig(next.Download)
	}
	return a.currentDownloadSettings(), nil
}
