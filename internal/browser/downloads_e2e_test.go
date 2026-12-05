package browser

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cbrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/target"

	"github.com/barockok/brojev/internal/cdp"
	"github.com/barockok/brojev/internal/chrome"
)

// launch starts a headless Chrome on a temp profile and closes it when the
// test ends.
func launch(t *testing.T) (*Browser, context.Context) {
	t.Helper()
	if os.Getenv("BROJEV_E2E") != "1" {
		t.Skip("set BROJEV_E2E=1")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	dir := t.TempDir()
	ep, _, err := chrome.Ensure(ctx, chrome.Options{Profile: filepath.Join(dir, "profile"), Headless: os.Getenv("BROJEV_HEADED") != "1", Log: filepath.Join(dir, "chrome.log")})
	if err != nil {
		t.Fatal(err)
	}
	b, err := Connect(ctx, ep)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		b.Conn().Browser().Call(context.Background(), "Browser.close", nil, nil)
		b.Close()
		time.Sleep(300 * time.Millisecond) // let Chrome release the profile before TempDir removal
	})
	return b, ctx
}

var fileBody = []byte("%PDF-1.4 brojev download test\n")

// sites serves a page on 127.0.0.1 with two <a download> links: one to a
// file on the same origin and one to a file on localhost, another site.
func sites(t *testing.T) (page string) {
	t.Helper()
	file := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		w.Write(fileBody)
	}
	other := httptest.NewServer(http.HandlerFunc(file))
	t.Cleanup(other.Close)
	cross := strings.Replace(other.URL, "127.0.0.1", "localhost", 1) + "/cross.pdf"
	home := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/same.pdf" {
			file(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>dl</title><a id=same href="/same.pdf" download="same.pdf">same</a> <a id=cross href="` + cross + `" download="cross.pdf">cross</a>`))
	}))
	t.Cleanup(home.Close)
	return home.URL + "/"
}

func waitDownload(t *testing.T, b *Browser, name string) Download {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, d := range b.Downloads() {
			if d.Name == name && d.State == "completed" && d.Path != "" {
				return d
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("no completed %s: %+v", name, b.Downloads())
	return Download{}
}

func checkFile(t *testing.T, d Download, dir string) {
	t.Helper()
	if filepath.Dir(d.Path) != dir || filepath.Base(d.Path) != d.Name {
		t.Fatalf("saved at %s", d.Path)
	}
	if got, err := os.ReadFile(d.Path); err != nil || !bytes.Equal(got, fileBody) {
		t.Fatalf("file %q %v", got, err)
	}
}

func click(t *testing.T, ctx context.Context, tab *Tab, id string) {
	t.Helper()
	if err := tab.Eval(ctx, `document.getElementById("`+id+`").click()`, nil); err != nil {
		t.Fatal(err)
	}
}

// Chrome ignores the download attribute on a link to another origin: the
// link navigates (a PDF opens in the viewer, a video plays) and no download
// begins, so the downloads list stays empty. Same-origin links download.
func TestDownloadAttributeCrossOrigin(t *testing.T) {
	b, ctx := launch(t)
	dir := t.TempDir()
	if err := b.EnableDownloads(ctx, dir); err != nil {
		t.Fatal(err)
	}
	info, err := b.Open(ctx, sites(t))
	if err != nil {
		t.Fatal(err)
	}
	tab, _ := b.Attach(ctx, target.ID(info.TargetID))

	click(t, ctx, tab, "cross")
	time.Sleep(2 * time.Second)
	if got := b.Downloads(); len(got) != 0 {
		t.Fatalf("cross-origin link downloaded: %+v", got)
	}
	if now, err := tab.Info(ctx); err != nil || !strings.HasSuffix(now.URL, "/cross.pdf") {
		t.Fatalf("cross-origin link did not navigate: %+v %v", now, err)
	}

	if _, err := tab.Navigate(ctx, info.URL); err != nil {
		t.Fatal(err)
	}
	click(t, ctx, tab, "same")
	checkFile(t, waitDownload(t, b, "same.pdf"), dir)
}

// When Chrome has no default browser context to apply
// Browser.setDownloadBehavior to, downloads are set up per tab instead and
// still recorded.
func TestDownloadsPerTabFallback(t *testing.T) {
	b, ctx := launch(t)
	orig := setBrowserDownloads
	t.Cleanup(func() { setBrowserDownloads = orig })
	setBrowserDownloads = func(context.Context, *cdp.Session, cbrowser.SetDownloadBehaviorParams) error {
		return &cdp.Error{Method: "Browser.setDownloadBehavior", Code: -32000, Message: "Browser context management is not supported."}
	}
	dir := t.TempDir()
	if err := b.EnableDownloads(ctx, dir); err != nil {
		t.Fatal(err)
	}
	info, err := b.Open(ctx, sites(t))
	if err != nil {
		t.Fatal(err)
	}
	tab, _ := b.Attach(ctx, target.ID(info.TargetID))
	click(t, ctx, tab, "same")
	checkFile(t, waitDownload(t, b, "same.pdf"), dir)

	// Closing the tab stops watching it.
	if err := b.CloseTab(ctx, tab.ID); err != nil {
		t.Fatal(err)
	}
	if tab.unwatch != nil {
		t.Fatal("tab still watched after close")
	}
}
