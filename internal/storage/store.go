// Package storage implements the embedded WAL + snapshot key/value store.
// It is intentionally a small structured store, not a SQL engine.
//
// On-disk layout (inside the configured data directory):
//
//	state.wal     append-only write-ahead log
//	snapshot.dat  latest compacted snapshot
//	snapshot.dat.bak  previous known-good snapshot
//
// WAL records are encoded as
//
//	u32 length | u64 seq | u8 type | payload | u32 crc32
//
// where length is the payload length and the CRC covers seq, type and payload.
// Type 1 is a put batch, type 2 is a delete batch. The JSON payload is
// {"ops":[{"type":"put","ns":"...","key":"...","value":...}]}.
package storage

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

const (
	walFileName      = "state.wal"
	walTempFileName  = "state.wal.tmp"
	snapshotFileName = "snapshot.dat"
	snapshotTempName = "snapshot.dat.tmp"
	snapshotBackup   = "snapshot.dat.bak"

	walHeaderSize   = 4 + 8 + 1
	walChecksumSize = 4
	recordPut       = byte(1)
	recordDelete    = byte(2)

	// maxRecordPayload bounds a single WAL record and therefore protects
	// recovery from allocating unbounded memory on corrupt length fields.
	maxRecordPayload = 64 << 20
	// maxSnapshotPayload bounds the snapshot payload read during recovery.
	maxSnapshotPayload = 256 << 20
)

var snapshotMagic = [8]byte{'N', 'P', 'S', 'N', 'A', 'P', '0', '1'}

// Op is one atomic key mutation.
type Op struct {
	Type  OpType          `json:"type"`
	NS    string          `json:"ns"`
	Key   string          `json:"key"`
	Value json.RawMessage `json:"value,omitempty"`
}

// OpType identifies a mutation kind.
type OpType string

const (
	// OpPut writes a JSON value.
	OpPut OpType = "put"
	// OpDelete removes a key.
	OpDelete OpType = "delete"
)

// Item is a returned namespace key/value pair.
type Item struct {
	NS    string          `json:"ns"`
	Key   string          `json:"key"`
	Value json.RawMessage `json:"value"`
}

// Options controls storage behavior.
type Options struct {
	// SnapshotEvery triggers a snapshot + WAL compaction after this many
	// committed WAL records. Zero uses 1000.
	SnapshotEvery int
	// SnapshotInterval, when positive, also compacts the WAL periodically.
	SnapshotInterval time.Duration
	// ReadOnly opens the store without allowing writes or recovery changes.
	ReadOnly bool
}

// ErrReadOnly is returned when a write is attempted on a recovery store.
var ErrReadOnly = &errs.Error{Code: errs.StorageCorrupted, Message: "存储处于只读恢复模式"}

// ErrNotFound is a sentinel for missing keys.
var ErrNotFound = errors.New("not found")

// ErrClosed is returned once the store has been closed.
var ErrClosed = errors.New("storage closed")

type walRecordPayload struct {
	Ops []Op `json:"ops"`
}

type snapshotPayload struct {
	Seq  uint64                                `json:"seq"`
	Data map[string]map[string]json.RawMessage `json:"data"`
}

// Store is a durable namespace -> key -> JSON value map protected by a
// write-ahead log and periodic snapshots. It is safe for concurrent use.
type Store struct {
	dir string

	mu       sync.RWMutex
	data     map[string]map[string]json.RawMessage
	seq      uint64
	wal      *os.File
	walSize  int64
	records  int
	readOnly bool
	closed   bool

	snapshotEvery    int
	snapshotInterval time.Duration

	stopCh chan struct{}
	bgWG   sync.WaitGroup
}

