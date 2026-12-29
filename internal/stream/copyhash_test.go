//go:build linux

package stream

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"os"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

func TestCopyFilesAndDirectories(t *testing.T) {
	env := newEnv(t, Options{})
	big := makePattern(5*1024*1024 + 4321)
	env.writeFile("/src/file.bin", big)
	env.writeFile("/src/small.txt", []byte("small-source"))
	env.mkdir("/dst")
	env.writeFile("/dst/small.txt", []byte("old-destination"))

	t.Run("single file", func(t *testing.T) {
		res := env.mustInvoke("filesystem.copy", "copy", map[string]any{
			"source": "/src/file.bin", "destination": "/dst/file.bin",
		})
		if res["files"].(int) != 1 || res["bytes"].(int64) != int64(len(big)) || res["dirs"].(int) != 0 {
			t.Fatalf("copy result = %#v", res)
		}
		if got := env.readFile("/dst/file.bin"); !bytes.Equal(got, big) {
			t.Fatalf("copied file mismatch: got %d want %d", len(got), len(big))
		}

		// Existing destination requires overwrite.
		if er := env.mustErr("filesystem.copy", "copy", map[string]any{
			"source": "/src/small.txt", "destination": "/dst/small.txt",
		}); er.Code != errs.Conflict {
			t.Fatalf("overwrite=false code = %s, want CONFLICT", er.Code)
		}
		if got := env.readFile("/dst/small.txt"); string(got) != "old-destination" {
			t.Fatalf("destination changed without overwrite: %q", got)
		}
		res = env.mustInvoke("filesystem.copy", "copy", map[string]any{
			"source": "/src/small.txt", "destination": "/dst/small.txt", "overwrite": true,
		})
		if res["files"].(int) != 1 || res["bytes"].(int64) != int64(len("small-source")) {
			t.Fatalf("overwrite result = %#v", res)
		}
		if got := env.readFile("/dst/small.txt"); string(got) != "small-source" {
			t.Fatalf("overwrite content = %q", got)
		}

		// Type mismatches are rejected even with overwrite.
		if er := env.mustErr("filesystem.copy", "copy", map[string]any{
			"source": "/src/small.txt", "destination": "/dst", "overwrite": true,
		}); er.Code != errs.Conflict {
			t.Fatalf("file onto directory code = %s", er.Code)
		}
		if er := env.mustErr("filesystem.copy", "copy", map[string]any{
			"source": "/src/small.txt", "destination": "/src/small.txt",
		}); er.Code != errs.InvalidArgument {
			t.Fatalf("same source/destination code = %s", er.Code)
		}
		// Missing destination parent fails without creating anything.
		if _, er := env.invokeRaw("filesystem.copy", "copy", map[string]any{
			"source": "/src/small.txt", "destination": "/missing-dir/out.txt",
		}, "plugin-a", "user-1"); er == nil {
			t.Fatal("copy into missing parent succeeded")
		}
		if env.exists("/missing-dir/out.txt") {
			t.Fatal("copy into missing parent created a file")
		}
	})

	t.Run("directory", func(t *testing.T) {
		env.writeFile("/tree/a.txt", []byte("tree-a"))
		env.writeFile("/tree/sub/b.bin", big)
		env.mkdir("/tree/empty")

		if er := env.mustErr("filesystem.copy", "copy", map[string]any{
			"source": "/tree", "destination": "/tree-copy",
		}); er.Code != errs.InvalidArgument {
			t.Fatalf("non-recursive dir copy code = %s, want INVALID_ARGUMENT", er.Code)
		}
		res := env.mustInvoke("filesystem.copy", "copy", map[string]any{
			"source": "/tree", "destination": "/tree-copy", "recursive": true,
		})
		if res["files"].(int) != 2 || res["dirs"].(int) != 3 || res["bytes"].(int64) != int64(len("tree-a")+len(big)) {
			t.Fatalf("dir copy result = %#v", res)
		}
		if got := env.readFile("/tree-copy/a.txt"); string(got) != "tree-a" {
			t.Fatalf("tree a.txt = %q", got)
		}
		if got := env.readFile("/tree-copy/sub/b.bin"); !bytes.Equal(got, big) {
			t.Fatalf("tree b.bin mismatch")
		}
		if info, err := os.Stat(env.hostPath("/tree-copy/empty")); err != nil || !info.IsDir() {
			t.Fatalf("empty dir not copied: %v", err)
		}

		// Existing destination directory needs overwrite.
		if er := env.mustErr("filesystem.copy", "copy", map[string]any{
			"source": "/tree", "destination": "/tree-copy", "recursive": true,
		}); er.Code != errs.Conflict {
			t.Fatalf("existing dir overwrite=false code = %s", er.Code)
		}
		// Overwrite merges and leaves extra destination files alone.
		env.writeFile("/tree-copy/extra.txt", []byte("extra"))
		env.writeFile("/tree/a.txt", []byte("tree-a-updated"))
		res = env.mustInvoke("filesystem.copy", "copy", map[string]any{
			"source": "/tree", "destination": "/tree-copy", "recursive": true, "overwrite": true,
		})
		if res["files"].(int) != 2 {
			t.Fatalf("merge result = %#v", res)
		}
		if got := env.readFile("/tree-copy/a.txt"); string(got) != "tree-a-updated" {
			t.Fatalf("merge did not overwrite a.txt: %q", got)
		}
		if got := env.readFile("/tree-copy/extra.txt"); string(got) != "extra" {
			t.Fatalf("merge removed extra file: %q", got)
		}
		// Destination inside source is rejected.
		if er := env.mustErr("filesystem.copy", "copy", map[string]any{
			"source": "/tree", "destination": "/tree/inside", "recursive": true,
		}); er.Code != errs.InvalidArgument {
			t.Fatalf("destination inside source code = %s", er.Code)
		}
		// Directory onto existing file is rejected even with overwrite.
		env.writeFile("/tree-file", []byte("x"))
		if er := env.mustErr("filesystem.copy", "copy", map[string]any{
			"source": "/tree", "destination": "/tree-file", "recursive": true, "overwrite": true,
		}); er.Code != errs.Conflict {
			t.Fatalf("dir onto file code = %s", er.Code)
		}
	})

	t.Run("symlinks rejected", func(t *testing.T) {
		env.writeFile("/linksrc/a.txt", []byte("a"))
		env.symlink("/linksrc/a.txt", "/linksrc/link")
		if er := env.mustErr("filesystem.copy", "copy", map[string]any{
			"source": "/linksrc", "destination": "/linksrc-copy", "recursive": true,
		}); er.Code != errs.PermissionDenied {
			t.Fatalf("symlink inside source code = %s, want PERMISSION_DENIED", er.Code)
		}
		if env.exists("/linksrc-copy/link") {
			t.Fatal("symlink was followed or copied")
		}
		if er := env.mustErr("filesystem.copy", "copy", map[string]any{
			"source": "/linksrc/link", "destination": "/link-copy",
		}); er.Code != errs.PermissionDenied {
			t.Fatalf("symlink root source code = %s", er.Code)
		}
	})

	t.Run("invalid args", func(t *testing.T) {
		cases := []struct {
			op   string
			args map[string]any
			code string
		}{
			{"copy", map[string]any{}, errs.InvalidArgument},
			{"copy", map[string]any{"source": "/src/small.txt"}, errs.InvalidArgument},
			{"copy", map[string]any{"source": "/src/small.txt", "destination": "/x", "recursive": "yes"}, errs.InvalidArgument},
			{"copy", map[string]any{"source": "/src/small.txt", "destination": "/x", "overwrite": 1}, errs.InvalidArgument},
			{"copy", map[string]any{"source": "/forbidden/a", "destination": "/x"}, errs.PermissionDenied},
			{"copy", map[string]any{"source": "/src/small.txt", "destination": "/forbidden/x"}, errs.PermissionDenied},
			{"bogus", map[string]any{}, errs.InvalidArgument},
		}
		for _, tc := range cases {
			er := env.mustErr("filesystem.copy", tc.op, tc.args)
			if er.Code != tc.code {
				t.Errorf("%s %v code = %s, want %s", tc.op, tc.args, er.Code, tc.code)
			}
		}
	})
}

