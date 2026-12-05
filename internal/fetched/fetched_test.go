package fetched

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestCheckURL(t *testing.T) {
	for _, ok := range []string{"http://x.test/a", "https://x.test:8443/a?b=c", "HTTPS://X.test/"} {
		if err := CheckURL(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "file:///etc/passwd", "javascript:alert(1)", "data:text/plain,hi", "ftp://x.test/a", "chrome://version", "blob:https://x.test/1", "http:///nohost", "x.test/a"} {
		if err := CheckURL(bad); err == nil || !strings.Contains(err.Error(), "http") {
			t.Errorf("%q accepted: %v", bad, err)
		}
	}
}

func TestExt(t *testing.T) {
	cases := []struct{ mime, url, want string }{
		{"application/pdf", "https://x.test/download?id=3", ".pdf"},
		{"application/octet-stream", "https://x.test/files/Report.XLSX", ".xlsx"},
		{"text/csv; charset=utf-8", "https://x.test/export", ".csv"},
		{"image/jpeg", "https://x.test/img", ".jpg"},
		{"text/html", "https://x.test/", ".html"},
		{"application/json", "https://x.test/api/v1/items", ".json"},
		{"", "https://x.test/archive.tar.gz", ".gz"},
		{"", "https://x.test/noext", ".bin"},
		{"weird/thing", "https://x.test/a.toolongextension", ".bin"},
		{"", "https://x.test/a.p$f", ".bin"},
	}
	for _, c := range cases {
		if got := Ext(c.mime, c.url); got != c.want {
			t.Errorf("Ext(%q, %q) = %q, want %q", c.mime, c.url, got, c.want)
		}
	}
}

func TestFileSavesWithHash(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fetched")
	f, err := Create(dir, 11) // exactly the size: allowed
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"hello ", "world"} {
		if err := f.Write([]byte(p)); err != nil {
			t.Fatal(err)
		}
	}
	path, err := f.Save(".txt")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{16}\.txt$`).MatchString(filepath.Base(path)) || filepath.Dir(path) != dir {
		t.Fatalf("path %s", path)
	}
	sum := sha256.Sum256([]byte("hello world"))
	if f.Size() != 11 || f.SHA256() != hex.EncodeToString(sum[:]) {
		t.Fatalf("size %d sha %s", f.Size(), f.SHA256())
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v", st.Mode())
	}
	if st, _ := os.Stat(dir); st.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", st.Mode())
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Fatalf("leftovers: %v", ents)
	}
}

func TestFileCapLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	f, err := Create(dir, 4)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Write([]byte("abcd")); err != nil {
		t.Fatal(err)
	}
	err = f.Write([]byte("e"))
	if err == nil || !strings.Contains(err.Error(), "larger than 4 bytes") {
		t.Fatalf("cap: %v", err)
	}
	f.Discard()
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("leftovers: %v", ents)
	}
}

func TestMaxBytes(t *testing.T) {
	t.Setenv(MaxEnv, "")
	if MaxBytes() != DefaultMax {
		t.Fatal(MaxBytes())
	}
	t.Setenv(MaxEnv, "1234")
	if MaxBytes() != 1234 {
		t.Fatal(MaxBytes())
	}
	t.Setenv(MaxEnv, "-5")
	if MaxBytes() != DefaultMax {
		t.Fatal(MaxBytes())
	}
}