// Open opens (or creates) the store in dir. When a WAL record in the middle of
// the log fails validation the returned store is placed in read-only recovery
// mode and a non-nil *errs.Error with code STORAGE_CORRUPTED is returned
// together with the partially loaded store. An incomplete final WAL record is
// truncated when the store is opened for writing.
func Open(dir string, opts Options) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errs.Invalid("存储目录不能为空")
	}
	dir = filepath.Clean(dir)
	if opts.SnapshotEvery <= 0 {
		opts.SnapshotEvery = 1000
	}

	s := &Store{
		dir:              dir,
		data:             make(map[string]map[string]json.RawMessage),
		readOnly:         opts.ReadOnly,
		snapshotEvery:    opts.SnapshotEvery,
		snapshotInterval: opts.SnapshotInterval,
		stopCh:           make(chan struct{}),
	}

	if opts.ReadOnly {
		info, err := os.Stat(dir)
		if err != nil {
			return nil, fmt.Errorf("storage: open read-only dir: %w", err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("storage: %s is not a directory", dir)
		}
	} else {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("storage: create dir: %w", err)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return nil, fmt.Errorf("storage: chmod dir: %w", err)
		}
	}

	var snapSeq uint64
	if err := s.loadSnapshot(&snapSeq); err != nil {
		s.readOnly = true
		return s, err
	}
	s.seq = snapSeq

	// Replay the WAL. WAL reads use a separate read-only descriptor so the
	// write descriptor is only opened after successful validation.
	if err := s.replayWAL(snapSeq); err != nil {
		s.readOnly = true
		return s, err
	}

	if !s.readOnly {
		f, err := os.OpenFile(filepath.Join(dir, walFileName), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, fmt.Errorf("storage: open wal: %w", err)
		}
		if err := f.Chmod(0o600); err != nil {
			f.Close()
			return nil, fmt.Errorf("storage: chmod wal: %w", err)
		}
		if info, err := f.Stat(); err == nil {
			s.walSize = info.Size()
		}
		s.wal = f

		if s.snapshotInterval > 0 {
			s.bgWG.Add(1)
			go s.periodicSnapshot()
		}
	}
	return s, nil
}

// ReadOnly reports whether the store is in read-only recovery mode.
func (s *Store) ReadOnly() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.readOnly
}

// Get returns a copy of the raw JSON value stored under ns/key.
func (s *Store) Get(ns, key string) (json.RawMessage, bool, error) {
	if err := validateKey(ns, key); err != nil {
		return nil, false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return nil, false, ErrClosed
	}
	values, ok := s.data[ns]
	if !ok {
		return nil, false, nil
	}
	value, ok := values[key]
	if !ok {
		return nil, false, nil
	}
	return append(json.RawMessage(nil), value...), true, nil
}

// GetJSON decodes the value under ns/key into dst. It reports false when the
// key does not exist.
func (s *Store) GetJSON(ns, key string, dst any) (bool, error) {
	raw, ok, err := s.Get(ns, key)
	if err != nil || !ok {
		return ok, err
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return true, fmt.Errorf("storage: decode %s/%s: %w", ns, key, err)
	}
	return true, nil
}

// Put stores value under ns/key as a single atomic WAL record.
func (s *Store) Put(ns, key string, value any) error {
	if err := validateKey(ns, key); err != nil {
		return err
	}
	raw, err := marshalValue(value)
	if err != nil {
		return err
	}
	return s.commit([]Op{{Type: OpPut, NS: ns, Key: key, Value: raw}})
}

// Delete removes ns/key. Deleting a missing key is a no-op that still records
// the mutation in the WAL.
func (s *Store) Delete(ns, key string) error {
	if err := validateKey(ns, key); err != nil {
		return err
	}
	return s.commit([]Op{{Type: OpDelete, NS: ns, Key: key}})
}

// Batch applies ops as one atomic WAL record. Ops may omit NS, in which case
// the ns argument is used. Each explicit op namespace must be non-empty.
func (s *Store) Batch(ns string, ops []Op) error {
	if strings.TrimSpace(ns) == "" {
		return errs.Invalid("namespace 不能为空")
	}
	if len(ops) == 0 {
		return nil
	}
	resolved := make([]Op, len(ops))
	for i, op := range ops {
		if op.NS == "" {
			op.NS = ns
		}
		if err := validateKey(op.NS, op.Key); err != nil {
			return err
		}
		switch op.Type {
		case OpPut:
			raw, err := marshalRaw(op.Value)
			if err != nil {
				return err
			}
			op.Value = raw
		case OpDelete:
			op.Value = nil
		default:
			return errs.Invalid("未知操作类型 %q", op.Type)
		}
		resolved[i] = op
	}
	return s.commit(resolved)
}

// List returns all items in ns whose key starts with prefix, ordered by key.
func (s *Store) List(ns, prefix string) ([]Item, error) {
	if strings.TrimSpace(ns) == "" {
		return nil, errs.Invalid("namespace 不能为空")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return nil, ErrClosed
	}
	values, ok := s.data[ns]
	if !ok {
		return []Item{}, nil
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	items := make([]Item, 0, len(keys))
	for _, k := range keys {
		items = append(items, Item{
			NS:    ns,
			Key:   k,
			Value: append(json.RawMessage(nil), values[k]...),
		})
	}
	return items, nil
}

// Snapshot writes a compacted snapshot atomically and truncates the WAL. It is
// automatically invoked every Options.SnapshotEvery committed records.
func (s *Store) Snapshot() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	if s.readOnly {
		return ErrReadOnly
	}
	return s.snapshotLocked()
}

