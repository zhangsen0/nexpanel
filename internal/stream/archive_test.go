//go:build linux

package stream

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"fmt"
	"os"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

func TestArchiveFormatsRoundTrip(t *testing.T) {
	env := newEnv(t, Options{})
	big := makePattern(5*1024*1024 + 777)
	alpha := []byte("alpha-content")
	env.writeFile("/src/a.txt", alpha)
	env.writeFile("/src/sub/b.bin", big)
	env.mkdir("/src/empty")
	env.symlink("../a.txt", "/src/link")
	env.mkdir("/out")

	cases := []struct {
		name    string
		dest    string
		extract string
		format  string
	}{
		{"tar", "/out/archive.tar", "/extract-tar", "tar"},
		{"tar.gz", "/out/archive.tar.gz", "/extract-targz", "tar.gz"},
		{"zip", "/out/archive.zip", "/extract-zip", "zip"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			createRes := env.mustInvoke("filesystem.archive", "create", map[string]any{
				"paths":       []any{"/src"},
				"destination": tc.dest,
			})
			if createRes["format"] != tc.format {
				t.Fatalf("create format = %v, want %s", createRes["format"], tc.format)
			}
			if createRes["files"].(int) != 2 || createRes["dirs"].(int) != 3 ||
				createRes["skipped"].(int) != 1 || createRes["bytes"].(int64) != int64(len(alpha)+len(big)) {
				t.Fatalf("create counts = %#v", createRes)
			}
			if !env.exists(tc.dest) {
				t.Fatalf("archive %s was not created", tc.dest)
			}

			extractRes := env.mustInvoke("filesystem.archive", "extract", map[string]any{
				"archive":     tc.dest,
				"destination": tc.extract,
			})
			if extractRes["format"] != tc.format {
				t.Fatalf("extract format = %v, want %s", extractRes["format"], tc.format)
			}
			if extractRes["files"].(int) != 2 || extractRes["dirs"].(int) != 3 ||
				extractRes["skipped"].(int) != 0 || extractRes["bytes"].(int64) != int64(len(alpha)+len(big)) {
				t.Fatalf("extract counts = %#v", extractRes)
			}
			if got := env.readFile(tc.extract + "/src/a.txt"); !bytes.Equal(got, alpha) {
				t.Fatalf("a.txt mismatch: %q", got)
			}
			if got := env.readFile(tc.extract + "/src/sub/b.bin"); !bytes.Equal(got, big) {
				t.Fatalf("big file mismatch: got %d bytes want %d", len(got), len(big))
			}
			info, err := os.Stat(env.hostPath(tc.extract + "/src/empty"))
			if err != nil || !info.IsDir() {
				t.Fatalf("empty directory not extracted: %v", err)
			}
			if _, err := os.Lstat(env.hostPath(tc.extract + "/src/link")); err == nil {
				t.Fatal("symlink was archived or extracted")
			}
		})
	}

	t.Run("explicit format without extension", func(t *testing.T) {
		env.mkdir("/tree")
		env.writeFile("/tree/x.txt", []byte("x-content"))
		res := env.mustInvoke("filesystem.archive", "create", map[string]any{
			"paths":       []string{"/tree"},
			"destination": "/custom.bin",
			"format":      "tar.gz",
		})
		if res["format"] != "tar.gz" {
			t.Fatalf("format = %v", res["format"])
		}
		env.mustInvoke("filesystem.archive", "extract", map[string]any{
			"archive":     "/custom.bin",
			"destination": "/custom-out",
			"format":      "tar.gz",
		})
		if got := env.readFile("/custom-out/tree/x.txt"); string(got) != "x-content" {
			t.Fatalf("extracted content = %q", got)
		}
	})
}

type tarTestEntry struct {
	hdr  tar.Header
	data []byte
}

