// Package updater implements NexPanel core self-update: signed update
// metadata verification, artifact selection, staged download with checksum
// and signature verification, `--self-test`, atomic binary replacement and
// rollback. It does not depend on the storage package; installation state is
// persisted through the StateStore interface supplied by the caller.
package updater

import (
	"crypto/ed25519"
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

const (
	// SchemaVersion is the supported update metadata schema.
	SchemaVersion = 1
	// MaxMetadataBytes bounds the signed metadata document.
	MaxMetadataBytes = 1 << 20
	// MaxSignatureBytes bounds a base64 metadata signature file.
	MaxSignatureBytes = signature.MaxSignatureFileBytes

	ActionCheck    = "update.check"
	ActionDownload = "update.download"
	ActionApply    = "update.apply"
	ActionRollback = "update.rollback"
)

var (
	semverRe = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	sha256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)
	keyIDRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// Artifact is one downloadable release binary (architecture section 7.1).
type Artifact struct {
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	URL       string `json:"url"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
	// Signature is the base64 Ed25519 signature over the canonical artifact
	// descriptor (see DescriptorFor).
	Signature string `json:"signature"`
	KeyID     string `json:"key_id"`
}

// Metadata is the signed update metadata document.
type Metadata struct {
	SchemaVersion       int        `json:"schema_version"`
	Channel             string     `json:"channel"`
	Version             string     `json:"version"`
	PublishedAt         string     `json:"published_at"`
	MinSupportedVersion string     `json:"min_supported_version"`
	Artifacts           []Artifact `json:"artifacts"`
}

// Validate checks the metadata document and every artifact.
func (m *Metadata) Validate() error {
	if m == nil {
		return errs.Invalid("update metadata is nil")
	}
	if m.SchemaVersion != SchemaVersion {
		return errs.Invalid("update metadata schema_version must be %d", SchemaVersion)
	}
	if m.Channel != "stable" && m.Channel != "beta" {
		return errs.Invalid("update metadata channel must be stable or beta")
	}
	if !semverRe.MatchString(m.Version) {
		return errs.Invalid("update metadata version is not SemVer")
	}
	if _, err := time.Parse(time.RFC3339, m.PublishedAt); err != nil {
		return errs.Invalid("update metadata published_at must be RFC3339")
	}
	if !semverRe.MatchString(m.MinSupportedVersion) {
		return errs.Invalid("update metadata min_supported_version is not SemVer")
	}
	if len(m.Artifacts) == 0 {
		return errs.Invalid("update metadata must contain at least one artifact")
	}
	seen := map[string]bool{}
	for i, a := range m.Artifacts {
		if !validPlatform(a.OS, a.Arch) {
			return errs.Invalid("update metadata artifacts[%d]: unsupported platform %s/%s", i, a.OS, a.Arch)
		}
		key := a.OS + "/" + a.Arch
		if seen[key] {
			return errs.Invalid("update metadata artifacts[%d]: duplicate platform %s", i, key)
		}
		seen[key] = true
		if err := validateHTTPSURL(a.URL); err != nil {
			return errs.Invalid("update metadata artifacts[%d].url: %v", i, err)
		}
		if a.SizeBytes <= 0 {
			return errs.Invalid("update metadata artifacts[%d].size_bytes must be positive", i)
		}
		if !sha256Re.MatchString(a.SHA256) {
			return errs.Invalid("update metadata artifacts[%d].sha256 must be 64 lowercase hex characters", i)
		}
		if _, err := signature.DecodeSignature(a.Signature); err != nil {
			return errs.Invalid("update metadata artifacts[%d].signature: %v", i, err)
		}
		if !keyIDRe.MatchString(a.KeyID) {
			return errs.Invalid("update metadata artifacts[%d].key_id is invalid", i)
		}
	}
	return nil
}

func validPlatform(osName, arch string) bool {
	switch osName + "/" + arch {
	case "linux/amd64", "linux/arm64", "windows/amd64":
		return true
	}
	return false
}

func validateHTTPSURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil {
		return fmt.Errorf("must be an absolute https URL without credentials")
	}
	return nil
}

// ParseMetadata strictly decodes and validates update metadata. Unknown
// fields and trailing data are rejected.
func ParseMetadata(raw []byte) (*Metadata, error) {
	var m Metadata
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, errs.Invalid("invalid update metadata: %v", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, errs.Invalid("invalid update metadata: multiple JSON values")
		}
		return nil, errs.Invalid("invalid update metadata: trailing data: %v", err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Source identifies an update metadata source.
type Source struct {
	// URL is the HTTPS location of the metadata JSON document.
	URL string `json:"url"`
	// SignatureURL optionally overrides the default metadata URL + ".sig".
	SignatureURL string `json:"signature_url,omitempty"`
	// TrustKeyID names the metadata signing key in trustedKeys.
	TrustKeyID string `json:"trust_key_id"`
	// Channel is the accepted release channel; empty means "stable".
	Channel string `json:"channel,omitempty"`
	// Token is an optional bearer token for private repositories.
	Token string `json:"-"`
}

// Validate checks the source configuration.
func (s Source) Validate() error {
	if err := validateHTTPSURL(s.URL); err != nil {
		return errs.Invalid("source url: %v", err)
	}
	if s.SignatureURL != "" {
		if err := validateHTTPSURL(s.SignatureURL); err != nil {
			return errs.Invalid("source signature_url: %v", err)
		}
	}
	if !keyIDRe.MatchString(s.TrustKeyID) {
		return errs.Invalid("source trust_key_id is required")
	}
	if s.Channel != "" && s.Channel != "stable" && s.Channel != "beta" {
		return errs.Invalid("source channel must be stable or beta")
	}
	return nil
}

// EffectiveChannel returns the source channel, defaulting to stable.
func (s Source) EffectiveChannel() string {
	if s.Channel == "" {
		return "stable"
	}
	return s.Channel
}

// ArtifactDescriptor is the canonical signed payload for an artifact
// signature. It binds the version and channel to the platform, size and hash
// of the binary so an artifact signature cannot be replayed for another
// release.
type ArtifactDescriptor struct {
	Version   string `json:"version"`
	Channel   string `json:"channel"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
}

// DescriptorFor returns the descriptor for artifact a of metadata m.
func DescriptorFor(m *Metadata, a Artifact) ArtifactDescriptor {
	return ArtifactDescriptor{
		Version:   m.Version,
		Channel:   m.Channel,
		OS:        a.OS,
		Arch:      a.Arch,
		SizeBytes: a.SizeBytes,
		SHA256:    a.SHA256,
	}
}

// CanonicalDescriptor returns the canonical JSON bytes signed by the
// artifact signature.
func CanonicalDescriptor(m *Metadata, a Artifact) ([]byte, error) {
	return signature.CanonicalJSON(DescriptorFor(m, a))
}

// VerifyArtifactSignature verifies artifact.Signature over the canonical
// descriptor with pub.
func VerifyArtifactSignature(m *Metadata, a Artifact, pub ed25519.PublicKey) error {
	if len(pub) != ed25519.PublicKeySize {
		return errs.New(errs.PluginSignatureInvalid, "invalid update signing key")
	}
	sig, err := signature.DecodeSignature(a.Signature)
	if err != nil {
		return errs.New(errs.PluginSignatureInvalid, "invalid update artifact signature encoding")
	}
	canonical, err := CanonicalDescriptor(m, a)
	if err != nil {
		return errs.New(errs.InvalidArgument, "cannot canonicalize artifact descriptor")
	}
	if !signature.Verify(canonical, sig, pub) {
		return errs.New(errs.PluginSignatureInvalid, "update artifact signature verification failed")
	}
	return nil
}

// VerifyMetadataSignature verifies raw metadata bytes against sig (decoded)
// and pub.
func VerifyMetadataSignature(raw, sig []byte, pub ed25519.PublicKey) error {
	if len(pub) != ed25519.PublicKeySize {
		return errs.New(errs.PluginSignatureInvalid, "invalid update metadata signing key")
	}
	canonical, err := signature.CanonicalJSON(raw)
	if err != nil {
		return errs.New(errs.InvalidArgument, "update metadata is not valid JSON")
	}
	if !signature.Verify(canonical, sig, pub) {
		return errs.New(errs.PluginSignatureInvalid, "update metadata signature verification failed")
	}
	return nil
}

// CompareVersions compares two SemVer strings, returning -1, 0 or 1.
func CompareVersions(a, b string) int { return manifest.CompareSemver(a, b) }

// CheckResult is the outcome of Check.
type CheckResult struct {
	Metadata        *Metadata `json:"metadata"`
	Artifact        *Artifact `json:"artifact,omitempty"`
	UpdateAvailable bool      `json:"update_available"`
	CurrentVersion  string    `json:"current_version"`
	// ReleaseNotes is optional, unsigned display text fetched alongside the
	// signed metadata (from <metadata-url>.notes) so changelogs never alter
	// the strict signed metadata schema.
	ReleaseNotes string `json:"release_notes,omitempty"`
}

func sameArtifact(a, b Artifact) bool {
	return a.OS == b.OS && a.Arch == b.Arch && a.URL == b.URL && a.SizeBytes == b.SizeBytes &&
		a.SHA256 == b.SHA256 && a.Signature == b.Signature && a.KeyID == b.KeyID
}

// belongsTo reports whether artifact a is one of the artifacts listed in m.
func belongsTo(m *Metadata, a *Artifact) bool {
	if m == nil || a == nil {
		return false
	}
	for _, cand := range m.Artifacts {
		if sameArtifact(cand, *a) {
			return true
		}
	}
	return false
}
