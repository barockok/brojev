package browser

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	cbrowser "github.com/chromedp/cdproto/browser"
	cdproto "github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/cdp/jsonv2"

	"github.com/barockok/brojev/internal/cdp"
)

type Download struct {
	GUID     string    `json:"guid"`
	URL      string    `json:"url"`
	Name     string    `json:"name"`
	Path     string    `json:"path,omitempty"`
	State    string    `json:"state"` // inProgress, completed, canceled
	Received int64     `json:"receivedBytes"`
	Total    int64     `json:"totalBytes"`
	Started  time.Time `json:"started"`
}

type downloads struct {
	dir string
	// perTab is set when Chrome refused Browser.setDownloadBehavior: each
	// attached tab then gets Page.setDownloadBehavior and its own events
	// (see EnableDownloads).
	perTab bool
	mu     sync.Mutex
	list   []*Download
}

// setBrowserDownloads is Browser.setDownloadBehavior; a variable so a test
// can make Chrome refuse it.
var setBrowserDownloads = func(ctx context.Context, s *cdp.Session, p cbrowser.SetDownloadBehaviorParams) error {
	_, err := cdproto.Call(ctx, s, cbrowser.SetDownloadBehavior, p)
	return err
}

// noDefaultContext says whether Browser.setDownloadBehavior failed because
// Chrome has no default browser context. Chrome resolves a call without a
// browserContextId to the last used profile, but only if that profile is
// loaded (ProfileManager::GetLastUsedProfileIfLoaded); when it is not, the
// call fails with "Browser context management is not supported." (-32000)
// even though tabs of a loaded profile are open. Passing the tabs'
// browserContextId does not help: Chrome only matches it against that same
// last used profile and contexts made by Target.createBrowserContext.
func noDefaultContext(err error) bool {
	var ce *cdp.Error
	return errors.As(err, &ce) && strings.Contains(ce.Message, "Browser context management is not supported")
}

// EnableDownloads saves downloads into dir under their suggested names
// instead of showing Chrome's Save As UI (which CDP cannot drive).
//
// When Chrome has no default browser context (see noDefaultContext) it
// falls back to the deprecated but working Page.setDownloadBehavior on each
// tab brojev attaches: Chrome applies it to that tab's own profile, and the
// tab's session then gets Page.downloadWillBegin and Page.downloadProgress
// (Browser.* events are only sent after a successful
// Browser.setDownloadBehavior). Downloads started in tabs brojev never
// attached are then saved to dir too but not listed.
func (b *Browser) EnableDownloads(ctx context.Context, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	yes := true
	d := &downloads{dir: dir}
	if err := setBrowserDownloads(ctx, b.conn.Browser(), cbrowser.SetDownloadBehaviorParams{
		Behavior: cbrowser.SetDownloadBehaviorBehaviorAllowAndName, DownloadPath: dir, EventsEnabled: &yes,
	}); err != nil {
		if !noDefaultContext(err) {
			return err
		}
		d.perTab = true
	}
	b.mu.Lock()
	b.dl = d
	var tabs []*Tab
	for _, t := range b.tabs {
		tabs = append(tabs, t)
	}
	b.mu.Unlock()
	if d.perTab {
		for _, t := range tabs {
			b.watchTab(ctx, t)
		}
		return nil
	}
	d.listen(b.conn.Browser(), "Browser")
	return nil
}

// listen records the download events of domain ("Browser" or "Page") on
// session s until stop is called (or the connection ends).
func (d *downloads) listen(s *cdp.Session, domain string) (stop func()) {
	begin, stopBegin := s.Subscribe(domain + ".downloadWillBegin")
	progress, stopProgress := s.Subscribe(domain + ".downloadProgress")
	go func() {
		// Page.downloadWillBegin has the same fields as the Browser event.
		for v := range begin {
			var ev cbrowser.EventDownloadWillBegin
			if jsonv2.Unmarshal(v, &ev) != nil {
				continue
			}
			d.mu.Lock()
			d.list = append(d.list, &Download{GUID: ev.GUID, URL: ev.URL, Name: ev.SuggestedFilename, State: "inProgress", Started: time.Now()})
			d.mu.Unlock()
		}
	}()
	go func() {
		for v := range progress {
			var ev cbrowser.EventDownloadProgress
			if jsonv2.Unmarshal(v, &ev) != nil {
				continue
			}
			d.update(ev)
		}
	}()
	return func() { stopBegin(); stopProgress() }
}

// watchTab sets up downloads on one tab in per-tab mode. A failure is
// ignored: the tab still works, its downloads are just not saved to dir.
func (b *Browser) watchTab(ctx context.Context, t *Tab) {
	b.mu.Lock()
	d := b.dl
	if d == nil || !d.perTab || t.unwatch != nil {
		b.mu.Unlock()
		return
	}
	t.unwatch = d.listen(t.Session, "Page")
	b.mu.Unlock()
	// "allow" saves under the suggested name (allowAndName is
	// Browser-only), so update finds the file by its name.
	// The command is gone from cdproto's generated API, not from Chrome.
	_ = t.Session.Call(ctx, "Page.setDownloadBehavior", map[string]string{"behavior": "allow", "downloadPath": d.dir}, nil)
}

// unwatchLocked stops t's download events; b.mu must be held.
func (t *Tab) unwatchLocked() {
	if t.unwatch != nil {
		t.unwatch()
		t.unwatch = nil
	}
}

func (d *downloads) update(ev cbrowser.EventDownloadProgress) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, x := range d.list {
		if x.GUID != ev.GUID {
			continue
		}
		x.Received, x.Total, x.State = int64(ev.ReceivedBytes), int64(ev.TotalBytes), string(ev.State)
		if ev.State == cbrowser.DownloadProgressStateCompleted && x.Path == "" && d.perTab {
			// Page.setDownloadBehavior "allow" saved it under its
			// suggested name; Chrome adds " (1)" on a clash, which this
			// cannot see, so the path is only set when the name exists.
			if p := filepath.Join(d.dir, safeName(x.Name)); fileExists(p) {
				x.Path = p
			}
			continue
		}
		if ev.State == cbrowser.DownloadProgressStateCompleted && x.Path == "" {
			// allowAndName saves as <guid>; give it its real name.
			src := filepath.Join(d.dir, ev.GUID)
			dst := uniquePath(filepath.Join(d.dir, safeName(x.Name)))
			if err := os.Rename(src, dst); err == nil {
				x.Path = dst
			} else {
				x.Path = src
			}
		}
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func safeName(s string) string {
	s = filepath.Base(strings.ReplaceAll(s, "\\", "/"))
	if s == "" || s == "." || s == "/" {
		s = "download"
	}
	return s
}

func uniquePath(p string) string {
	if _, err := os.Stat(p); os.IsNotExist(err) {
		return p
	}
	ext := filepath.Ext(p)
	base := strings.TrimSuffix(p, ext)
	for i := 1; ; i++ {
		c := fmt.Sprintf("%s (%d)%s", base, i, ext)
		if _, err := os.Stat(c); os.IsNotExist(err) {
			return c
		}
	}
}

// Downloads lists downloads since the daemon connected, newest last. It is
// never nil, so the downloads tool answers [] rather than null.
func (b *Browser) Downloads() []Download {
	b.mu.Lock()
	d := b.dl
	b.mu.Unlock()
	if d == nil {
		return []Download{}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]Download, len(d.list))
	for i, x := range d.list {
		out[i] = *x
	}
	return out
}
