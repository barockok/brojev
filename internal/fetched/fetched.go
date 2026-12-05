// Package fetched holds the parts of the fetch tool that need no browser:
// which URLs it accepts, where and how a response is saved, and the size
// limit. The download itself is in package page.
package fetched

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"mime"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// MaxEnv overrides DefaultMax, in bytes.
const MaxEnv = "BROJEV_FETCH_MAX_BYTES"

// DefaultMax bounds one fetch. The file lands on the user's disk and the
// network path also holds the whole body in Chrome's memory, so there is a
// limit even though nothing goes through the model's context.
const DefaultMax int64 = 500 << 20

// MaxBytes is the limit in force: MaxEnv when it is a positive integer,
// else DefaultMax.
func MaxBytes() int64 {
	if n, err := strconv.ParseInt(strings.TrimSpace(os.Getenv(MaxEnv)), 10, 64); err == nil && n > 0 {
		return n
	}
	return DefaultMax
}

// CheckURL accepts only absolute http and https URLs. Other schemes either
// read local state (file:, chrome:), run code (javascript:) or name data
// the page already has (data:, blob:), none of which is a download.
func CheckURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("fetch: url must be an absolute http or https URL, not %q", raw)
	}
	return nil
}

// common maps the MIME types whose mime.ExtensionsByType answer is not the
// usual one (image/jpeg gives .jfif first) or is missing on some systems.
var common = map[string]string{
	"application/pdf": ".pdf", "application/json": ".json", "application/zip": ".zip",
	"application/gzip": ".gz", "application/xml": ".xml", "text/xml": ".xml",
	"text/plain": ".txt", "text/html": ".html", "text/csv": ".csv", "text/css": ".css",
	"text/javascript": ".js", "application/javascript": ".js",
	"image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif", "image/webp": ".webp", "image/svg+xml": ".svg",
	"audio/mpeg": ".mp3", "video/mp4": ".mp4", "video/webm": ".webm",
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":       ".xlsx",
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document": ".docx",
	"application/vnd.ms-excel": ".xls", "application/msword": ".doc",
}

var plainExt = regexp.MustCompile(`^\.[a-z0-9]{1,8}$`)

// Ext guesses a file extension: the URL path's own extension when it looks
// like one (a server often labels any download application/octet-stream),
// else one from the MIME type, else .bin.
func Ext(mimeType, rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil {
		if e := strings.ToLower(path.Ext(u.Path)); plainExt.MatchString(e) {
			return e
		}
	}
	mt, _, _ := mime.ParseMediaType(mimeType)
	if e, ok := common[mt]; ok {
		return e
	}
	if mt != "" && mt != "application/octet-stream" {
		if es, _ := mime.ExtensionsByType(mt); len(es) > 0 && plainExt.MatchString(es[0]) {
			return es[0]
		}
	}
	return ".bin"
}

// File is a response being written to dir. It counts and hashes as it
// writes, and only gets its final name on Save, so a failed or oversized
// fetch never leaves a file that looks complete.
type File struct {
	dir  string
	f    *os.File
	h    hash.Hash
	n    int64
	max  int64
	done bool
}

// Create starts a file in dir (made 0700 if missing) for at most max bytes.
func Create(dir string, max int64) (*File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, ".part-*") // CreateTemp makes it 0600
	if err != nil {
		return nil, err
	}
	return &File{dir: dir, f: f, h: sha256.New(), max: max}, nil
}

// ErrTooLarge is returned by Write when the response passes the limit.
var ErrTooLarge = errors.New("fetch: response too large")

// TooLarge is the error for a response over max bytes, also used when the
// server announces a larger Content-Length before any byte is read.
func TooLarge(max int64) error {
	return fmt.Errorf("%w: it is larger than %d bytes, the limit (raise it with %s); nothing was saved", ErrTooLarge, max, MaxEnv)
}

// Write appends b, refusing to pass the limit.
func (f *File) Write(b []byte) error {
	if f.n+int64(len(b)) > f.max {
		return TooLarge(f.max)
	}
	if _, err := f.f.Write(b); err != nil {
		return err
	}
	f.h.Write(b)
	f.n += int64(len(b))
	return nil
}

func (f *File) Size() int64    { return f.n }
func (f *File) SHA256() string { return hex.EncodeToString(f.h.Sum(nil)) }

// Save closes the file and names it <random id><ext>, returning its path.
func (f *File) Save(ext string) (string, error) {
	if err := f.f.Close(); err != nil {
		f.Discard()
		return "", err
	}
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		f.Discard()
		return "", err
	}
	final := filepath.Join(f.dir, hex.EncodeToString(id[:])+ext)
	if err := os.Rename(f.f.Name(), final); err != nil {
		f.Discard()
		return "", err
	}
	f.done = true
	return final, nil
}

// Discard drops an unsaved file. It is safe to call after Save.
func (f *File) Discard() {
	if f.done {
		return
	}
	f.done = true
	f.f.Close()
	os.Remove(f.f.Name())
}
