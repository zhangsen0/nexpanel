package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/config"
)

func TestSaveDownloadSettingsPersistsAndValidates(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.ConfigDir = dir
	cfg.ConfigPath = filepath.Join(dir, "paneld.json")
	app := &App{Cfg: cfg}

	out, e := app.SaveDownloadSettings(DownloadSettings{
		Prefix: "https://v4.gh-proxy.org/${url}", PrefixUsername: "u", PrefixPassword: "p",
		HTTPProxy: "http://proxy.local:8080", HTTPProxyUsername: "hu", HTTPProxyPassword: "hp",
		AllowDirectFallback: true,
	})
	if e != nil {
		t.Fatalf("SaveDownloadSettings: %v", e)
	}
	if out.Prefix != "https://v4.gh-proxy.org/${url}" || out.HTTPProxy != "http://proxy.local:8080" || out.HTTPProxyUsername != "hu" {
		t.Fatalf("unexpected view: %+v", out)
	}
	raw, err := os.ReadFile(cfg.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	dl := saved["download"].(map[string]any)
	if dl["http_proxy"] != "http://hu:hp@proxy.local:8080" {
		t.Fatalf("unexpected saved http_proxy: %v", dl["http_proxy"])
	}
	proxies := dl["proxies"].([]any)
	p := proxies[0].(map[string]any)
	if p["prefix"] != "https://v4.gh-proxy.org/${url}" || p["username"] != "u" || p["password"] != "p" {
		t.Fatalf("unexpected saved proxy: %+v", p)
	}
	if _, e := app.SaveDownloadSettings(DownloadSettings{Prefix: "ftp://bad"}); e == nil {
		t.Fatal("expected invalid prefix error")
	}
	if _, e := app.SaveDownloadSettings(DownloadSettings{Prefix: "", AllowDirectFallback: false}); e == nil {
		t.Fatal("expected no-candidate error")
	}
}