// Close flushes and closes the WAL. It is safe to call multiple times.
func (s *Store) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	close(s.stopCh)
	wal := s.wal
	s.wal = nil
	s.mu.Unlock()

	s.bgWG.Wait()
	if wal != nil {
		if err := wal.Sync(); err != nil {
			wal.Close()
			return err
		}
		return wal.Close()
	}
	return nil
}

func (s *Store) periodicSnapshot() {
	defer s.bgWG.Done()
	ticker := time.NewTicker(s.snapshotInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.mu.Lock()
			if !s.closed && !s.readOnly {
				_ = s.snapshotLocked()
			}
			s.mu.Unlock()
		}
	}
}

// commit writes one WAL record and applies it to the in-memory state.
func (s *Store) commit(ops []Op) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	if s.readOnly {
		return ErrReadOnly
	}
	if err := s.appendRecordLocked(ops); err != nil {
		return err
	}
	applyOps(s.data, ops)
	s.records++
	if s.records >= s.snapshotEvery {
		// A snapshot failure must not fail an already committed WAL record;
		// the WAL remains authoritative and compaction is retried later.
		_ = s.snapshotLocked()
	}
	return nil
}

func (s *Store) appendRecordLocked(ops []Op) error {
	if s.wal == nil {
		return fmt.Errorf("storage: wal is not open")
	}
	typ := recordPut
	hasPut := false
	for _, op := range ops {
		if op.Type == OpPut {
			hasPut = true
			break
		}
	}
	if !hasPut {
		typ = recordDelete
	}
	payload, err := json.Marshal(walRecordPayload{Ops: ops})
	if err != nil {
		return fmt.Errorf("storage: encode record: %w", err)
	}
	if len(payload) > maxRecordPayload {
		return errs.New(errs.RequestTooLarge, "存储记录过大")
	}
	seq := s.seq + 1
	buf := make([]byte, walHeaderSize+len(payload)+walChecksumSize)
	binary.BigEndian.PutUint32(buf[0:4], uint32(len(payload)))
	binary.BigEndian.PutUint64(buf[4:12], seq)
	buf[12] = typ
	copy(buf[13:], payload)
	crc := crc32.NewIEEE()
	crc.Write(buf[4 : 13+len(payload)])
	binary.BigEndian.PutUint32(buf[13+len(payload):], crc.Sum32())

	start := s.walSize
	n, err := s.wal.WriteAt(buf, start)
	if err != nil || n != len(buf) {
		// Roll back any partially written bytes so later records are not
		// separated by a torn record.
		_ = s.wal.Truncate(start)
		if err == nil {
			err = io.ErrShortWrite
		}
		return fmt.Errorf("storage: append wal: %w", err)
	}
	if err := s.wal.Sync(); err != nil {
		_ = s.wal.Truncate(start)
		return fmt.Errorf("storage: sync wal: %w", err)
	}
	s.walSize = start + int64(len(buf))
	s.seq = seq
	return nil
}

