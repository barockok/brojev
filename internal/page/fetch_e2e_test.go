package page

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/target"

	"github.com/barockok/brojev/internal/fetched"
)

// cookieSite sets a cookie on its page and serves /file only to a request
// carrying it, so a fetch that succeeds proves it used the page's cookies.
func cookieSite(t *testing.T, body []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			http.SetCookie(w, &http.Cookie{Name: "tok", Value: "s3cret", Path: "/"})
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<title>home</title><p>logged in</p>"))
		case "/file":
			if c, err := r.Cookie("tok"); err != nil || c.Value != "s3cret" {
				http.Error(w, "no cookie", http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/pdf")
			w.Write(body)
		default:
			http.Error(w, "nope", http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func openURL(t *testing.T, url string) (*Page, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	info, err := shared.b.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	tab, err := shared.b.Attach(ctx, target.ID(info.TargetID))
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(ctx, tab.ID, tab.Session)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		p.Close()
		shared.b.CloseTab(context.Background(), tab.ID)
	})
	text(t, p, ctx, "logged in")
	return p, ctx
}

func bigBody() []byte {
	b := make([]byte, 3<<20+12345) // not a multiple of any chunk size
	for i := range b {
		b[i] = byte(i*7 + i/4096)
	}
	return b
}

func checkSaved(t *testing.T, r *FetchResult, want []byte, via, creds string) {
	t.Helper()
	sum := sha256.Sum256(want)
	if r.Via != via || r.Credentials != creds || r.Status != 200 || r.MIME != "application/pdf" || r.Size != int64(len(want)) || r.SHA256 != hex.EncodeToString(sum[:]) || filepath.Ext(r.Path) != ".pdf" {
		t.Fatalf("result %+v", r)
	}
	got, err := os.ReadFile(r.Path)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("file differs (%d bytes, %v)", len(got), err)
	}
	if st, _ := os.Stat(r.Path); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
}

func TestFetchUsesPageCookies(t *testing.T) {
	body := bigBody()
	site := cookieSite(t, body)
	p, ctx := openURL(t, site.URL+"/")
	dir := t.TempDir()

	r, err := p.Fetch(ctx, site.URL+"/file", FetchOptions{Dir: dir, MaxBytes: 10 << 20})
	if err != nil {
		t.Fatal(err)
	}
	checkSaved(t, r, body, "network", "include")

	// The in-page path, used when Chrome refuses loadNetworkResource.
	r, err = p.fetchPage(ctx, site.URL+"/file", "include", FetchOptions{Dir: dir, MaxBytes: 10 << 20})
	if err != nil {
		t.Fatal(err)
	}
	checkSaved(t, r, body, "page", "include")

	// An HTTP error is a result with its status, not a failure.
	pageInclude := func(ctx context.Context, url string, o FetchOptions) (*FetchResult, error) {
		return p.fetchPage(ctx, url, "include", o)
	}
	for _, f := range []func(context.Context, string, FetchOptions) (*FetchResult, error){p.Fetch, pageInclude} {
		r, err = f(ctx, site.URL+"/missing", FetchOptions{Dir: dir, MaxBytes: 1 << 20})
		if err != nil || r.Status != 404 {
			t.Fatalf("404: %+v %v", r, err)
		}
	}

	// Over the limit: an error, and nothing is left in the dir.
	capDir := t.TempDir()
	for _, f := range []func(context.Context, string, FetchOptions) (*FetchResult, error){p.Fetch, pageInclude} {
		_, err = f(ctx, site.URL+"/file", FetchOptions{Dir: capDir, MaxBytes: 1 << 20})
		if !errors.Is(err, fetched.ErrTooLarge) {
			t.Fatalf("cap: %v", err)
		}
	}
	if ents, _ := os.ReadDir(capDir); len(ents) != 0 {
		t.Fatalf("leftovers after cap: %v", ents)
	}
	// The page keeps no reader once a fetch is over.
	fs, err := p.frames(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var left int
	if err := p.eval(ctx, fs[0], "globalThis.__brojevFetch ? globalThis.__brojevFetch.size : -1", &left); err != nil || left != 0 {
		t.Fatalf("page readers left: %d %v", left, err)
	}

	if _, err := p.Fetch(ctx, "file:///etc/passwd", FetchOptions{Dir: dir, MaxBytes: 1 << 20}); err == nil {
		t.Fatal("file URL accepted")
	}
}

// cdn serves a file the way the Instagram video CDN (*.fbcdn.net) did in
// the field: "Access-Control-Allow-Origin: *", which a credentialed CORS
// request may not use, and a Cross-Origin-Resource-Policy that makes Chrome
// block the no-cors load of Network.loadNetworkResource with
// net::ERR_BLOCKED_BY_RESPONSE. /nocors leaves out the ACAO header, so no
// way of fetching it from another site works.
func cdn(t *testing.T, body []byte) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/nocors" {
			w.Header().Set("Access-Control-Allow-Origin", "*")
		}
		w.Header().Set("Cross-Origin-Resource-Policy", "same-site")
		w.Header().Set("Content-Type", "application/pdf")
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	// The page is on 127.0.0.1; localhost is another site to Chrome.
	return strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
}

func TestFetchCrossSiteCDN(t *testing.T) {
	body := bigBody()
	cdnURL := cdn(t, body)
	site := cookieSite(t, nil)
	p, ctx := openURL(t, site.URL+"/")
	dir := t.TempDir()

	// Both network attempts are blocked by CORP and the credentialed page
	// fetch by CORS; the page fetch without cross-site cookies succeeds.
	r, err := p.Fetch(ctx, cdnURL+"/v.pdf", FetchOptions{Dir: dir, MaxBytes: 10 << 20})
	if err != nil {
		t.Fatal(err)
	}
	checkSaved(t, r, body, "page", "same-origin")

	// When nothing works the error names every attempt and why it failed.
	_, err = p.Fetch(ctx, cdnURL+"/nocors", FetchOptions{Dir: dir, MaxBytes: 10 << 20})
	if err == nil {
		t.Fatal("nocors fetched")
	}
	msg := err.Error()
	for _, want := range []string{"network/include: ", "ERR_BLOCKED_BY_RESPONSE", "network/omit: ", "page/include: ", "page/same-origin: ", "Failed to fetch"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error lacks %q: %s", want, msg)
		}
	}
	if strings.Contains(msg, "\n") {
		t.Errorf("error spans lines: %q", msg)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Fatalf("dir holds %d files, want the one success", len(ents))
	}
}
