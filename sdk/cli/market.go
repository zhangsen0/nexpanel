package cli

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/market/signature"
)

type marketRecord struct {
	SchemaVersion int                   `json:"schema_version"`
	ID            string                `json:"id"`
	Name          string                `json:"name"`
	Description   string                `json:"description"`
	Author        string                `json:"author"`
	Repository    string                `json:"repository"`
	Versions      []marketRecordVersion `json:"versions"`
}

type marketRecordVersion struct {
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

func runMarket(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: nexpanel market prepare-publish [--market=official] [--dir=.] [--repository=URL] [--out=FILE]")
		return 2
	}
	switch args[0] {
	case "prepare-publish":
		return runMarketPreparePublish(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		fmt.Fprintln(stdout, "usage: nexpanel market prepare-publish [--market=official] [--dir=.] [--repository=URL] [--out=FILE] [--channel=stable] [--key-id=ID] [--key-file=FILE]")
		return 0
	default:
		return failf(stderr, "unknown market command %q", args[0])
	}
}

func validateHTTPSURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("must be an absolute https:// URL, got %q", raw)
	}
	return nil
}

func loadEd25519PrivateKey(path string) (ed25519.PrivateKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read key file: %w", err)
	}
	trimmed := strings.TrimSpace(string(raw))
	if block, _ := pem.Decode(raw); block != nil {
		key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse PKCS#8 private key: %w", err)
		}
		priv, ok := key.(ed25519.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("key file does not contain an Ed25519 private key")
		}
		return priv, nil
	}
	data := []byte(trimmed)
	if decoded, err := base64.StdEncoding.DecodeString(trimmed); err == nil {
		data = decoded
	}
	switch len(data) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(data), nil
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(append([]byte(nil), data...)), nil
	}
	return nil, fmt.Errorf("unsupported Ed25519 key encoding (want PKCS#8 PEM, base64 seed, 64-byte key or base64 64-byte key)")
}