// replayWAL reads state.wal, applying records with sequence numbers newer than
// snapSeq. It returns a *errs.Error STORAGE_CORRUPTED for checksum or payload
// corruption and truncates only an incomplete final record.
func (s *Store) replayWAL(snapSeq uint64) error {
	path := filepath.Join(s.dir, walFileName)
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("storage: open wal: %w", err)
	}
	defer f.Close()
	if !s.readOnly {
		if err := f.Chmod(0o600); err != nil {
			return fmt.Errorf("storage: chmod wal: %w", err)
		}
	}

	var offset int64
	lastSeq := snapSeq
	applied := 0
	header := make([]byte, walHeaderSize)
	for {
		if _, err := io.ReadFull(f, header); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			if errors.Is(err, io.ErrUnexpectedEOF) {
				// Incomplete final record header: truncate it.
				if err := s.truncateWAL(offset); err != nil {
					return err
				}
				break
			}
			return fmt.Errorf("storage: read wal: %w", err)
		}
		length := binary.BigEndian.Uint32(header[0:4])
		seq := binary.BigEndian.Uint64(header[4:12])
		typ := header[12]
		if length > maxRecordPayload {
			return corruptedError("WAL 记录长度非法")
		}
		total := int64(walHeaderSize) + int64(length) + int64(walChecksumSize)
		body := make([]byte, int(length)+walChecksumSize)
		if _, err := io.ReadFull(f, body); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				// Incomplete final record payload/checksum: truncate it.
				if err := s.truncateWAL(offset); err != nil {
					return err
				}
				break
			}
			return fmt.Errorf("storage: read wal: %w", err)
		}
		payload := body[:length]
		wantCRC := binary.BigEndian.Uint32(body[length:])
		crc := crc32.NewIEEE()
		crc.Write(header[4:13])
		crc.Write(payload)
		if crc.Sum32() != wantCRC {
			return corruptedError("WAL 记录校验失败")
		}
		if typ != recordPut && typ != recordDelete {
			return corruptedError("WAL 记录类型非法")
		}
		if seq <= snapSeq {
			// Stale record already covered by the snapshot.
			offset += total
			continue
		}
		if seq <= lastSeq {
			return corruptedError("WAL 记录序号乱序")
		}
		var rp walRecordPayload
		if err := json.Unmarshal(payload, &rp); err != nil {
			return corruptedError("WAL 记录内容非法")
		}
		for i := range rp.Ops {
			if rp.Ops[i].Type == "" {
				if typ == recordDelete {
					rp.Ops[i].Type = OpDelete
				} else {
					rp.Ops[i].Type = OpPut
				}
			}
		}
		if err := validateRecordOps(rp.Ops); err != nil {
			return corruptedError("WAL 记录内容非法")
		}
		applyOps(s.data, rp.Ops)
		lastSeq = seq
		applied++
		offset += total
	}
	s.seq = lastSeq
	s.records = applied
	return nil
}

func (s *Store) truncateWAL(offset int64) error {
	if s.readOnly {
		// Never modify files in read-only mode.
		return nil
	}
	path := filepath.Join(s.dir, walFileName)
	if err := os.Truncate(path, offset); err != nil {
		return fmt.Errorf("storage: truncate wal: %w", err)
	}
	return nil
}

func validateRecordOps(ops []Op) error {
	for _, op := range ops {
		if strings.TrimSpace(op.NS) == "" || strings.TrimSpace(op.Key) == "" {
			return errs.Invalid("namespace/key 不能为空")
		}
		switch op.Type {
		case OpPut:
			if len(op.Value) == 0 || !json.Valid(op.Value) {
				return errs.Invalid("put 操作 value 非法")
			}
		case OpDelete:
		default:
			return errs.Invalid("未知操作类型")
		}
	}
	return nil
}

func applyOps(data map[string]map[string]json.RawMessage, ops []Op) {
	for _, op := range ops {
		if op.Type == OpDelete {
			if values, ok := data[op.NS]; ok {
				delete(values, op.Key)
				if len(values) == 0 {
					delete(data, op.NS)
				}
			}
			continue
		}
		values, ok := data[op.NS]
		if !ok {
			values = make(map[string]json.RawMessage)
			data[op.NS] = values
		}
		values[op.Key] = append(json.RawMessage(nil), op.Value...)
	}
}

