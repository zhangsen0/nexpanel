//go:build linux

package stream

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

func TestStreamLargeRoundTrip(t *testing.T) {
	env := newEnv(t, Options{})
	data := makePattern(5*1024*1024 + 54321)
	env.writeFile("/big.bin", data)

	readRes := env.mustInvoke("filesystem.stream", "open_read", map[string]any{"path": "/big.bin"})
	readID, _ := readRes["stream_id"].(string)
	if readID == "" {
		t.Fatal("open_read returned empty stream_id")
	}
	if size, ok := readRes["size"].(int64); !ok || size != int64(len(data)) {
		t.Fatalf("open_read size = %#v, want %d", readRes["size"], len(data))
	}
	if call, ok := env.auth.lastCall(); !ok || call.write {
		t.Fatalf("open_read authorization call = %#v, want write=false", call)
	}

	var got []byte
	chunks := 0
	// First read with a small max_bytes, then default chunks.
	res := env.mustInvoke("filesystem.stream", "read", map[string]any{"stream_id": readID, "max_bytes": 4096})
	got = append(got, decodeB64(t, res["data_base64"].(string))...)
	if res["read_bytes"].(int) != 4096 || res["eof"].(bool) {
		t.Fatalf("first read = %#v", res)
	}
	chunks++
	for {
		res = env.mustInvoke("filesystem.stream", "read", map[string]any{"stream_id": readID})
		dataChunk := decodeB64(t, res["data_base64"].(string))
		if res["read_bytes"].(int) != len(dataChunk) {
			t.Fatalf("read_bytes %d != decoded %d", res["read_bytes"], len(dataChunk))
		}
		got = append(got, dataChunk...)
		chunks++
		if res["eof"].(bool) {
			break
		}
		if chunks > 100 {
			t.Fatal("read did not reach eof")
		}
	}
	if chunks < 10 {
		t.Fatalf("expected multiple chunks, got %d", chunks)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("read round-trip mismatch: got %d bytes want %d", len(got), len(data))
	}
	// Reading after EOF returns an empty chunk with eof=true.
	eofRes := env.mustInvoke("filesystem.stream", "read", map[string]any{"stream_id": readID})
	if eofRes["read_bytes"].(int) != 0 || !eofRes["eof"].(bool) || eofRes["data_base64"].(string) != "" {
		t.Fatalf("read after eof = %#v", eofRes)
	}
	closeRes := env.mustInvoke("filesystem.stream", "close", map[string]any{"stream_id": readID})
	if closeRes["ok"] != true {
		t.Fatalf("close = %#v", closeRes)
	}
	if _, er := env.invokeRaw("filesystem.stream", "close", map[string]any{"stream_id": readID}, "plugin-a", "user-1"); er == nil {
		t.Fatal("closing a closed stream succeeded")
	}

	// Write the same content through a write stream.
	openRes := env.mustInvoke("filesystem.stream", "open_write", map[string]any{"path": "/big.copy", "mode": 0o600})
	writeID, _ := openRes["stream_id"].(string)
	if writeID == "" {
		t.Fatal("open_write returned empty stream_id")
	}
	if call, ok := env.auth.lastCall(); !ok || !call.write {
		t.Fatalf("open_write authorization call = %#v, want write=true", call)
	}
	const writeChunk = 512 * 1024
	for off := 0; off < len(data); off += writeChunk {
		end := off + writeChunk
		if end > len(data) {
			end = len(data)
		}
		encoded := base64.StdEncoding.EncodeToString(data[off:end])
		wres := env.mustInvoke("filesystem.stream", "write", map[string]any{
			"stream_id":   writeID,
			"data_base64": encoded,
		})
		if wres["written"].(int) != end-off {
			t.Fatalf("write ack = %#v, want %d", wres, end-off)
		}
	}
	closeRes = env.mustInvoke("filesystem.stream", "close", map[string]any{"stream_id": writeID})
	if closeRes["ok"] != true {
		t.Fatalf("close write = %#v", closeRes)
	}
	if written := env.readFile("/big.copy"); !bytes.Equal(written, data) {
		t.Fatalf("write round-trip mismatch: got %d bytes want %d", len(written), len(data))
	}
	st, err := os.Stat(env.hostPath("/big.copy"))
	if err != nil {
		t.Fatalf("stat copy: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 600", st.Mode().Perm())
	}
}

