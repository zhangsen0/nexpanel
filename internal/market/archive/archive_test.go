package archive

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

type tarEntry struct {
	name     string
	typeflag byte
	mode     int64
	body     []byte
	linkname string
}

func writeTarFile(t *testing.T, dir, name string, entries []tarEntry, gz bool) string {
	t.Helper()
	var buf bytes.Buffer
	var w *tar.Writer
	var gzw *gzip.Writer
	if gz {
		gzw = gzip.NewWriter(&buf)
		w = tar.NewWriter(gzw)
	} else {
		w = tar.NewWriter(&buf)
	}
	for _, e := range entries {
		mode := e.mode
		if mode == 0 {
			if e.typeflag == tar.TypeDir {
				mode = 0o755
			} else {
				mode = 0o644
			}
		}
		hdr := &tar.Header{
			Name:     e.name,
			Mode:     mode,
			Typeflag: e.typeflag,
			Size:     int64(len(e.body)),
			Linkname: e.linkname,
		}
		if e.typeflag == 0 {
			hdr.Typeflag = tar.TypeReg
		}
		if err := w.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %q: %v", e.name, err)
		}
		if len(e.body) > 0 && hdr.Typeflag == tar.TypeReg {
			if _, err := w.Write(e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if gz {
		if err := gzw.Close(); err != nil {
			t.Fatal(err)
		}
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

type zipEntry struct {
	name string
	body []byte
	mode os.FileMode
	link string
}

func writeZipFile(t *testing.T, dir, name string, entries []zipEntry) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		mode := e.mode
		if mode == 0 {
			mode = 0o644
		}
		if strings.HasSuffix(e.name, "/") {
			mode = os.ModeDir | 0o755
		}
		hdr.SetMode(mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("zip header %q: %v", e.name, err)
		}
		if len(e.body) > 0 && !strings.HasSuffix(e.name, "/") {
			if _, err := w.Write(e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func simpleTar(entries []tarEntry) []tarEntry {
	return entries
}

func TestExtractFormats(t *testing.T) {
	cases := []struct {
		name     string
		fileName string
		gz       bool
	}{
		{"tar", "pkg.tar", false},
		{"tgz", "pkg.tgz", true},
		{"tar.gz", "pkg.tar.gz", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := t.TempDir()
			entries := []tarEntry{
				{name: "pkg/", typeflag: tar.TypeDir},
				{name: "pkg/plugin.json", body: []byte(`{"schema_version":1}`)},
				{name: "pkg/module.nvm", body: []byte("NVM1 module bytes")},
				{name: "pkg/ui/index.html", body: []byte("<html>ok</html>")},
			}
			archivePath := writeTarFile(t, src, tc.fileName, entries, tc.gz)
			dest := filepath.Join(t.TempDir(), "out")
			manifest, err := Extract(archivePath, dest, Options{})
			if err != nil {
				t.Fatalf("extract: %v", err)
			}
			if manifest.Files != 3 {
				t.Fatalf("files = %d, want 3", manifest.Files)
			}
			if manifest.TotalBytes != int64(len(`{"schema_version":1}`)+len("NVM1 module bytes")+len("<html>ok</html>")) {
				t.Fatalf("total bytes = %d", manifest.TotalBytes)
			}
			got, err := os.ReadFile(filepath.Join(dest, "pkg", "ui", "index.html"))
			if err != nil || string(got) != "<html>ok</html>" {
				t.Fatalf("file content = %q err=%v", got, err)
			}
			// Entries are sorted and carry hashes.
			for i := 1; i < len(manifest.Entries); i++ {
				if manifest.Entries[i-1].Path >= manifest.Entries[i].Path {
					t.Fatalf("manifest entries not sorted: %v", manifest.Entries)
				}
			}
			sum := sha256.Sum256([]byte("NVM1 module bytes"))
			found := false
			for _, e := range manifest.Entries {
				if e.Path == "pkg/module.nvm" {
					found = true
					if e.SHA256 != hex.EncodeToString(sum[:]) {
						t.Fatalf("sha256 = %s", e.SHA256)
					}
				}
			}
			if !found {
				t.Fatal("module entry missing from manifest")
			}
			// Permissions never carry executable bits from the archive.
			fi, err := os.Stat(filepath.Join(dest, "pkg", "plugin.json"))
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm() != 0o644 {
				t.Fatalf("extracted mode = %o", fi.Mode().Perm())
			}
		})
	}
}

func TestExtractZip(t *testing.T) {
	src := t.TempDir()
	archivePath := writeZipFile(t, src, "pkg.zip", []zipEntry{
		{name: "pkg/", mode: os.ModeDir | 0o755},
		{name: "pkg/plugin.json", body: []byte(`{"name":"x"}`)},
		{name: "pkg/ui/", mode: os.ModeDir | 0o755},
		{name: "pkg/ui/main.js", body: []byte("console.log('ok')")},
	})
	dest := filepath.Join(t.TempDir(), "out")
	manifest, err := Extract(archivePath, dest, Options{})
	if err != nil {
		t.Fatalf("extract zip: %v", err)
	}
	if manifest.Format != "zip" || manifest.Files != 2 {
		t.Fatalf("manifest = %+v", manifest)
	}
	got, err := os.ReadFile(filepath.Join(dest, "pkg", "ui", "main.js"))
	if err != nil || string(got) != "console.log('ok')" {
		t.Fatalf("content = %q err=%v", got, err)
	}
}

func TestExtractNXPZip(t *testing.T) {
	src := t.TempDir()
	archivePath := writeZipFile(t, src, "plugin-1.2.0.nxp", []zipEntry{
		{name: "plugin.json", body: []byte(`{"schema_version":1}`)},
		{name: "module.nvm", body: []byte("NVM1 module bytes")},
	})
	dest := filepath.Join(t.TempDir(), "out")
	manifest, err := Extract(archivePath, dest, Options{})
	if err != nil {
		t.Fatalf("extract .nxp: %v", err)
	}
	if manifest.Format != "zip" || manifest.Files != 2 {
		t.Fatalf("manifest = %+v", manifest)
	}
	got, err := os.ReadFile(filepath.Join(dest, "module.nvm"))
	if err != nil || string(got) != "NVM1 module bytes" {
		t.Fatalf("content = %q err=%v", got, err)
	}
	// The same safety rules apply to .nxp containers.
	bad := writeZipFile(t, src, "bad.nxp", []zipEntry{{name: "../evil.txt", body: []byte("x")}})
	if _, err := Extract(bad, filepath.Join(t.TempDir(), "out2"), Options{}); err == nil {
		t.Fatal("traversal inside .nxp accepted")
	}
	elf := writeZipFile(t, src, "elf.nxp", []zipEntry{{name: "payload.dat", body: []byte{0x7f, 'E', 'L', 'F', 0, 0, 0, 0}}})
	if _, err := Extract(elf, filepath.Join(t.TempDir(), "out3"), Options{}); err == nil {
		t.Fatal("executable magic inside .nxp accepted")
	}
}

func TestPathTraversalVariants(t *testing.T) {
	names := []string{
		"../evil.txt",
		"pkg/../../evil.txt",
		"/etc/evil.txt",
		"C:/evil.txt",
		"c:\\evil.txt",
		"..\\evil.txt",
		"pkg\\..\\..\\evil.txt",
		"pkg/./evil.txt",
		"//evil.txt",
		"pkg//evil.txt",
		"pkg/CON",
		"pkg/evil.txt.",
		"pkg/evil:stream",
	}
	for _, name := range names {
		t.Run(strings.ReplaceAll(name, "/", "_"), func(t *testing.T) {
			src := t.TempDir()
			archivePath := writeTarFile(t, src, "bad.tar", []tarEntry{{name: name, body: []byte("bad")}}, false)
			destParent := t.TempDir()
			dest := filepath.Join(destParent, "out")
			_, err := Extract(archivePath, dest, Options{})
			if err == nil {
				t.Fatalf("traversal entry %q was accepted", name)
			}
			// Nothing may be written outside dest.
			entries, _ := os.ReadDir(destParent)
			for _, e := range entries {
				if e.Name() != "out" {
					t.Fatalf("file written outside destination: %s", e.Name())
				}
			}
			if _, err := os.Stat(filepath.Join(destParent, "evil.txt")); err == nil {
				t.Fatal("evil.txt escaped destination")
			}
		})
	}
}

func TestZipTraversalAndAbsolute(t *testing.T) {
	for _, name := range []string{"../evil.txt", "/abs.txt", "C:/evil.txt", "a\\..\\evil.txt"} {
		src := t.TempDir()
		archivePath := writeZipFile(t, src, "bad.zip", []zipEntry{{name: name, body: []byte("x")}})
		dest := filepath.Join(t.TempDir(), "out")
		if _, err := Extract(archivePath, dest, Options{}); err == nil {
			t.Fatalf("zip entry %q was accepted", name)
		}
	}
}

func TestDuplicatePaths(t *testing.T) {
	src := t.TempDir()
	archivePath := writeTarFile(t, src, "dup.tar", []tarEntry{
		{name: "pkg/a.txt", body: []byte("one")},
		{name: "pkg/a.txt", body: []byte("two")},
	}, false)
	if _, err := Extract(archivePath, filepath.Join(t.TempDir(), "out"), Options{}); err == nil {
		t.Fatal("duplicate tar path accepted")
	}
	zipPath := writeZipFile(t, src, "dup.zip", []zipEntry{
		{name: "pkg/b.txt", body: []byte("one")},
		{name: "pkg/b.txt", body: []byte("two")},
	})
	if _, err := Extract(zipPath, filepath.Join(t.TempDir(), "out"), Options{}); err == nil {
		t.Fatal("duplicate zip path accepted")
	}
}

func TestLinksAndSpecialFilesRejected(t *testing.T) {
	cases := []tarEntry{
		{name: "pkg/link", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"},
		{name: "pkg/hard", typeflag: tar.TypeLink, linkname: "pkg/a.txt"},
		{name: "pkg/fifo", typeflag: tar.TypeFifo},
		{name: "pkg/dev", typeflag: tar.TypeChar},
		{name: "pkg/block", typeflag: tar.TypeBlock},
	}
	for _, e := range cases {
		t.Run(e.name, func(t *testing.T) {
			src := t.TempDir()
			archivePath := writeTarFile(t, src, "special.tar", []tarEntry{e}, false)
			if _, err := Extract(archivePath, filepath.Join(t.TempDir(), "out"), Options{}); err == nil {
				t.Fatalf("special entry type %d accepted", e.typeflag)
			}
		})
	}
	// Zip symlink via unix mode bits.
	src := t.TempDir()
	zipPath := writeZipFile(t, src, "link.zip", []zipEntry{
		{name: "pkg/link", mode: os.ModeSymlink | 0o777, body: []byte("/etc/passwd")},
	})
	if _, err := Extract(zipPath, filepath.Join(t.TempDir(), "out"), Options{}); err == nil {
		t.Fatal("zip symlink accepted")
	}
}

func TestSetuidRejected(t *testing.T) {
	src := t.TempDir()
	tarPath := writeTarFile(t, src, "suid.tar", []tarEntry{
		{name: "pkg/tool.txt", mode: 0o4755, body: []byte("plain text")},
	}, false)
	if _, err := Extract(tarPath, filepath.Join(t.TempDir(), "out"), Options{}); err == nil {
		t.Fatal("setuid tar entry accepted")
	}
	zipPath := writeZipFile(t, src, "suid.zip", []zipEntry{
		{name: "pkg/tool.txt", mode: os.ModeSetuid | 0o755, body: []byte("plain text")},
	})
	if _, err := Extract(zipPath, filepath.Join(t.TempDir(), "out"), Options{}); err == nil {
		t.Fatal("setuid zip entry accepted")
	}
}

func TestTooManyFiles(t *testing.T) {
	src := t.TempDir()
	var entries []tarEntry
	for i := 0; i < 5; i++ {
		entries = append(entries, tarEntry{name: "pkg/f" + string(rune('a'+i)) + ".txt", body: []byte("x")})
	}
	archivePath := writeTarFile(t, src, "many.tar", entries, false)
	_, err := Extract(archivePath, filepath.Join(t.TempDir(), "out"), Options{MaxFiles: 3})
	if err == nil {
		t.Fatal("too many files accepted")
	}
	var e *errs.Error
	if !errors.As(err, &e) || e.Code != errs.RequestTooLarge {
		t.Fatalf("expected RequestTooLarge, got %v", err)
	}
}

func TestCompressionRatioBombRejected(t *testing.T) {
	src := t.TempDir()
	zeros := make([]byte, 8<<20)
	zipPath := writeZipFile(t, src, "bomb.zip", []zipEntry{{name: "pkg/zeros.bin", body: zeros}})
	_, err := Extract(zipPath, filepath.Join(t.TempDir(), "out"), Options{})
	if err == nil {
		t.Fatal("zip compression bomb accepted")
	}
	tgzPath := writeTarFile(t, src, "bomb.tgz", []tarEntry{{name: "pkg/zeros.bin", body: zeros}}, true)
	_, err = Extract(tgzPath, filepath.Join(t.TempDir(), "out"), Options{})
	if err == nil {
		t.Fatal("tar.gz compression bomb accepted")
	}
	// Ordinary compressible source text must still extract.
	normal := []byte(strings.Repeat("hello world\n", 100))
	okZip := writeZipFile(t, src, "ok.zip", []zipEntry{{name: "pkg/readme.txt", body: normal}})
	if _, err := Extract(okZip, filepath.Join(t.TempDir(), "out"), Options{}); err != nil {
		t.Fatalf("normal zip rejected: %v", err)
	}
}

func TestSizeAndDepthLimits(t *testing.T) {
	src := t.TempDir()
	path := writeTarFile(t, src, "sizes.tar", []tarEntry{
		{name: "pkg/a.txt", body: []byte("0123456789")},       // 10
		{name: "pkg/deep/b.txt", body: []byte("0123456789")},  // 10
		{name: "pkg/deep/deeper/c.txt", body: []byte("0123")}, // 4
	}, false)

	if _, err := Extract(path, filepath.Join(t.TempDir(), "o1"), Options{MaxFileBytes: 5}); err == nil {
		t.Fatal("MaxFileBytes not enforced")
	}
	if _, err := Extract(path, filepath.Join(t.TempDir(), "o2"), Options{MaxExtractedBytes: 15}); err == nil {
		t.Fatal("MaxExtractedBytes not enforced")
	}
	if _, err := Extract(path, filepath.Join(t.TempDir(), "o3"), Options{MaxDepth: 2}); err == nil {
		t.Fatal("MaxDepth not enforced")
	}
	if _, err := Extract(path, filepath.Join(t.TempDir(), "o4"), Options{MaxArchiveBytes: 10}); err == nil {
		t.Fatal("MaxArchiveBytes not enforced")
	}
}

func TestExecutableExtensionsRejected(t *testing.T) {
	exts := []string{".so", ".dll", ".dylib", ".exe", ".sh", ".bash", ".ps1", ".bat", ".cmd", ".com", ".msi", ".SH"}
	for _, ext := range exts {
		t.Run(ext, func(t *testing.T) {
			src := t.TempDir()
			path := writeTarFile(t, src, "ext.tar", []tarEntry{{name: "pkg/payload" + ext, body: []byte("plain")}}, false)
			if _, err := Extract(path, filepath.Join(t.TempDir(), "out"), Options{}); err == nil {
				t.Fatalf("extension %s accepted", ext)
			}
		})
	}
}

func TestExecutableMagicRejected(t *testing.T) {
	magics := map[string][]byte{
		"elf":     {0x7f, 'E', 'L', 'F', 2, 1, 1, 0},
		"pe":      {'M', 'Z', 0x90, 0x00, 0x03, 0x00},
		"macho32": {0xfe, 0xed, 0xfa, 0xce, 0, 0, 0, 0},
		"macho64": {0xfe, 0xed, 0xfa, 0xcf, 0, 0, 0, 0},
		"machoLE": {0xcf, 0xfa, 0xed, 0xfe, 0, 0, 0, 0},
		"fat":     {0xca, 0xfe, 0xba, 0xbe, 0, 0, 0, 0},
	}
	for name, content := range magics {
		t.Run(name, func(t *testing.T) {
			src := t.TempDir()
			path := writeTarFile(t, src, "magic.tar", []tarEntry{{name: "pkg/data.bin", body: content}}, false)
			_, err := Extract(path, filepath.Join(t.TempDir(), "out"), Options{})
			if err == nil {
				t.Fatalf("%s magic accepted", name)
			}
			// Same content through zip.
			zipPath := writeZipFile(t, src, "magic.zip", []zipEntry{{name: "pkg/data.bin", body: content}})
			if _, err := Extract(zipPath, filepath.Join(t.TempDir(), "out2"), Options{}); err == nil {
				t.Fatalf("zip %s magic accepted", name)
			}
		})
	}
	// Text starting with those bytes as normal text must still work.
	src := t.TempDir()
	path := writeTarFile(t, src, "text.tar", []tarEntry{{name: "pkg/note.txt", body: []byte("MZ is not magic here")}}, false)
	// "MZ" at the start is PE magic regardless of extension and is rejected.
	if _, err := Extract(path, filepath.Join(t.TempDir(), "out"), Options{}); err == nil {
		t.Fatal("MZ prefix should be rejected")
	}
	ok := writeTarFile(t, src, "ok.tar", []tarEntry{{name: "pkg/note.txt", body: []byte("hello ELF text")}}, false)
	if _, err := Extract(ok, filepath.Join(t.TempDir(), "out"), Options{}); err != nil {
		t.Fatalf("normal text rejected: %v", err)
	}
}

func TestUnsupportedAndCorruptArchives(t *testing.T) {
	src := t.TempDir()
	rar := filepath.Join(src, "pkg.rar")
	if err := os.WriteFile(rar, []byte("Rar!"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Extract(rar, filepath.Join(t.TempDir(), "out"), Options{}); err == nil {
		t.Fatal("unsupported extension accepted")
	}
	badZip := filepath.Join(src, "bad.zip")
	if err := os.WriteFile(badZip, []byte("not a zip"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Extract(badZip, filepath.Join(t.TempDir(), "out"), Options{}); err == nil {
		t.Fatal("corrupt zip accepted")
	}
	badGz := filepath.Join(src, "bad.tgz")
	if err := os.WriteFile(badGz, []byte("not gzip"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Extract(badGz, filepath.Join(t.TempDir(), "out"), Options{}); err == nil {
		t.Fatal("corrupt gzip accepted")
	}
}

func TestCleanupOnFailure(t *testing.T) {
	src := t.TempDir()
	path := writeTarFile(t, src, "cleanup.tar", []tarEntry{
		{name: "pkg/good.txt", body: []byte("good")},
		{name: "pkg/evil.sh", body: []byte("echo bad")},
	}, false)
	dest := filepath.Join(t.TempDir(), "out")
	if _, err := Extract(path, dest, Options{}); err == nil {
		t.Fatal("expected failure")
	}
	if _, err := os.Stat(filepath.Join(dest, "pkg", "good.txt")); err == nil {
		t.Fatal("previously extracted file was not cleaned up")
	}
	if _, err := os.Stat(filepath.Join(dest, "pkg")); err == nil {
		t.Fatal("created directory was not cleaned up")
	}
}

func TestMaxFilesDefaultAllowsMany(t *testing.T) {
	src := t.TempDir()
	var entries []tarEntry
	for i := 0; i < 50; i++ {
		entries = append(entries, tarEntry{name: "pkg/f" + string(rune('A'+i%26)) + string(rune('0'+i/26)) + ".txt", body: []byte("x")})
	}
	path := writeTarFile(t, src, "many.tar", entries, false)
	dest := filepath.Join(t.TempDir(), "out")
	manifest, err := Extract(path, dest, Options{MaxFiles: 60})
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Files != 50 {
		t.Fatalf("files = %d", manifest.Files)
	}
}