func writeTestTar(t *testing.T, hostPath string, entries []tarTestEntry) {
	t.Helper()
	f, err := os.Create(hostPath)
	if err != nil {
		t.Fatalf("create tar: %v", err)
	}
	tw := tar.NewWriter(f)
	for i := range entries {
		hdr := entries[i].hdr
		if hdr.Typeflag == 0 {
			hdr.Typeflag = tar.TypeReg
		}
		if hdr.Mode == 0 {
			hdr.Mode = 0o644
		}
		if hdr.Typeflag == tar.TypeReg && hdr.Size == 0 {
			hdr.Size = int64(len(entries[i].data))
		}
		if err := tw.WriteHeader(&hdr); err != nil {
			tw.Close()
			f.Close()
			t.Fatalf("write tar header %q: %v", hdr.Name, err)
		}
		if len(entries[i].data) > 0 {
			if _, err := tw.Write(entries[i].data); err != nil {
				tw.Close()
				f.Close()
				t.Fatalf("write tar data %q: %v", hdr.Name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		f.Close()
		t.Fatalf("close tar: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close tar file: %v", err)
	}
}

type zipTestEntry struct {
	name    string
	data    []byte
	symlink bool
	dir     bool
}

func writeTestZip(t *testing.T, hostPath string, entries []zipTestEntry) {
	t.Helper()
	f, err := os.Create(hostPath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(f)
	for _, e := range entries {
		hdr := &zip.FileHeader{Name: e.name, Method: zip.Store}
		switch {
		case e.symlink:
			hdr.SetMode(os.ModeSymlink | 0o777)
		case e.dir:
			hdr.SetMode(os.ModeDir | 0o755)
		default:
			hdr.SetMode(0o644)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			zw.Close()
			f.Close()
			t.Fatalf("create zip header %q: %v", e.name, err)
		}
		if len(e.data) > 0 {
			if _, err := w.Write(e.data); err != nil {
				zw.Close()
				f.Close()
				t.Fatalf("write zip data %q: %v", e.name, err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		f.Close()
		t.Fatalf("close zip: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close zip file: %v", err)
	}
}

func TestArchiveExtractRejectsUnsafeEntries(t *testing.T) {
	env := newEnv(t, Options{})
	badNames := []string{
		"../evil.txt",
		"a/../../evil.txt",
		"/abs.txt",
		`back\slash.txt`,
		"C:evil.txt",
	}
	for i, name := range badNames {
		t.Run(fmt.Sprintf("tar name %d", i), func(t *testing.T) {
			archive := fmt.Sprintf("/bad-%d.tar", i)
			writeTestTar(t, env.hostPath(archive), []tarTestEntry{{
				hdr:  tar.Header{Name: name, Mode: 0o644},
				data: []byte("evil"),
			}})
			er := env.mustErr("filesystem.archive", "extract", map[string]any{
				"archive": archive, "destination": "/bad-dest", "format": "tar",
			})
			if er.Code != errs.InvalidArgument {
				t.Errorf("code = %s, want INVALID_ARGUMENT", er.Code)
			}
			for _, escaped := range []string{"/evil.txt", "/abs.txt", `back\slash.txt`, "/C:evil.txt"} {
				if env.exists(escaped) {
					t.Errorf("archive entry escaped destination to %s", escaped)
				}
			}
		})
	}
	t.Run("zip traversal", func(t *testing.T) {
		writeTestZip(t, env.hostPath("/bad.zip"), []zipTestEntry{{name: "../evilzip.txt", data: []byte("evil")}})
		if er := env.mustErr("filesystem.archive", "extract", map[string]any{
			"archive": "/bad.zip", "destination": "/bad-zip-dest",
		}); er == nil {
			t.Fatal("zip traversal accepted")
		}
		if env.exists("/evilzip.txt") {
			t.Fatal("zip entry escaped destination")
		}
	})

	linkCases := []struct {
		name string
		hdr  tar.Header
	}{
		{"symlink", tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd", Mode: 0o777}},
		{"hardlink", tar.Header{Name: "hard", Typeflag: tar.TypeLink, Linkname: "/etc/passwd", Mode: 0o644}},
		{"char device", tar.Header{Name: "chr", Typeflag: tar.TypeChar, Mode: 0o600}},
		{"block device", tar.Header{Name: "blk", Typeflag: tar.TypeBlock, Mode: 0o600}},
		{"fifo", tar.Header{Name: "fifo", Typeflag: tar.TypeFifo, Mode: 0o600}},
	}
	for i, tc := range linkCases {
		t.Run("tar "+tc.name, func(t *testing.T) {
			archive := fmt.Sprintf("/special-%d.tar", i)
			writeTestTar(t, env.hostPath(archive), []tarTestEntry{{hdr: tc.hdr}})
			if _, er := env.invokeRaw("filesystem.archive", "extract", map[string]any{
				"archive": archive, "destination": "/special-dest", "format": "tar",
			}, "plugin-a", "user-1"); er == nil {
				t.Fatalf("archive entry %s was accepted", tc.name)
			}
			if env.exists("/special-dest/" + tc.hdr.Name) {
				t.Fatalf("unsafe entry %s was created", tc.hdr.Name)
			}
		})
	}
	t.Run("zip symlink", func(t *testing.T) {
		writeTestZip(t, env.hostPath("/link.zip"), []zipTestEntry{{name: "link", data: []byte("/etc/passwd"), symlink: true}})
		if _, er := env.invokeRaw("filesystem.archive", "extract", map[string]any{
			"archive": "/link.zip", "destination": "/zip-link-dest",
		}, "plugin-a", "user-1"); er == nil {
			t.Fatal("zip symlink was accepted")
		}
		if env.exists("/zip-link-dest/link") {
			t.Fatal("zip symlink was created")
		}
	})
}

func TestArchiveExtractDirectoryFileConflicts(t *testing.T) {
	env := newEnv(t, Options{})
	// A directory entry followed by a regular file with the same name.
	writeTestTar(t, env.hostPath("/dir-then-file.tar"), []tarTestEntry{
		{hdr: tar.Header{Name: "a/", Typeflag: tar.TypeDir, Mode: 0o755}},
		{hdr: tar.Header{Name: "a", Typeflag: tar.TypeReg, Mode: 0o644}, data: []byte("file")},
	})
	er := env.mustErr("filesystem.archive", "extract", map[string]any{
		"archive": "/dir-then-file.tar", "destination": "/conflict1", "format": "tar",
	})
	if er.Code != errs.Conflict {
		t.Fatalf("dir-then-file code = %s, want CONFLICT", er.Code)
	}
	if !env.exists("/conflict1/a") {
		t.Fatal("directory was not created before conflict")
	}

	// A regular file entry followed by a directory of the same name.
	writeTestTar(t, env.hostPath("/file-then-dir.tar"), []tarTestEntry{
		{hdr: tar.Header{Name: "b", Typeflag: tar.TypeReg, Mode: 0o644}, data: []byte("file")},
		{hdr: tar.Header{Name: "b/", Typeflag: tar.TypeDir, Mode: 0o755}},
	})
	er = env.mustErr("filesystem.archive", "extract", map[string]any{
		"archive": "/file-then-dir.tar", "destination": "/conflict2", "format": "tar",
	})
	if er.Code != errs.Conflict {
		t.Fatalf("file-then-dir code = %s, want CONFLICT", er.Code)
	}
	if got := env.readFile("/conflict2/b"); string(got) != "file" {
		t.Fatalf("existing file content changed: %q", got)
	}

	// A file entry whose parent already exists as a file must not replace it.
	writeTestTar(t, env.hostPath("/nested-conflict.tar"), []tarTestEntry{
		{hdr: tar.Header{Name: "p", Typeflag: tar.TypeReg, Mode: 0o644}, data: []byte("pfile")},
		{hdr: tar.Header{Name: "p/q", Typeflag: tar.TypeReg, Mode: 0o644}, data: []byte("q")},
	})
	if _, er := env.invokeRaw("filesystem.archive", "extract", map[string]any{
		"archive": "/nested-conflict.tar", "destination": "/conflict3", "format": "tar",
	}, "plugin-a", "user-1"); er == nil {
		t.Fatal("nested file/parent conflict was accepted")
	}
	if got := env.readFile("/conflict3/p"); string(got) != "pfile" {
		t.Fatalf("parent file content changed: %q", got)
	}
}

func TestArchiveCreateSafetyAndInvalidArgs(t *testing.T) {
	env := newEnv(t, Options{})
	env.writeFile("/src/a.txt", []byte("a"))
	env.symlink("/src/a.txt", "/src/linkfile")
	env.writeFile("/other/a.txt", []byte("other"))
	env.mkdir("/tree/sub")
	env.writeFile("/tree/sub/x.txt", []byte("x"))

	// Explicitly requested symlink source is rejected.
	if er := env.mustErr("filesystem.archive", "create", map[string]any{
		"paths": []string{"/src/linkfile"}, "destination": "/link.tar",
	}); er.Code != errs.PermissionDenied {
		t.Errorf("symlink source code = %s, want PERMISSION_DENIED", er.Code)
	}
	// Filesystem root cannot be archived.
	if er := env.mustErr("filesystem.archive", "create", map[string]any{
		"paths": []string{"/"}, "destination": "/root.tar",
	}); er.Code != errs.InvalidArgument {
		t.Errorf("root source code = %s", er.Code)
	}
	// Destination inside a source directory is rejected.
	if er := env.mustErr("filesystem.archive", "create", map[string]any{
		"paths": []string{"/tree"}, "destination": "/tree/sub/archive.tar",
	}); er.Code != errs.InvalidArgument {
		t.Errorf("destination inside source code = %s", er.Code)
	}
	// Duplicate top-level basenames are rejected.
	if er := env.mustErr("filesystem.archive", "create", map[string]any{
		"paths": []string{"/src/a.txt", "/other/a.txt"}, "destination": "/dup.tar",
	}); er.Code != errs.InvalidArgument {
		t.Errorf("duplicate basename code = %s", er.Code)
	}

	invalidCreates := []map[string]any{
		{"destination": "/x.tar"},
		{"paths": []string{}, "destination": "/x.tar"},
		{"paths": []any{"ok", 5}, "destination": "/x.tar"},
		{"paths": []string{"/src"}, "destination": ""},
		{"paths": []string{"/src"}, "destination": "/x.tar", "format": "rar"},
	}
	for _, args := range invalidCreates {
		if er := env.mustErr("filesystem.archive", "create", args); er.Code != errs.InvalidArgument {
			t.Errorf("create %v code = %s, want INVALID_ARGUMENT", args, er.Code)
		}
	}

	invalidExtracts := []map[string]any{
		{"destination": "/d"},
		{"archive": "/a.tar"},
		{"archive": "/a.tar", "destination": "/d", "format": "rar"},
		{"archive": "/missing.tar", "destination": "/d"},
		{"archive": "/src", "destination": "/d", "format": "tar"},
	}
	for _, args := range invalidExtracts {
		_, er := env.invokeRaw("filesystem.archive", "extract", args, "plugin-a", "user-1")
		if er == nil {
			t.Fatalf("extract %v unexpectedly succeeded", args)
		}
	}

	// Corrupt archive and non-directory destination.
	env.writeFile("/corrupt.tar", []byte("this is not a tar archive"))
	if _, er := env.invokeRaw("filesystem.archive", "extract", map[string]any{
		"archive": "/corrupt.tar", "destination": "/corrupt-out", "format": "tar",
	}, "plugin-a", "user-1"); er == nil {
		t.Fatal("corrupt tar accepted")
	}
	env.writeFile("/destfile", []byte("x"))
	writeTestTar(t, env.hostPath("/ok.tar"), []tarTestEntry{{hdr: tar.Header{Name: "z", Mode: 0o644}, data: []byte("z")}})
	er := env.mustErr("filesystem.archive", "extract", map[string]any{
		"archive": "/ok.tar", "destination": "/destfile",
	})
	if er.Code != errs.Conflict {
		t.Errorf("file destination code = %s, want CONFLICT", er.Code)
	}
	if _, er := env.invokeRaw("filesystem.archive", "bogus", map[string]any{}, "plugin-a", "user-1"); er == nil {
		t.Fatal("unknown archive operation succeeded")
	}
}