func TestStreamOwnershipExpiryAndLimits(t *testing.T) {
	t.Run("ownership", func(t *testing.T) {
		env := newEnv(t, Options{MaxStreams: 2})
		env.writeFile("/owned.bin", []byte("owned-data"))
		open, er := env.invokeRaw("filesystem.stream", "open_read", map[string]any{"path": "/owned.bin"}, "plugin-a", "user-1")
		if er != nil {
			t.Fatalf("open_read: %v", er)
		}
		id := open.(map[string]any)["stream_id"].(string)
		for _, owner := range [][2]string{{"plugin-b", "user-1"}, {"plugin-a", "user-2"}, {"plugin-b", "user-2"}} {
			if _, er := env.invokeRaw("filesystem.stream", "read", map[string]any{"stream_id": id}, owner[0], owner[1]); er == nil {
				t.Fatalf("read by non-owner %v succeeded", owner)
			} else if er.Code != errs.NotFound {
				t.Fatalf("read by non-owner code = %s, want NOT_FOUND", er.Code)
			}
			if _, er := env.invokeRaw("filesystem.stream", "close", map[string]any{"stream_id": id}, owner[0], owner[1]); er == nil {
				t.Fatalf("close by non-owner %v succeeded", owner)
			}
		}
		// Owner can still use and close the stream.
		if _, er := env.invokeRaw("filesystem.stream", "read", map[string]any{"stream_id": id}, "plugin-a", "user-1"); er != nil {
			t.Fatalf("owner read: %v", er)
		}
		if _, er := env.invokeRaw("filesystem.stream", "close", map[string]any{"stream_id": id}, "plugin-a", "user-1"); er != nil {
			t.Fatalf("owner close: %v", er)
		}
	})

	t.Run("max streams", func(t *testing.T) {
		env := newEnv(t, Options{MaxStreams: 2})
		env.writeFile("/a.bin", []byte("a"))
		open := func() string {
			res := env.mustInvoke("filesystem.stream", "open_read", map[string]any{"path": "/a.bin"})
			return res["stream_id"].(string)
		}
		id1 := open()
		id2 := open()
		er := env.mustErr("filesystem.stream", "open_read", map[string]any{"path": "/a.bin"})
		if er.Code != errs.Conflict {
			t.Fatalf("third open code = %s, want CONFLICT", er.Code)
		}
		env.mustInvoke("filesystem.stream", "close", map[string]any{"stream_id": id1})
		id3 := open()
		env.mustInvoke("filesystem.stream", "close", map[string]any{"stream_id": id2})
		env.mustInvoke("filesystem.stream", "close", map[string]any{"stream_id": id3})
	})

	t.Run("idle expiry", func(t *testing.T) {
		env := newEnv(t, Options{StreamIdleTimeout: 120 * time.Millisecond})
		env.writeFile("/idle.bin", []byte("idle-data"))
		open := env.mustInvoke("filesystem.stream", "open_read", map[string]any{"path": "/idle.bin"})
		id := open["stream_id"].(string)
		time.Sleep(320 * time.Millisecond)
		if _, er := env.invokeRaw("filesystem.stream", "read", map[string]any{"stream_id": id}, "plugin-a", "user-1"); er == nil {
			t.Fatal("reading an expired stream succeeded")
		} else if er.Code != errs.NotFound {
			t.Fatalf("expired read code = %s, want NOT_FOUND", er.Code)
		}
		if _, er := env.invokeRaw("filesystem.stream", "close", map[string]any{"stream_id": id}, "plugin-a", "user-1"); er == nil {
			t.Fatal("closing an expired stream succeeded")
		}
	})

	t.Run("write expiry aborts atomically", func(t *testing.T) {
		env := newEnv(t, Options{StreamIdleTimeout: 120 * time.Millisecond})
		open := env.mustInvoke("filesystem.stream", "open_write", map[string]any{"path": "/expired.bin"})
		id := open["stream_id"].(string)
		env.mustInvoke("filesystem.stream", "write", map[string]any{
			"stream_id":   id,
			"data_base64": base64.StdEncoding.EncodeToString([]byte("partial")),
		})
		time.Sleep(320 * time.Millisecond)
		if _, er := env.invokeRaw("filesystem.stream", "write", map[string]any{
			"stream_id": id, "data_base64": base64.StdEncoding.EncodeToString([]byte("more")),
		}, "plugin-a", "user-1"); er == nil {
			t.Fatal("writing to an expired write stream succeeded")
		}
		if _, er := env.invokeRaw("filesystem.stream", "close", map[string]any{"stream_id": id}, "plugin-a", "user-1"); er == nil {
			t.Fatal("closing an expired write stream succeeded")
		}
		if env.exists("/expired.bin") {
			t.Fatal("aborted write stream committed a destination file")
		}
		// The atomic temp file must be cleaned up.
		deadline := time.Now().Add(2 * time.Second)
		for {
			matches, _ := filepath.Glob(filepath.Join(env.dir, ".nexpanel-write-*"))
			if len(matches) == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("temporary write files were not cleaned up: %v", matches)
			}
			time.Sleep(20 * time.Millisecond)
		}
	})

	t.Run("max read chunk", func(t *testing.T) {
		env := newEnv(t, Options{})
		data := makePattern(600 * 1024)
		env.writeFile("/chunked.bin", data)
		open := env.mustInvoke("filesystem.stream", "open_read", map[string]any{"path": "/chunked.bin"})
		id := open["stream_id"].(string)
		res := env.mustInvoke("filesystem.stream", "read", map[string]any{
			"stream_id": id, "max_bytes": 1 << 30,
		})
		if res["read_bytes"].(int) != int(MaxChunkSize) {
			t.Fatalf("read_bytes = %v, want capped %d", res["read_bytes"], MaxChunkSize)
		}
		if res["eof"].(bool) {
			t.Fatal("unexpected eof at chunk boundary")
		}
		res = env.mustInvoke("filesystem.stream", "read", map[string]any{"stream_id": id, "max_bytes": 1024})
		if res["read_bytes"].(int) != 1024 {
			t.Fatalf("read_bytes = %v, want 1024", res["read_bytes"])
		}
		env.mustInvoke("filesystem.stream", "close", map[string]any{"stream_id": id})
	})

	t.Run("invalid args and types", func(t *testing.T) {
		env := newEnv(t, Options{})
		env.writeFile("/f.bin", []byte("hello world"))
		env.mkdir("/dir")
		env.symlink("/f.bin", "/link")

		cases := []struct {
			op   string
			args map[string]any
			code string
		}{
			{"open_read", map[string]any{}, errs.InvalidArgument},
			{"open_read", map[string]any{"path": ""}, errs.InvalidArgument},
			{"open_read", map[string]any{"path": "/dir"}, errs.InvalidArgument},
			{"open_read", map[string]any{"path": "/link"}, errs.PermissionDenied},
			{"open_read", map[string]any{"path": "/forbidden/f"}, errs.PermissionDenied},
			{"open_write", map[string]any{}, errs.InvalidArgument},
			{"open_write", map[string]any{"path": "/dir"}, errs.InvalidArgument},
			{"open_write", map[string]any{"path": "/link"}, errs.PermissionDenied},
			{"open_write", map[string]any{"path": "/x.bin", "mode": 0o1000}, errs.InvalidArgument},
			{"open_write", map[string]any{"path": "/x.bin", "mode": "0644"}, errs.InvalidArgument},
			{"open_write", map[string]any{"path": "/missing-parent/x.bin"}, errs.NotFound},
			{"read", map[string]any{}, errs.InvalidArgument},
			{"read", map[string]any{"stream_id": "does-not-exist"}, errs.NotFound},
			{"write", map[string]any{}, errs.InvalidArgument},
			{"close", map[string]any{}, errs.InvalidArgument},
			{"close", map[string]any{"stream_id": "does-not-exist"}, errs.NotFound},
			{"bogus_operation", map[string]any{}, errs.InvalidArgument},
		}
		for _, tc := range cases {
			er := env.mustErr("filesystem.stream", tc.op, tc.args)
			if er.Code != tc.code {
				t.Errorf("%s %v: code = %s, want %s", tc.op, tc.args, er.Code, tc.code)
			}
		}

		// Wrong stream type and read limits.
		readOpen := env.mustInvoke("filesystem.stream", "open_read", map[string]any{"path": "/f.bin"})
		readID := readOpen["stream_id"].(string)
		if er := env.mustErr("filesystem.stream", "write", map[string]any{
			"stream_id": readID, "data_base64": "",
		}); er.Code != errs.InvalidArgument {
			t.Errorf("write on read stream code = %s", er.Code)
		}
		if er := env.mustErr("filesystem.stream", "read", map[string]any{
			"stream_id": readID, "max_bytes": -1,
		}); er.Code != errs.InvalidArgument {
			t.Errorf("negative max_bytes code = %s", er.Code)
		}
		env.mustInvoke("filesystem.stream", "close", map[string]any{"stream_id": readID})

		writeOpen := env.mustInvoke("filesystem.stream", "open_write", map[string]any{"path": "/empty.bin"})
		writeID := writeOpen["stream_id"].(string)
		if er := env.mustErr("filesystem.stream", "read", map[string]any{"stream_id": writeID}); er.Code != errs.InvalidArgument {
			t.Errorf("read on write stream code = %s", er.Code)
		}
		if er := env.mustErr("filesystem.stream", "write", map[string]any{"stream_id": writeID}); er.Code != errs.InvalidArgument {
			t.Errorf("write without data_base64 code = %s", er.Code)
		}
		if er := env.mustErr("filesystem.stream", "write", map[string]any{
			"stream_id": writeID, "data_base64": "!!!not-base64!!!",
		}); er.Code != errs.InvalidArgument {
			t.Errorf("invalid base64 code = %s", er.Code)
		}
		tooBig := base64.StdEncoding.EncodeToString(make([]byte, MaxChunkSize+1))
		if er := env.mustErr("filesystem.stream", "write", map[string]any{
			"stream_id": writeID, "data_base64": tooBig,
		}); er.Code != errs.RequestTooLarge {
			t.Errorf("oversized chunk code = %s", er.Code)
		}
		env.mustInvoke("filesystem.stream", "close", map[string]any{"stream_id": writeID})
		if data := env.readFile("/empty.bin"); len(data) != 0 {
			t.Fatalf("rejected writes produced %d bytes", len(data))
		}

		if _, er := env.invokeRaw("filesystem.unknown", "x", nil, "plugin-a", "user-1"); er == nil || er.Code != errs.Unsupported {
			t.Fatalf("unknown capability error = %v", er)
		}
	})
}
