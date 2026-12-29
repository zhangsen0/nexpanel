package updater

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

// RollbackEntry records a saved binary for a previous version.
type RollbackEntry struct {
	Version string `json:"version"`
	Path    string `json:"path"`
	SHA256  string `json:"sha256"`
	SavedAt string `json:"saved_at"`
}

// Installation is the persisted update state.
type Installation struct {
	SchemaVersion   int             `json:"schema_version"`
	CurrentVersion  string          `json:"current_version"`
	PreviousVersion string          `json:"previous_version,omitempty"`
	ArtifactSHA256  string          `json:"artifact_sha256,omitempty"`
	UpdatedAt       string          `json:"updated_at,omitempty"`
	Rollbacks       []RollbackEntry `json:"rollbacks,omitempty"`
}

func (i *Installation) clone() *Installation {
	if i == nil {
		return nil
	}
	c := *i
	c.Rollbacks = append([]RollbackEntry(nil), i.Rollbacks...)
	return &c
}

func (i *Installation) normalize() {
	if i.SchemaVersion == 0 {
		i.SchemaVersion = 1
	}
}

// StateStore persists Installation state. The core storage package can
// implement this interface without the updater importing it.
type StateStore interface {
	// Load returns the current installation. A nil result with a nil error
	// means no state has been saved yet.
	Load() (*Installation, error)
	// Save replaces the persisted state atomically.
	Save(*Installation) error
}

// MemoryStateStore is an in-memory StateStore useful for tests and for
// callers that persist state elsewhere.
type MemoryStateStore struct {
	mu   sync.Mutex
	inst *Installation
}

// NewMemoryStateStore returns an empty in-memory state store.
func NewMemoryStateStore() *MemoryStateStore { return &MemoryStateStore{} }

func (m *MemoryStateStore) Load() (*Installation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inst.clone(), nil
}

func (m *MemoryStateStore) Save(inst *Installation) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.inst = inst.clone()
	return nil
}

// FileStateStore persists Installation as JSON using temp file + fsync +
// rename. It is independent of the KV storage package.
type FileStateStore struct {
	Path string
	mu   sync.Mutex
}

// NewFileStateStore returns a file-backed state store at path.
func NewFileStateStore(path string) *FileStateStore { return &FileStateStore{Path: path} }

func (f *FileStateStore) Load() (*Installation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, err := os.ReadFile(f.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errs.New(errs.StorageCorrupted, "read update state: "+err.Error())
	}
	var inst Installation
	if err := json.Unmarshal(raw, &inst); err != nil {
		return nil, errs.New(errs.StorageCorrupted, "update state is not valid JSON")
	}
	inst.normalize()
	return &inst, nil
}

func (f *FileStateStore) Save(inst *Installation) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if inst == nil {
		return errs.Invalid("cannot save nil installation state")
	}
	cp := inst.clone()
	cp.normalize()
	raw, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(f.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return errs.New(errs.OSOperationFailed, "create state directory: "+err.Error())
	}
	tmp, err := os.CreateTemp(dir, ".state-*.tmp")
	if err != nil {
		return errs.New(errs.OSOperationFailed, "create state temp file: "+err.Error())
	}
	name := tmp.Name()
	cleanup := func() {
		tmp.Close()
		os.Remove(name)
	}
	if _, err := tmp.Write(raw); err != nil {
		cleanup()
		return errs.New(errs.OSOperationFailed, "write state: "+err.Error())
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return errs.New(errs.OSOperationFailed, "sync state: "+err.Error())
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return errs.New(errs.OSOperationFailed, "close state: "+err.Error())
	}
	if err := os.Chmod(name, 0o600); err != nil {
		os.Remove(name)
		return errs.New(errs.OSOperationFailed, "chmod state: "+err.Error())
	}
	if err := os.Rename(name, f.Path); err != nil {
		os.Remove(name)
		return errs.New(errs.OSOperationFailed, "replace state: "+err.Error())
	}
	return nil
}

func nowUTC() string { return time.Now().UTC().Format(time.RFC3339) }
