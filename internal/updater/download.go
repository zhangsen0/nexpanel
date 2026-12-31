package updater

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

const (
	selfTestFlag      = "--self-test"
	selfTestOutputCap = 64 << 10
)

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	remaining := b.limit - b.buf.Len()
	if remaining > 0 {
		if len(p) > remaining {
			b.buf.Write(p[:remaining])
			b.truncated = true
		} else {
			b.buf.Write(p)
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	s := b.buf.String()
	if b.truncated {
		s += "\n...(output truncated)"
	}
	return s
}

// selfTest executes the staged binary with --self-test under a timeout and
// captures a bounded amount of output. The subcommand is expected to perform
// local-only checks; the updater only enforces the timeout and exit status.
func (u *Updater) selfTest(ctx context.Context, path string) error {
	tctx, cancel := context.WithTimeout(ctx, u.selfTestTimeout)
	defer cancel()
	cmd := exec.CommandContext(tctx, path, selfTestFlag)
	out := &limitedBuffer{limit: selfTestOutputCap}
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.Env = append(os.Environ(), "NEXPANEL_UPDATE_SELF_TEST=1")
	// Do not let a lingering child hold the output pipes open after the
	// context kills the self-test process.
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	if tctx.Err() == context.DeadlineExceeded {
		return errs.New(errs.UpdateFailed, fmt.Sprintf("self-test timed out after %s", u.selfTestTimeout))
	}
	if ctx.Err() != nil {
		return errs.New(errs.TaskCancelled, "update cancelled during self-test")
	}
	if err != nil {
		msg := strings.TrimSpace(out.String())
		if msg != "" {
			msg = ": " + msg
		}
		return errs.New(errs.UpdateFailed, fmt.Sprintf("self-test failed: %v%s", err, msg))
	}
	return nil
}

// Download fetches artifact for metadata meta into the staging directory
// through the proxy chain, verifies its size, SHA-256 and Ed25519 signature,
// executes it with --self-test, and returns the staged file path. Failed
// artifacts are deleted.
func (u *Updater) Download(ctx context.Context, meta *Metadata, artifact *Artifact, trustedKeys map[string]ed25519.PublicKey) (string, error) {
	action := ActionDownload
	version := ""
	if meta != nil {
		version = meta.Version
	}
	fail := func(err error) (string, error) {
		u.auditEvent(ctx, action, version, err, "")
		return "", err
	}
	if meta == nil || artifact == nil {
		return fail(errs.Invalid("metadata and artifact are required"))
	}
	if err := meta.Validate(); err != nil {
		return fail(err)
	}
	if !belongsTo(meta, artifact) {
		return fail(errs.Invalid("artifact is not part of the update metadata"))
	}
	if !sha256Re.MatchString(artifact.SHA256) || artifact.SizeBytes <= 0 {
		return fail(errs.Invalid("artifact size or checksum is invalid"))
	}
	pub, err := u.signerKey(trustedKeys, artifact.KeyID)
	if err != nil {
		return fail(err)
	}
	if err := VerifyArtifactSignature(meta, *artifact, pub); err != nil {
		return fail(err)
	}
	dl := u.downloader()
	if dl == nil {
		return fail(errs.New(errs.DownloadFailed, "update downloader is not configured"))
	}
	if err := os.MkdirAll(u.stagingDir, 0o700); err != nil {
		return fail(errs.New(errs.OSOperationFailed, "create staging directory: "+err.Error()))
	}
	pattern := ".download-*"
	if artifact.OS == "windows" {
		pattern = ".download-*.exe"
	}
	tmp, err := os.CreateTemp(u.stagingDir, pattern)
	if err != nil {
		return fail(errs.New(errs.OSOperationFailed, "create staging file: "+err.Error()))
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	res, err := dl.Download(ctx, artifact.URL, tmp, artifact.SizeBytes)
	if err != nil {
		return fail(err)
	}
	if res.Bytes != artifact.SizeBytes {
		return fail(errs.New(errs.ChecksumMismatch, fmt.Sprintf("artifact size mismatch: got %d, want %d", res.Bytes, artifact.SizeBytes)))
	}
	if res.SHA256 != artifact.SHA256 {
		return fail(errs.New(errs.ChecksumMismatch, "artifact SHA-256 mismatch"))
	}
	if err := tmp.Sync(); err != nil {
		return fail(errs.New(errs.OSOperationFailed, "sync staged artifact: "+err.Error()))
	}
	if err := tmp.Close(); err != nil {
		return fail(errs.New(errs.OSOperationFailed, "close staged artifact: "+err.Error()))
	}
	if err := os.Chmod(tmpName, 0o755); err != nil {
		return fail(errs.New(errs.OSOperationFailed, "mark staged artifact executable: "+err.Error()))
	}
	if err := u.selfTest(ctx, tmpName); err != nil {
		return fail(err)
	}
	finalName := fmt.Sprintf("nexpanel-%s-%s-%s", meta.Version, artifact.OS, artifact.Arch)
	if artifact.OS == "windows" {
		finalName += ".exe"
	}
	final := filepath.Join(u.stagingDir, finalName)
	if err := os.Remove(final); err != nil && !os.IsNotExist(err) {
		return fail(errs.New(errs.OSOperationFailed, "replace staged artifact: "+err.Error()))
	}
	if err := os.Rename(tmpName, final); err != nil {
		return fail(errs.New(errs.OSOperationFailed, "finalize staged artifact: "+err.Error()))
	}
	committed = true
	if err := syncDir(u.stagingDir); err != nil {
		return fail(errs.New(errs.OSOperationFailed, "sync staging directory: "+err.Error()))
	}
	u.auditEvent(ctx, action, version, nil, "artifact staged")
	return final, nil
}
