package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/config"
	"github.com/zhangsen0/nexpanel/internal/market/github"
	"github.com/zhangsen0/nexpanel/internal/storage"
)

func TestOfficialMarketSourceMigratesToConfiguredRepo(t *testing.T) {
	root := t.TempDir()
	cfg := config.Default()
	cfg.DataDir = filepath.Join(root, "data")
	cfg.LogDir = filepath.Join(root, "logs")
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := storage.Open(cfg.DataDir, storage.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	old := github.Source{
		ID: "official", RepoURL: "https://github.com/zhangsen0/nexpanel-market",
		Ref: "main", IndexPath: "index.json", Enabled: true,
		TrustKeyID: cfg.OfficialTrustKeyID, PublicKey: cfg.OfficialPublicKey,
		RefreshIntervalMinutes: 360,
	}
	if err := st.Put(marketSourcesNS, "official", old); err != nil {
		t.Fatal(err)
	}
	ms, err := NewMarketService(cfg, st, nil, "0.1.0", "linux/amd64", nil)
	if err != nil {
		t.Fatalf("NewMarketService: %v", err)
	}
	views, e := ms.Sources(context.Background())
	if e != nil {
		t.Fatalf("Sources: %+v", e)
	}
	list, ok := views.([]SourceView)
	if !ok || len(list) != 1 {
		t.Fatalf("unexpected Sources result: %#v", views)
	}
	if list[0].RepoURL != cfg.OfficialMarketRepo {
		t.Fatalf("in-memory source URL = %q, want %q", list[0].RepoURL, cfg.OfficialMarketRepo)
	}
	var persisted github.Source
	found, err := st.GetJSON(marketSourcesNS, "official", &persisted)
	if err != nil || !found {
		t.Fatalf("read persisted source: found=%v err=%v", found, err)
	}
	if persisted.RepoURL != cfg.OfficialMarketRepo {
		t.Fatalf("persisted source URL = %q, want %q", persisted.RepoURL, cfg.OfficialMarketRepo)
	}
}

func TestMarketSourceJSONShape(t *testing.T) {
	// Guard the market migration against accidental shape changes in the
	// persisted official source record.
	var src github.Source
	if err := json.Unmarshal([]byte(`{"id":"official","repo_url":"https://example.com/a","ref":"main","index_path":"index.json"}`), &src); err != nil {
		t.Fatal(err)
	}
	if src.ID != "official" || src.RepoURL != "https://example.com/a" {
		t.Fatalf("unexpected source: %+v", src)
	}
}
