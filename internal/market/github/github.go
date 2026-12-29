// Package github implements the GitHub-backed plugin market source: URL
// derivation from repository + ref, the static market index/record format
// (architecture section 6.8), signature fetching and compatibility-based
// version selection.
package github

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/market/signature"
	"github.com/zhangsen0/nexpanel/internal/plugin/manifest"
)

// Metadata size bounds.
const (
	MaxIndexBytes     = 4 << 20
	MaxRecordBytes    = 4 << 20
	MaxSignatureBytes = signature.MaxSignatureFileBytes

	DefaultRefreshIntervalMinutes = 360
	SchemaVersion                 = 1
)

var (
	idRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,127}$`)
	semverRe  = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	repoSegRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	sha256Re  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Source is one configured market source (architecture section 6.2).
type Source struct {
	ID                     string `json:"id"`
	RepoURL                string `json:"repo_url"`
	Ref                    string `json:"ref"`
	IndexPath              string `json:"index_path"`
	Enabled                bool   `json:"enabled"`
	TrustKeyID             string `json:"trust_key_id"`
	PublicKey              string `json:"public_key,omitempty"` // base64 Ed25519 public key
	RefreshIntervalMinutes int    `json:"refresh_interval_minutes,omitempty"`
	Token                  string `json:"-"` // read-only repository token; never serialized/logged
}

// Index is the top-level market index.
type Index struct {
	SchemaVersion int           `json:"schema_version"`
	MarketID      string        `json:"market_id"`
	Name          string        `json:"name"`
	GeneratedAt   string        `json:"generated_at"`
	Categories    string        `json:"categories"`
	Plugins       []IndexPlugin `json:"plugins"`
}

// IndexPlugin is one plugin listed by the index. It only points at the
// record file; versions and artifacts live in the record.
type IndexPlugin struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Category     string `json:"category"`
	Record       string `json:"record"`
	LatestStable string `json:"latest_stable,omitempty"`
	LatestBeta   string `json:"latest_beta,omitempty"`
}

// Record is a plugin record file (plugins/<plugin-id>.json).
type Record struct {
	SchemaVersion int             `json:"schema_version"`
	ID            string          `json:"id"`
	Name          string          `json:"name"`
	Description   string          `json:"description"`
	Author        string          `json:"author"`
	Repository    string          `json:"repository"`
	Versions      []RecordVersion `json:"versions"`
}

// RecordVersion is one downloadable plugin version.
type RecordVersion struct {
	Version        string   `json:"version"`
	Channel        string   `json:"channel"`
	MinCoreVersion string   `json:"min_core_version"`
	Platforms      []string `json:"platforms"`
	ManifestPath   string   `json:"manifest_path"`
	ArchiveURL     string   `json:"archive_url"`
	SizeBytes      int64    `json:"size_bytes"`
	SHA256         string   `json:"sha256"`
	SignatureURL   string   `json:"signature_url"`
	KeyID          string   `json:"key_id"`
}

// Validate checks the source configuration. Token presence is not required.
func (s Source) Validate() error {
	if !idRe.MatchString(s.ID) {
		return errs.Invalid("source id %q is invalid", s.ID)
	}
	if err := s.validateRepoURL(); err != nil {
		return err
	}
	if err := ValidateRef(s.Ref); err != nil {
		return err
	}
	if err := validateRelativePath(s.IndexPath); err != nil {
		return errs.Invalid("source index_path: %v", err)
	}
	if s.RefreshIntervalMinutes < 0 {
		return errs.Invalid("refresh_interval_minutes must not be negative")
	}
	if s.PublicKey != "" {
		if _, err := signature.ParsePublicKey(s.PublicKey); err != nil {
			return errs.Invalid("source public_key: %v", err)
		}
	}
	return nil
}

func (s Source) validateRepoURL() error {
	owner, repo, raw, err := parseRepoURL(s.RepoURL)
	if err != nil {
		return err
	}
	if owner == "" || repo == "" || raw == "" {
		return errs.Invalid("invalid repository URL")
	}
	return nil
}

// parseRepoURL accepts a GitHub repository URL
// (https://github.com/<owner>/<repo>[.git]) or a raw base URL
// (https://raw.githubusercontent.com/<owner>/<repo>). It returns the owner,
// repository and canonical raw base URL.
func parseRepoURL(repoURL string) (owner, repo, rawBase string, err error) {
	u, err := url.Parse(repoURL)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil {
		return "", "", "", errs.Invalid("repo_url must be an absolute https URL")
	}
	if u.RawQuery != "" || u.Fragment != "" || u.Port() != "" {
		return "", "", "", errs.Invalid("repo_url must not contain query, fragment or port")
	}
	segments := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(segments) != 2 {
		return "", "", "", errs.Invalid("repo_url must point at a repository (owner/repo)")
	}
	owner, repo = segments[0], segments[1]
	if !validRepoSegment(owner) || !validRepoSegment(repo) {
		return "", "", "", errs.Invalid("repo_url has an invalid owner or repository name")
	}
	host := strings.ToLower(u.Hostname())
	switch host {
	case "github.com", "www.github.com":
		repo = strings.TrimSuffix(repo, ".git")
		if !validRepoSegment(repo) {
			return "", "", "", errs.Invalid("invalid repository name")
		}
		rawBase = "https://raw.githubusercontent.com/" + owner + "/" + repo
	case "raw.githubusercontent.com":
		if strings.HasSuffix(repo, ".git") {
			return "", "", "", errs.Invalid("raw repo_url must not end in .git")
		}
		rawBase = "https://raw.githubusercontent.com/" + owner + "/" + repo
	default:
		return "", "", "", errs.Invalid("unsupported repository host %q (want github.com or raw.githubusercontent.com)", host)
	}
	return owner, repo, rawBase, nil
}

func validRepoSegment(s string) bool {
	return s != "" && s != "." && s != ".." && repoSegRe.MatchString(s) && !strings.Contains(s, "..")
}

// ValidateRef validates a branch, tag or full commit reference. It follows
// git-check-ref-format rules closely enough to prevent traversal and URL
// or option injection.
func ValidateRef(ref string) error {
	if ref == "" {
		return errs.Invalid("ref is required")
	}
	if len(ref) > 255 {
		return errs.Invalid("ref is too long")
	}
	if ref == "@" {
		return errs.Invalid("ref must not be '@'")
	}
	if strings.HasPrefix(ref, "-") || strings.HasPrefix(ref, "/") || strings.HasSuffix(ref, "/") {
		return errs.Invalid("ref %q has an invalid prefix or suffix", ref)
	}
	if strings.HasSuffix(ref, ".") || strings.HasSuffix(ref, ".lock") {
		return errs.Invalid("ref %q has an invalid suffix", ref)
	}
	if strings.Contains(ref, "..") || strings.Contains(ref, "//") || strings.Contains(ref, "@{") {
		return errs.Invalid("ref %q contains a forbidden sequence", ref)
	}
	for _, r := range ref {
		if r <= 0x20 || r == 0x7f {
			return errs.Invalid("ref contains whitespace or control characters")
		}
		switch r {
		case '~', '^', ':', '?', '*', '[', '\\':
			return errs.Invalid("ref contains forbidden character %q", r)
		}
	}
	for _, seg := range strings.Split(ref, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") || strings.HasSuffix(seg, ".lock") {
			return errs.Invalid("ref %q has an invalid path component", ref)
		}
	}
	return nil
}

// validateRelativePath rejects absolute, traversal and platform-escape paths
// used inside a market repository or URL.
func validateRelativePath(p string) error {
	if p == "" {
		return fmt.Errorf("path is empty")
	}
	if len(p) > 1024 {
		return fmt.Errorf("path is too long")
	}
	if strings.ContainsRune(p, 0) || strings.Contains(p, "\\") || strings.HasPrefix(p, "/") {
		return fmt.Errorf("path must be relative with forward slashes")
	}
	if len(p) >= 2 && p[1] == ':' {
		return fmt.Errorf("drive-letter paths are not allowed")
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("path contains control characters")
		}
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("path contains an empty, '.' or '..' segment")
		}
		if strings.ContainsAny(seg, ":?#") {
			return fmt.Errorf("path contains a reserved URL character")
		}
	}
	return nil
}

// RawURL derives a raw.githubusercontent.com URL for path at src.Ref.
func RawURL(src Source, path string) (string, error) {
	_, _, rawBase, err := parseRepoURL(src.RepoURL)
	if err != nil {
		return "", err
	}
	if err := ValidateRef(src.Ref); err != nil {
		return "", err
	}
	if err := validateRelativePath(path); err != nil {
		return "", errs.Invalid("path: %v", err)
	}
	return rawBase + "/" + escapePath(src.Ref) + "/" + escapePath(path), nil
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

// IndexSignaturePath returns the repository-relative signature path for an
// index file (index.json -> signatures/index.json.sig).
func IndexSignaturePath(indexPath string) string {
	return "signatures/" + indexPath + ".sig"
}

// RecordSignaturePath returns the repository-relative signature path for a
// plugin record version.
func RecordSignaturePath(pluginID, version string) (string, error) {
	if !idRe.MatchString(pluginID) {
		return "", errs.Invalid("invalid plugin id %q", pluginID)
	}
	if !semverRe.MatchString(version) {
		return "", errs.Invalid("invalid plugin version %q", version)
	}
	return "signatures/plugins/" + pluginID + "/" + version + ".json.sig", nil
}

// Validate checks an index and all its listed plugins.
func (idx *Index) Validate() error {
	if idx == nil {
		return errs.Invalid("index is nil")
	}
	if idx.SchemaVersion != SchemaVersion {
		return errs.Invalid("index schema_version must be %d", SchemaVersion)
	}
	if !idRe.MatchString(idx.MarketID) {
		return errs.Invalid("index market_id is invalid")
	}
	if strings.TrimSpace(idx.Name) == "" {
		return errs.Invalid("index name is required")
	}
	if _, err := time.Parse(time.RFC3339, idx.GeneratedAt); err != nil {
		return errs.Invalid("index generated_at must be RFC3339")
	}
	if err := validateRelativePath(idx.Categories); err != nil {
		return errs.Invalid("index categories: %v", err)
	}
	seenID := map[string]bool{}
	seenRecord := map[string]bool{}
	for i, p := range idx.Plugins {
		if !idRe.MatchString(p.ID) {
			return errs.Invalid("index plugins[%d].id is invalid", i)
		}
		if seenID[p.ID] {
			return errs.Invalid("index plugins[%d]: duplicate plugin id %q", i, p.ID)
		}
		seenID[p.ID] = true
		if strings.TrimSpace(p.Name) == "" {
			return errs.Invalid("index plugins[%d].name is required", i)
		}
		if strings.TrimSpace(p.Category) == "" {
			return errs.Invalid("index plugins[%d].category is required", i)
		}
		if err := validateRelativePath(p.Record); err != nil {
			return errs.Invalid("index plugins[%d].record: %v", i, err)
		}
		if seenRecord[p.Record] {
			return errs.Invalid("index plugins[%d].record: duplicate record path", i)
		}
		seenRecord[p.Record] = true
		if p.LatestStable != "" && !semverRe.MatchString(p.LatestStable) {
			return errs.Invalid("index plugins[%d].latest_stable is not SemVer", i)
		}
		if p.LatestBeta != "" && !semverRe.MatchString(p.LatestBeta) {
			return errs.Invalid("index plugins[%d].latest_beta is not SemVer", i)
		}
	}
	return nil
}

// Validate checks a plugin record and all of its versions.
func (r *Record) Validate() error {
	if r == nil {
		return errs.Invalid("record is nil")
	}
	if r.SchemaVersion != SchemaVersion {
		return errs.Invalid("record schema_version must be %d", SchemaVersion)
	}
	if !idRe.MatchString(r.ID) {
		return errs.Invalid("record id is invalid")
	}
	if strings.TrimSpace(r.Name) == "" || strings.TrimSpace(r.Description) == "" || strings.TrimSpace(r.Author) == "" {
		return errs.Invalid("record name, description and author are required")
	}
	if err := validateHTTPSURL(r.Repository); err != nil {
		return errs.Invalid("record repository: %v", err)
	}
	if len(r.Versions) == 0 {
		return errs.Invalid("record must list at least one version")
	}
	seen := map[string]bool{}
	for i, v := range r.Versions {
		if !semverRe.MatchString(v.Version) {
			return errs.Invalid("record versions[%d].version is not SemVer", i)
		}
		if seen[v.Version] {
			return errs.Invalid("record versions[%d]: duplicate version %q", i, v.Version)
		}
		seen[v.Version] = true
		if v.Channel != "stable" && v.Channel != "beta" {
			return errs.Invalid("record versions[%d].channel must be stable or beta", i)
		}
		if !semverRe.MatchString(v.MinCoreVersion) {
			return errs.Invalid("record versions[%d].min_core_version is not SemVer", i)
		}
		if len(v.Platforms) == 0 {
			return errs.Invalid("record versions[%d].platforms must not be empty", i)
		}
		seenPlat := map[string]bool{}
		for _, p := range v.Platforms {
			if !validPlatform(p) {
				return errs.Invalid("record versions[%d]: unsupported platform %q", i, p)
			}
			if seenPlat[p] {
				return errs.Invalid("record versions[%d]: duplicate platform %q", i, p)
			}
			seenPlat[p] = true
		}
		if err := validateRelativePath(v.ManifestPath); err != nil {
			return errs.Invalid("record versions[%d].manifest_path: %v", i, err)
		}
		if err := validateHTTPSURL(v.ArchiveURL); err != nil {
			return errs.Invalid("record versions[%d].archive_url: %v", i, err)
		}
		if v.SizeBytes <= 0 {
			return errs.Invalid("record versions[%d].size_bytes must be positive", i)
		}
		if !sha256Re.MatchString(v.SHA256) {
			return errs.Invalid("record versions[%d].sha256 must be 64 lowercase hex characters", i)
		}
		if err := validateHTTPSURL(v.SignatureURL); err != nil {
			return errs.Invalid("record versions[%d].signature_url: %v", i, err)
		}
		if strings.TrimSpace(v.KeyID) == "" {
			return errs.Invalid("record versions[%d].key_id is required", i)
		}
	}
	return nil
}

func validateHTTPSURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil {
		return fmt.Errorf("must be an absolute https URL without credentials")
	}
	return nil
}

func validPlatform(p string) bool {
	switch p {
	case "linux/amd64", "linux/arm64", "windows/amd64":
		return true
	}
	return false
}

// ParseIndex strictly decodes and validates a market index. Object field
// order is irrelevant; unknown fields are rejected.
func ParseIndex(raw []byte) (*Index, error) {
	var idx Index
	if err := strictDecode(raw, &idx); err != nil {
		return nil, errs.Invalid("invalid market index: %v", err)
	}
	if err := idx.Validate(); err != nil {
		return nil, err
	}
	return &idx, nil
}

// ParseRecord strictly decodes and validates a plugin record.
func ParseRecord(raw []byte) (*Record, error) {
	var rec Record
	if err := strictDecode(raw, &rec); err != nil {
		return nil, errs.Invalid("invalid plugin record: %v", err)
	}
	if err := rec.Validate(); err != nil {
		return nil, err
	}
	return &rec, nil
}

func strictDecode(raw []byte, out any) error {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return fmt.Errorf("multiple JSON values")
		}
		return fmt.Errorf("trailing data: %v", err)
	}
	return nil
}

// CompareSemver compares two SemVer strings (delegating to the manifest
// package so compatibility rules are shared).
func CompareSemver(a, b string) int { return manifest.CompareSemver(a, b) }