func (s *Store) loadSnapshot(seq *uint64) error {
	path := filepath.Join(s.dir, snapshotFileName)
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("storage: open snapshot: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("storage: stat snapshot: %w", err)
	}
	size := info.Size()
	if size < int64(len(snapshotMagic)+4+4) {
		return corruptedError("快照文件过短")
	}
	header := make([]byte, len(snapshotMagic)+4)
	if _, err := io.ReadFull(f, header); err != nil {
		return corruptedError("快照文件损坏")
	}
	if !bytesEqual(header[:len(snapshotMagic)], snapshotMagic[:]) {
		return corruptedError("快照魔数非法")
	}
	length := binary.BigEndian.Uint32(header[len(snapshotMagic):])
	if int64(length) > maxSnapshotPayload ||
		int64(len(snapshotMagic)+4)+int64(length)+4 != size {
		return corruptedError("快照长度非法")
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(f, payload); err != nil {
		return corruptedError("快照文件损坏")
	}
	crcBuf := make([]byte, 4)
	if _, err := io.ReadFull(f, crcBuf); err != nil {
		return corruptedError("快照文件损坏")
	}
	if crc32.ChecksumIEEE(payload) != binary.BigEndian.Uint32(crcBuf) {
		return corruptedError("快照校验失败")
	}
	var snap snapshotPayload
	if err := json.Unmarshal(payload, &snap); err != nil {
		return corruptedError("快照内容非法")
	}
	for ns, values := range snap.Data {
		if strings.TrimSpace(ns) == "" {
			return corruptedError("快照命名空间非法")
		}
		for key, value := range values {
			if strings.TrimSpace(key) == "" || !json.Valid(value) {
				return corruptedError("快照条目非法")
			}
		}
	}
	if snap.Data != nil {
		s.data = snap.Data
	}
	*seq = snap.Seq
	return nil
}

func (s *Store) snapshotLocked() error {
	// Serialize without holding references to internal slices: the copy below
	// happens under the lock, and encoding can happen while still locked.
	payload, err := json.Marshal(snapshotPayload{Seq: s.seq, Data: s.data})
	if err != nil {
		return fmt.Errorf("storage: encode snapshot: %w", err)
	}
	if len(payload) > maxSnapshotPayload {
		return errs.New(errs.RequestTooLarge, "快照过大")
	}
	buf := make([]byte, 0, len(snapshotMagic)+4+len(payload)+4)
	buf = append(buf, snapshotMagic[:]...)
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(payload)))
	buf = append(buf, lenBuf[:]...)
	buf = append(buf, payload...)
	binary.BigEndian.PutUint32(lenBuf[:], crc32.ChecksumIEEE(payload))
	buf = append(buf, lenBuf[:]...)

	if err := writeFileSync(filepath.Join(s.dir, snapshotTempName), buf, 0o600); err != nil {
		return fmt.Errorf("storage: write snapshot: %w", err)
	}

	// Preserve the previous snapshot as a known-good backup before replacing.
	if old, err := os.ReadFile(filepath.Join(s.dir, snapshotFileName)); err == nil {
		_ = writeFileSync(filepath.Join(s.dir, snapshotBackup), old, 0o600)
	}

	if err := os.Rename(filepath.Join(s.dir, snapshotTempName), filepath.Join(s.dir, snapshotFileName)); err != nil {
		return fmt.Errorf("storage: rename snapshot: %w", err)
	}
	if err := syncDir(s.dir); err != nil {
		return fmt.Errorf("storage: sync snapshot dir: %w", err)
	}

	// Reset the WAL via a new empty file + atomic rename so a crash between
	// snapshot and reset is safe: replay skips records covered by the snapshot.
	if err := writeFileSync(filepath.Join(s.dir, walTempFileName), nil, 0o600); err != nil {
		return fmt.Errorf("storage: write wal temp: %w", err)
	}
	if err := os.Rename(filepath.Join(s.dir, walTempFileName), filepath.Join(s.dir, walFileName)); err != nil {
		return fmt.Errorf("storage: replace wal: %w", err)
	}
	if err := syncDir(s.dir); err != nil {
		return fmt.Errorf("storage: sync wal dir: %w", err)
	}
	if s.wal != nil {
		_ = s.wal.Close()
		f, err := os.OpenFile(filepath.Join(s.dir, walFileName), os.O_RDWR, 0o600)
		if err != nil {
			s.wal = nil
			return fmt.Errorf("storage: reopen wal: %w", err)
		}
		_ = f.Chmod(0o600)
		s.wal = f
	}
	s.walSize = 0
	s.records = 0
	return nil
}

func validateKey(ns, key string) error {
	if strings.TrimSpace(ns) == "" {
		return errs.Invalid("namespace 不能为空")
	}
	if strings.TrimSpace(key) == "" {
		return errs.Invalid("key 不能为空")
	}
	return nil
}

func marshalValue(value any) (json.RawMessage, error) {
	if raw, ok := value.(json.RawMessage); ok {
		return marshalRaw(raw)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, errs.Invalid("value 无法编码为 JSON: %v", err)
	}
	if raw == nil {
		raw = json.RawMessage("null")
	}
	return raw, nil
}

func marshalRaw(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return json.RawMessage("null"), nil
	}
	if !json.Valid(raw) {
		return nil, errs.Invalid("value 不是合法 JSON")
	}
	return append(json.RawMessage(nil), raw...), nil
}

func corruptedError(reason string) error {
	return &errs.Error{
		Code:    errs.StorageCorrupted,
		Message: "存储校验失败，已进入只读恢复模式: " + reason,
	}
}

func writeFileSync(path string, data []byte, perm os.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if err := f.Chmod(perm); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