func TestHash(t *testing.T) {
	env := newEnv(t, Options{})
	big := makePattern(5*1024*1024 + 999)
	env.writeFile("/big.bin", big)
	env.mkdir("/dir")
	env.symlink("/big.bin", "/link.bin")

	sum256 := sha256.Sum256(big)
	res := env.mustInvoke("filesystem.hash", "hash", map[string]any{"path": "/big.bin"})
	if res["algorithm"] != "sha256" || res["hash"] != hex.EncodeToString(sum256[:]) ||
		res["path"] != "/big.bin" || res["size"].(int64) != int64(len(big)) {
		t.Fatalf("sha256 result = %#v", res)
	}
	sum512 := sha512.Sum512(big)
	res = env.mustInvoke("filesystem.hash", "hash", map[string]any{"path": "/big.bin", "algorithm": "sha512"})
	if res["algorithm"] != "sha512" || res["hash"] != hex.EncodeToString(sum512[:]) {
		t.Fatalf("sha512 result = %#v", res)
	}
	res = env.mustInvoke("filesystem.hash", "hash", map[string]any{"path": "/big.bin", "algorithm": "SHA256"})
	if res["algorithm"] != "sha256" {
		t.Fatalf("uppercase algorithm result = %#v", res)
	}

	cases := []struct {
		op   string
		args map[string]any
		code string
	}{
		{"hash", map[string]any{}, errs.InvalidArgument},
		{"hash", map[string]any{"path": "/big.bin", "algorithm": "md5"}, errs.InvalidArgument},
		{"hash", map[string]any{"path": "/big.bin", "algorithm": 256}, errs.InvalidArgument},
		{"hash", map[string]any{"path": "/dir"}, errs.InvalidArgument},
		{"hash", map[string]any{"path": "/link.bin"}, errs.PermissionDenied},
		{"hash", map[string]any{"path": "/missing.bin"}, errs.NotFound},
		{"hash", map[string]any{"path": "/forbidden/big.bin"}, errs.PermissionDenied},
		{"bogus", map[string]any{"path": "/big.bin"}, errs.InvalidArgument},
	}
	for _, tc := range cases {
		er := env.mustErr("filesystem.hash", tc.op, tc.args)
		if er.Code != tc.code {
			t.Errorf("%s %v code = %s, want %s", tc.op, tc.args, er.Code, tc.code)
		}
	}
}
