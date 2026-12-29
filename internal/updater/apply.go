package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

// Apply installs stagedPath as the new binary. It verifies the staged file
// against the artifact size/hash/signature, backs up the current binary under
// the rollback directory, atomically replaces the binary, and persists the
// new Installation state. On state-save failure the previous binary is
// restored. Concurrent apply/rollback operations return CONFLICT.
func (u *Updater) Apply(ctx context.Context, stagedPath string, meta *Metadata, artifact *Artifact) (*Installation, error) {
	if err := u.lockMutations(); err != nil {
		return nil, err
	}
	defer u.mu.Unlock()

	version := ""
	if meta != nil {
		version = meta.Version
	}
	fail := func(err error) (*Installation, error) {
		u.auditEvent(ctx, ActionApply, version, err, "")
		return nil, err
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
	pub, err := u.signerKey(u.trustedKeys, artifact.KeyID)
	if err != nil {
		return fail(err)
	}
	if err := VerifyArtifactSignature(meta, *artifact, pub); err != nil {
		return fail(err)
	}
	// Re-verify the staged bytes so a staging file swapped after Download
	// cannot be installed.
	sz, sum, err := hashFile(stagedPath)
	if err != nil {
		return fail(errs.New(errs.UpdateFailed, "read staged artifact: "+err.Error()))
	}
	if sz != artifact.SizeBytes || sum != artifact.SHA256 {
		return fail(errs.New(errs.ChecksumMismatch, "staged artifact does not match the signed size/SHA-256"))
	}
	if fi, err := os.Stat(u.binaryPath); err != nil || !fi.Mode().IsRegular() {
		return fail(errs.New(errs.UpdateFailed, "current binary is missing or not a regular file"))
	}
	state, err := u.loadState()
	if err != nil {
		return fail(err)
	}
	if state.CurrentVersion == "" {
		return fail(errs.New(errs.UpdateFailed, "current installation version is unknown"))
	}
	if CompareVersions(meta.Version, state.CurrentVersion) <= 0 {
		return fail(errs.New(errs.UpdateFailed, fmt.Sprintf("refusing to apply version %s over %s", meta.Version, state.CurrentVersion)))
	}

	backup, err := u.backupCurrent(u.binaryPath, state.CurrentVersion)
	if err != nil {
		return fail(err)
	}
	if err := replaceBinary(u.binaryPath, stagedPath); err != nil {
		return fail(err)
	}

	next := state.clone()
	next.CurrentVersion = meta.Version
	next.PreviousVersion = state.CurrentVersion
	next.ArtifactSHA256 = artifact.SHA256
	next.UpdatedAt = nowUTC()
	next.Rollbacks = upsertRollback(next.Rollbacks, backup)
	if err := u.store.Save(next); err != nil {
		// Try to put the old binary back so the on-disk state matches the
		// persisted state.
		if rerr := replaceBinary(u.binaryPath, backup.Path); rerr != nil {
			e := errs.New(errs.RollbackFailed, "update state could not be saved and the previous binary could not be restored: "+rerr.Error())
			u.auditEvent(ctx, ActionApply, version, e, "")
			return nil, e
		}
		return fail(errs.New(errs.UpdateFailed, "save installation state: "+err.Error()))
	}
	u.auditEvent(ctx, ActionApply, version, nil, "binary replaced")
	return next.clone(), nil
}

// Rollback restores the saved binary for version. The currently running
// version is backed up first so the rollback can itself be rolled back.
func (u *Updater) Rollback(ctx context.Context, version string) error {
	if err := u.lockMutations(); err != nil {
		return err
	}
	defer u.mu.Unlock()
	fail := func(err error) error {
		u.auditEvent(ctx, ActionRollback, version, err, "")
		return err
	}
	if !semverRe.MatchString(version) {
		return fail(errs.Invalid("rollback version %q is not SemVer", version))
	}
	state, err := u.loadState()
	if err != nil {
		return fail(err)
	}
	if state.CurrentVersion == "" {
		return fail(errs.New(errs.RollbackFailed, "current installation version is unknown"))
	}
	if state.CurrentVersion == version {
		return fail(errs.Invalid("installation is already at version %s", version))
	}
	entry, ok := findRollback(state.Rollbacks, version)
	if !ok {
		return fail(errs.New(errs.RollbackFailed, "no saved binary for version "+version))
	}
	if !sha256Re.MatchString(entry.SHA256) {
		return fail(errs.New(errs.RollbackFailed, "saved binary has no valid checksum"))
	}
	// Always derive the path from our rollback directory; never trust a path
	// that may have been injected into persisted state.
	target := filepath.Join(u.rollbackDir, version, filepath.Base(u.binaryPath))
	if fi, err := os.Stat(target); err != nil || !fi.Mode().IsRegular() {
		return fail(errs.New(errs.RollbackFailed, "saved binary for version "+version+" is missing"))
	}
	if _, sum, err := hashFile(target); err != nil {
		return fail(errs.New(errs.RollbackFailed, "read saved binary: "+err.Error()))
	} else if sum != entry.SHA256 {
		return fail(errs.New(errs.RollbackFailed, "saved binary checksum does not match state"))
	}
	if fi, err := os.Stat(u.binaryPath); err != nil || !fi.Mode().IsRegular() {
		return fail(errs.New(errs.RollbackFailed, "current binary is missing"))
	}
	// Save the current version so the rollback can be undone.
	currentBackup, err := u.backupCurrent(u.binaryPath, state.CurrentVersion)
	if err != nil {
		return fail(err)
	}
	if err := replaceBinary(u.binaryPath, target); err != nil {
		return fail(errs.New(errs.RollbackFailed, "restore saved binary: "+err.Error()))
	}
	next := state.clone()
	next.CurrentVersion = version
	next.PreviousVersion = state.CurrentVersion
	next.ArtifactSHA256 = entry.SHA256
	next.UpdatedAt = nowUTC()
	next.Rollbacks = removeRollback(next.Rollbacks, version)
	next.Rollbacks = upsertRollback(next.Rollbacks, currentBackup)
	if err := u.store.Save(next); err != nil {
		if rerr := replaceBinary(u.binaryPath, currentBackup.Path); rerr != nil {
			e := errs.New(errs.RollbackFailed, "state could not be saved and the previous binary could not be restored: "+rerr.Error())
			u.auditEvent(ctx, ActionRollback, version, e, "")
			return e
		}
		return fail(errs.New(errs.RollbackFailed, "save installation state: "+err.Error()))
	}
	u.auditEvent(ctx, ActionRollback, version, nil, "restored version")
	return nil
}

// backupCurrent copies the current binary into rollbackDir/<version>/ and
// returns its rollback entry.
func (u *Updater) backupCurrent(binaryPath, version string) (RollbackEntry, error) {
	if !semverRe.MatchString(version) {
		return RollbackEntry{}, errs.New(errs.UpdateFailed, "invalid version for rollback backup")
	}
	dir := filepath.Join(u.rollbackDir, version)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return RollbackEntry{}, errs.New(errs.OSOperationFailed, "create rollback directory: "+err.Error())
	}
	dest := filepath.Join(dir, filepath.Base(binaryPath))
	tmp, err := os.CreateTemp(dir, ".backup-*")
	if err != nil {
		return RollbackEntry{}, errs.New(errs.OSOperationFailed, "create rollback file: "+err.Error())
	}
	tmpName := tmp.Name()
	cleanup := func() {
		tmp.Close()
		os.Remove(tmpName)
	}
	src, err := os.Open(binaryPath)
	if err != nil {
		cleanup()
		return RollbackEntry{}, errs.New(errs.OSOperationFailed, "open current binary: "+err.Error())
	}
	h := sha256.New()
	buf := make([]byte, 64*1024)
	n, copyErr := io.CopyBuffer(io.MultiWriter(tmp, h), src, buf)
	src.Close()
	if copyErr != nil {
		cleanup()
		return RollbackEntry{}, errs.New(errs.OSOperationFailed, "backup current binary: "+copyErr.Error())
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return RollbackEntry{}, errs.New(errs.OSOperationFailed, "sync rollback file: "+err.Error())
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return RollbackEntry{}, errs.New(errs.OSOperationFailed, "close rollback file: "+err.Error())
	}
	if err := os.Chmod(tmpName, 0o755); err != nil {
		os.Remove(tmpName)
		return RollbackEntry{}, errs.New(errs.OSOperationFailed, "chmod rollback file: "+err.Error())
	}
	if err := os.Rename(tmpName, dest); err != nil {
		os.Remove(tmpName)
		return RollbackEntry{}, errs.New(errs.OSOperationFailed, "finalize rollback file: "+err.Error())
	}
	if err := syncDir(dir); err != nil {
		return RollbackEntry{}, errs.New(errs.OSOperationFailed, "sync rollback directory: "+err.Error())
	}
	if n < 0 {
		n = 0
	}
	return RollbackEntry{
		Version: version,
		Path:    dest,
		SHA256:  hex.EncodeToString(h.Sum(nil)),
		SavedAt: nowUTC(),
	}, nil
}

func findRollback(entries []RollbackEntry, version string) (RollbackEntry, bool) {
	for _, e := range entries {
		if e.Version == version {
			return e, true
		}
	}
	return RollbackEntry{}, false
}

func removeRollback(entries []RollbackEntry, version string) []RollbackEntry {
	out := entries[:0]
	for _, e := range entries {
		if e.Version != version {
			out = append(out, e)
		}
	}
	return out
}

func upsertRollback(entries []RollbackEntry, entry RollbackEntry) []RollbackEntry {
	for i := range entries {
		if entries[i].Version == entry.Version {
			entries[i] = entry
			return entries
		}
	}
	return append(entries, entry)
}

// hashFile returns the size and lowercase hex SHA-256 of path.
func hashFile(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return 0, "", err
	}
	if !fi.Mode().IsRegular() {
		return 0, "", errors.New("not a regular file")
	}
	h := sha256.New()
	buf := make([]byte, 64*1024)
	n, err := io.CopyBuffer(h, f, buf)
	if err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		// Directory fsync is not supported on Windows.
		if runtime.GOOS == "windows" {
			return nil
		}
		return err
	}
	return nil
}