func runMarketPreparePublish(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("market prepare-publish", flag.ContinueOnError)
	fs.SetOutput(stderr)
	marketName := fs.String("market", "official", "market id the record is prepared for")
	dir := fs.String("dir", ".", "plugin project directory")
	repository := fs.String("repository", "", "HTTPS URL of the plugin repository (required)")
	out := fs.String("out", "", "write the record JSON to this file (default: stdout)")
	channel := fs.String("channel", "stable", "release channel: stable or beta")
	keyID := fs.String("key-id", "", "signing key id (required with --key-file)")
	keyFile := fs.String("key-file", "", "Ed25519 private key file for offline/local signing (optional)")
	author := fs.String("author", "", "record author (default: manifest vendor)")
	archiveURL := fs.String("archive-url", "", "override archive_url")
	signatureURL := fs.String("signature-url", "", "override signature_url")
	noBuild := fs.Bool("no-build", false, "use the existing dist artifact instead of rebuilding")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: nexpanel market prepare-publish [--market=official] [--dir=.] [--repository=URL] [--out=FILE] [--channel=stable] [--key-id=ID] [--key-file=FILE]")
		fs.PrintDefaults()
	}
	positional, code := parseFlags(fs, args, stderr)
	if code >= 0 {
		return code
	}
	if len(positional) != 0 {
		fs.Usage()
		return 2
	}
	if strings.TrimSpace(*marketName) == "" {
		return failf(stderr, "--market must not be empty")
	}
	if strings.TrimSpace(*repository) == "" {
		return failf(stderr, "--repository is required (for example https://github.com/you/your-plugin)")
	}
	repo := strings.TrimRight(*repository, "/")
	if err := validateHTTPSURL(repo); err != nil {
		return failf(stderr, "--repository: %v", err)
	}
	if *channel != "stable" && *channel != "beta" {
		return failf(stderr, "--channel must be stable or beta")
	}
	// Records for the official market may publish official core.* plugins.
	// Third-party markets keep the reserved namespace blocked.
	allowOfficialNamespace := *marketName == "official"
	prep, err := prepareProject(*dir, allowOfficialNamespace)
	if err != nil {
		return failf(stderr, "%v", err)
	}
	artifact := filepath.Join(prep.Dir, "dist", fmt.Sprintf("%s-%s.nxp", prep.Manifest.ID, prep.Manifest.Version))
	if !*noBuild {
		built, err := buildProject(*dir, allowOfficialNamespace, false)
		if err != nil {
			return failf(stderr, "%v", err)
		}
		printWarnings(stderr, built.Warnings)
		artifact = built.Artifact
	}
	zipBytes, err := os.ReadFile(artifact)
	if err != nil {
		return failf(stderr, "read artifact %s: %v (run `nexpanel plugin build` first)", artifact, err)
	}
	sha := sha256Hex(zipBytes)
	version := prep.Manifest.Version
	base := filepath.Base(artifact)
	aURL := *archiveURL
	if aURL == "" {
		aURL = fmt.Sprintf("%s/releases/download/v%s/%s", repo, version, base)
	}
	if err := validateHTTPSURL(aURL); err != nil {
		return failf(stderr, "--archive-url: %v", err)
	}
	sURL := *signatureURL
	if sURL == "" {
		sURL = fmt.Sprintf("%s/releases/download/v%s/%s.sig", repo, version, strings.TrimSuffix(base, ".nxp"))
	}
	if err := validateHTTPSURL(sURL); err != nil {
		return failf(stderr, "--signature-url: %v", err)
	}
	keyIDVal := *keyID
	sigPath := strings.TrimSuffix(artifact, ".nxp") + ".sig"
	signed := *keyFile != ""
	if signed {
		if keyIDVal == "" {
			return failf(stderr, "--key-id is required when signing with --key-file")
		}
		priv, err := loadEd25519PrivateKey(*keyFile)
		if err != nil {
			return failf(stderr, "%v", err)
		}
		canonical, err := signature.CanonicalJSON(map[string]any{
			"id":      prep.Manifest.ID,
			"version": version,
			"sha256":  sha,
		})
		if err != nil {
			return failf(stderr, "canonical JSON: %v", err)
		}
		sig := signature.Sign(canonical, priv)
		if sig == nil {
			return failf(stderr, "signing failed")
		}
		if err := signature.WriteSig(sigPath, sig); err != nil {
			return failf(stderr, "write signature: %v", err)
		}
		fmt.Fprintf(stderr, "signed package: %s\n", filepath.ToSlash(sigPath))
	} else {
		if keyIDVal == "" {
			keyIDVal = "UNSIGNED-PLACEHOLDER"
		}
		placeholder := filepath.Join(filepath.Dir(artifact), strings.TrimSuffix(filepath.Base(sigPath), ".sig")+".sig.placeholder")
		msg := fmt.Sprintf("PLACEHOLDER — this is not a signature.\nSign the canonical JSON {\"id\":%q,\"sha256\":%q,\"version\":%q} with the protected release Ed25519 key and write the base64 signature to %s.\n", prep.Manifest.ID, sha, version, filepath.Base(sigPath))
		if err := writeFileAtomic(placeholder, []byte(msg), 0o644); err != nil {
			return failf(stderr, "write signature placeholder: %v", err)
		}
		fmt.Fprintf(stderr, "warning: no --key-file supplied; record uses placeholder key_id %q and is NOT signed\n", keyIDVal)
		fmt.Fprintf(stderr, "signature placeholder: %s\n", filepath.ToSlash(placeholder))
	}
	authorVal := *author
	if authorVal == "" {
		authorVal = prep.Manifest.Vendor
	}
	record := marketRecord{
		SchemaVersion: 1,
		ID:            prep.Manifest.ID,
		Name:          prep.Manifest.Name,
		Description:   prep.Manifest.Description,
		Author:        authorVal,
		Repository:    repo,
		Versions: []marketRecordVersion{{
			Version:        version,
			Channel:        *channel,
			MinCoreVersion: prep.Manifest.MinCoreVersion,
			Platforms:      append([]string(nil), prep.Manifest.Platforms...),
			ManifestPath:   "plugin.json",
			ArchiveURL:     aURL,
			SizeBytes:      int64(len(zipBytes)),
			SHA256:         sha,
			SignatureURL:   sURL,
			KeyID:          keyIDVal,
		}},
	}
	if record.Author == "" || record.Description == "" || record.Name == "" {
		return failf(stderr, "manifest name, description and vendor are required to build a market record")
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return failf(stderr, "%v", err)
	}
	data = append(data, '\n')
	fmt.Fprintf(stderr, "prepared market record for %s@%s (market %s, artifact sha256 %s)\n", record.ID, version, *marketName, sha)
	if *out == "" || *out == "-" {
		stdout.Write(data)
		return 0
	}
	if err := writeFileAtomic(*out, data, 0o644); err != nil {
		return failf(stderr, "write %s: %v", *out, err)
	}
	fmt.Fprintf(stdout, "wrote %s\n", *out)
	return 0
}
