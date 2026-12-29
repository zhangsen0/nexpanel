package storage

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"sync"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

func newTestStore(t *testing.T, opts Options) *Store {
	t.Helper()
	dir := t.TempDir()
	st, err := Open(dir, opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestRoundTripAndDelete(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir, Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if st.ReadOnly() {
		t.Fatal("fresh store must be writable")
	}
	if err := st.Put("ns1", "user", map[string]any{"name": "alice", "age": 30}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	raw, ok, err := st.Get("ns1", "user")
	if err != nil || !ok {
		t.Fatalf("Get = %v, %v", ok, err)
	}
	var got map[string]any
	if _, err := st.GetJSON("ns1", "user", &got); err != nil {
		t.Fatalf("GetJSON: %v", err)
	}
	if got["name"] != "alice" {
		t.Fatalf("unexpected value %v", got)
	}
	// Raw value is a copy: mutating it must not corrupt the store.
	raw[0] = 'X'
	raw2, _, _ := st.Get("ns1", "user")
	if !json.Valid(raw2) {
		t.Fatal("Get returned internal buffer")
	}
	if ok, err := st.GetJSON("ns1", "missing", &got); err != nil || ok {
		t.Fatalf("missing key: ok=%v err=%v", ok, err)
	}
	if _, ok, err := st.Get("missing-ns", "k"); err != nil || ok {
		t.Fatalf("missing ns: ok=%v err=%v", ok, err)
	}
	if err := st.Delete("ns1", "user"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok, _ := st.Get("ns1", "user"); ok {
		t.Fatal("key still present after Delete")
	}
	// Delete is idempotent.
	if err := st.Delete("ns1", "user"); err != nil {
		t.Fatalf("second Delete: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if err := st.Put("ns1", "x", 1); !errors.Is(err, ErrClosed) {
		t.Fatalf("Put after close = %v, want ErrClosed", err)
	}
}

func TestRejectEmptyNamespaceOrKey(t *testing.T) {
	st := newTestStore(t, Options{})
	for _, tc := range []struct{ ns, key string }{
		{"", "k"}, {"ns", ""}, {" ", "k"}, {"ns", " "},
	} {
		if err := st.Put(tc.ns, tc.key, 1); err == nil {
			t.Fatalf("Put(%q,%q) succeeded", tc.ns, tc.key)
		}
		if err := st.Delete(tc.ns, tc.key); err == nil {
			t.Fatalf("Delete(%q,%q) succeeded", tc.ns, tc.key)
		}
	}
	if err := st.Batch("", []Op{{Type: OpPut, NS: "ns", Key: "k", Value: json.RawMessage(`1`)}}); err == nil {
		t.Fatal("Batch with empty namespace succeeded")
	}
	if _, err := st.List("", ""); err == nil {
		t.Fatal("List with empty namespace succeeded")
	}
	if _, _, err := st.Get("", "k"); err == nil {
		t.Fatal("Get with empty namespace succeeded")
	}
}

func TestBatchAtomicAndPersistent(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	err = st.Batch("ns", []Op{
		{Type: OpPut, Key: "a", Value: json.RawMessage(`1`)},
		{Type: OpPut, Key: "b", Value: json.RawMessage(`{"x":2}`)},
		{Type: OpDelete, Key: "missing"},
	})
	if err != nil {
		t.Fatalf("Batch: %v", err)
	}
	// Invalid op must not partially apply.
	err = st.Batch("ns", []Op{
		{Type: OpPut, Key: "c", Value: json.RawMessage(`3`)},
		{Type: OpPut, Key: "", Value: json.RawMessage(`4`)},
	})
	if err == nil {
		t.Fatal("invalid Batch succeeded")
	}
	if _, ok, _ := st.Get("ns", "c"); ok {
		t.Fatal("invalid Batch partially applied")
	}
	// Mixed put/delete batch with an explicit other namespace.
	if err := st.Batch("ns", []Op{
		{Type: OpPut, NS: "other", Key: "o", Value: json.RawMessage(`"v"`)},
		{Type: OpDelete, Key: "a"},
	}); err != nil {
		t.Fatalf("mixed Batch: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2, err := Open(dir, Options{})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer st2.Close()
	if _, ok, _ := st2.Get("ns", "a"); ok {
		t.Fatal("a should have been deleted")
	}
	if v, ok, _ := st2.Get("ns", "b"); !ok || string(v) != `{"x":2}` {
		t.Fatalf("b = %q, %v", v, ok)
	}
	if v, ok, _ := st2.Get("other", "o"); !ok || string(v) != `"v"` {
		t.Fatalf("other/o = %q, %v", v, ok)
	}
}

func TestListSortedAndPrefix(t *testing.T) {
	st := newTestStore(t, Options{})
	for _, k := range []string{"a/2", "b/1", "a/1", "ab", "a/10"} {
		if err := st.Put("ns", k, k); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Put("other", "a/1", "x"); err != nil {
		t.Fatal(err)
	}
	items, err := st.List("ns", "a/")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	keys := make([]string, len(items))
	for i, it := range items {
		keys[i] = it.Key
		if it.NS != "ns" {
			t.Fatalf("unexpected ns %q", it.NS)
		}
		var s string
		if _, err := st.GetJSON("ns", it.Key, &s); err != nil || s != it.Key {
			t.Fatalf("bad item %+v", it)
		}
	}
	if !sort.StringsAreSorted(keys) || !reflect.DeepEqual(keys, []string{"a/1", "a/10", "a/2"}) {
		t.Fatalf("List keys = %v", keys)
	}
	all, err := st.List("ns", "")
	if err != nil || len(all) != 5 {
		t.Fatalf("List all = %d, %v", len(all), err)
	}
	empty, err := st.List("nope", "")
	if err != nil || len(empty) != 0 {
		t.Fatalf("List missing ns = %v, %v", empty, err)
	}
}

func TestTruncatedFinalRecordRecovers(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Put("ns", "a", 1); err != nil {
		t.Fatal(err)
	}
	if err := st.Put("ns", "b", 2); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	walPath := filepath.Join(dir, walFileName)
	info, err := os.Stat(walPath)
	if err != nil {
		t.Fatal(err)
	}
	// Cut the final record mid-payload.
	if err := os.Truncate(walPath, info.Size()-3); err != nil {
		t.Fatal(err)
	}
	truncatedSize := info.Size() - 3

	st2, err := Open(dir, Options{})
	if err != nil {
		t.Fatalf("Open after truncated final record: %v", err)
	}
	if st2.ReadOnly() {
		t.Fatal("store should recover writable")
	}
	if v, ok, _ := st2.Get("ns", "a"); !ok || string(v) != "1" {
		t.Fatalf("a = %q, %v", v, ok)
	}
	if _, ok, _ := st2.Get("ns", "b"); ok {
		t.Fatal("incomplete final record should not be applied")
	}
	info2, err := os.Stat(walPath)
	if err != nil {
		t.Fatal(err)
	}
	if info2.Size() >= truncatedSize {
		t.Fatalf("WAL not truncated: size=%d, truncated=%d", info2.Size(), truncatedSize)
	}
	if err := st2.Put("ns", "c", 3); err != nil {
		t.Fatalf("write after recovery: %v", err)
	}
	if err := st2.Close(); err != nil {
		t.Fatal(err)
	}

	st3, err := Open(dir, Options{})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer st3.Close()
	if v, ok, _ := st3.Get("ns", "c"); !ok || string(v) != "3" {
		t.Fatalf("c = %q, %v", v, ok)
	}
}

func TestTruncatedFinalRecordAppendedGarbage(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Put("ns", "a", 1); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, walFileName), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte{0, 0, 0, 5, 1, 2}); err != nil {
		t.Fatal(err)
	}
	f.Close()

	st2, err := Open(dir, Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st2.Close()
	if v, ok, _ := st2.Get("ns", "a"); !ok || string(v) != "1" {
		t.Fatalf("a = %q, %v", v, ok)
	}
}

func TestCorruptedMiddleRecordReadOnly(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := st.Put("ns", fmt.Sprintf("k%d", i), i); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	walPath := filepath.Join(dir, walFileName)
	data, err := os.ReadFile(walPath)
	if err != nil {
		t.Fatal(err)
	}
	offsets := walRecordOffsets(t, data)
	if len(offsets) != 3 {
		t.Fatalf("expected 3 records, got %d", len(offsets))
	}
	// Flip a byte inside the payload of the second record.
	off := offsets[1]
	length := binary.BigEndian.Uint32(data[off : off+4])
	if length == 0 {
		t.Fatal("empty payload")
	}
	payloadStart := int(off) + walHeaderSize
	data[payloadStart+int(length)/2] ^= 0xff
	if err := os.WriteFile(walPath, data, 0o600); err != nil {
		t.Fatal(err)
	}

	st2, err := Open(dir, Options{})
	if err == nil {
		t.Fatal("Open should report corruption")
	}
	var e *errs.Error
	if !errors.As(err, &e) || e.Code != errs.StorageCorrupted {
		t.Fatalf("error = %v, want STORAGE_CORRUPTED", err)
	}
	if st2 == nil {
		t.Fatal("partially loaded store should be returned in read-only mode")
	}
	defer st2.Close()
	if !st2.ReadOnly() {
		t.Fatal("store must be read-only after corruption")
	}
	if v, ok, _ := st2.Get("ns", "k0"); !ok || string(v) != "0" {
		t.Fatalf("records before corruption should be readable: %q %v", v, ok)
	}
	if _, ok, _ := st2.Get("ns", "k1"); ok {
		t.Fatal("corrupt record must not be applied")
	}
	for _, fn := range []func() error{
		func() error { return st2.Put("ns", "x", 1) },
		func() error { return st2.Delete("ns", "k0") },
		func() error { return st2.Batch("ns", []Op{{Type: OpPut, Key: "y", Value: json.RawMessage(`1`)}}) },
		func() error { return st2.Snapshot() },
	} {
		err := fn()
		var re *errs.Error
		if !errors.As(err, &re) || re.Code != errs.StorageCorrupted {
			t.Fatalf("write on corrupt store = %v, want STORAGE_CORRUPTED", err)
		}
	}
	// The corrupt bytes must be left untouched on disk.
	after, _ := os.ReadFile(walPath)
	if !reflect.DeepEqual(after, data) {
		t.Fatal("corrupt WAL was modified")
	}
	// A second open must still report corruption (no silent healing).
	if _, err := Open(dir, Options{}); err == nil {
		t.Fatal("second Open should still report corruption")
	}
}

func TestSnapshotCompactionAndReopen(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir, Options{SnapshotEvery: 3})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := st.Put("ns", fmt.Sprintf("k%d", i), i); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, snapshotFileName)); err != nil {
		t.Fatalf("snapshot.dat missing: %v", err)
	}
	info, err := os.Stat(filepath.Join(dir, walFileName))
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != 0 {
		t.Fatalf("WAL should be empty after compaction, size=%d", info.Size())
	}
	// Write more records after compaction, then make another snapshot.
	for i := 3; i < 5; i++ {
		if err := st.Put("ns", fmt.Sprintf("k%d", i), i); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Snapshot(); err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, snapshotBackup)); err != nil {
		t.Fatalf("snapshot backup missing: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{snapshotFileName, snapshotBackup, walFileName} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s permissions = %o, want 600", name, fi.Mode().Perm())
		}
	}
	di, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("dir permissions = %o, want 700", di.Mode().Perm())
	}

	st2, err := Open(dir, Options{})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer st2.Close()
	for i := 0; i < 5; i++ {
		if v, ok, _ := st2.Get("ns", fmt.Sprintf("k%d", i)); !ok || string(v) != fmt.Sprint(i) {
			t.Fatalf("k%d = %q, %v", i, v, ok)
		}
	}
}

func TestReadOnlyStoreRejectsWrites(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Put("ns", "k", "v"); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := Open(dir, Options{ReadOnly: true})
	if err != nil {
		t.Fatalf("Open read-only: %v", err)
	}
	defer ro.Close()
	if !ro.ReadOnly() {
		t.Fatal("ReadOnly() = false")
	}
	if v, ok, _ := ro.Get("ns", "k"); !ok || string(v) != `"v"` {
		t.Fatalf("read-only Get = %q %v", v, ok)
	}
	if err := ro.Put("ns", "x", 1); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("Put = %v, want ErrReadOnly", err)
	}
	if err := ro.Delete("ns", "k"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("Delete = %v, want ErrReadOnly", err)
	}
	if err := ro.Batch("ns", nil); err != nil {
		t.Fatalf("empty Batch should be a no-op: %v", err)
	}
	if err := ro.Snapshot(); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("Snapshot = %v, want ErrReadOnly", err)
	}
}

func TestReadOnlyOpenDoesNotCreateWAL(t *testing.T) {
	dir := t.TempDir()
	ro, err := Open(dir, Options{ReadOnly: true})
	if err != nil {
		t.Fatalf("Open read-only empty dir: %v", err)
	}
	defer ro.Close()
	if _, err := os.Stat(filepath.Join(dir, walFileName)); !os.IsNotExist(err) {
		t.Fatalf("read-only open created WAL: %v", err)
	}
}

func TestConcurrentUse(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir, Options{SnapshotEvery: 8})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	const workers = 4
	const perWorker = 8
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				key := fmt.Sprintf("g%d/k%d", g, i)
				if err := st.Put("ns", key, map[string]int{"g": g, "i": i}); err != nil {
					errCh <- err
					return
				}
				if _, _, err := st.Get("ns", key); err != nil {
					errCh <- err
					return
				}
				if _, err := st.List("ns", fmt.Sprintf("g%d/", g)); err != nil {
					errCh <- err
					return
				}
			}
		}(g)
	}
	// Concurrent readers.
	for g := 0; g < 2; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWorker*2; i++ {
				_, _, _ = st.Get("ns", "g0/k0")
				_, _ = st.List("ns", "")
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent op: %v", err)
	}
	items, err := st.List("ns", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != workers*perWorker {
		t.Fatalf("got %d items, want %d", len(items), workers*perWorker)
	}
	st.Snapshot()
	// Delete half concurrently with another snapshot.
	if err := st.Delete("ns", "g0/k0"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := st.Get("ns", "g0/k0"); ok {
		t.Fatal("delete not visible")
	}
}

func walRecordOffsets(t *testing.T, data []byte) []int64 {
	t.Helper()
	var offsets []int64
	var off int64
	for off < int64(len(data)) {
		if len(data)-int(off) < walHeaderSize+walChecksumSize {
			t.Fatalf("short record at offset %d", off)
		}
		length := int64(binary.BigEndian.Uint32(data[off : off+4]))
		offsets = append(offsets, off)
		off += int64(walHeaderSize) + length + int64(walChecksumSize)
	}
	if off != int64(len(data)) {
		t.Fatalf("record lengths do not match file size: off=%d len=%d", off, len(data))
	}
	return offsets
}
