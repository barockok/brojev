package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chromedp/cdproto/target"

	"github.com/barockok/brojev/internal/agent"
	"github.com/barockok/brojev/internal/browser"
	"github.com/barockok/brojev/internal/fetched"
	"github.com/barockok/brojev/internal/jev"
	"github.com/barockok/brojev/internal/llm"
	"github.com/barockok/brojev/internal/page"
	"github.com/barockok/brojev/internal/recaptcha"
	"github.com/barockok/brojev/internal/turnstile"
)

// Params is the union of all tool parameters; each tool reads what it needs.
type Params struct {
	URL         string   `json:"url,omitempty"`
	Ref         string   `json:"ref,omitempty"`
	X           *float64 `json:"x,omitempty"`
	Y           *float64 `json:"y,omitempty"`
	X2          *float64 `json:"x2,omitempty"`
	Y2          *float64 `json:"y2,omitempty"`
	From        string   `json:"from,omitempty"`
	To          string   `json:"to,omitempty"`
	DX          float64  `json:"dx,omitempty"`
	DY          float64  `json:"dy,omitempty"`
	Text        string   `json:"text,omitempty"`
	Values      []string `json:"values,omitempty"`
	Files       []string `json:"files,omitempty"`
	Combo       string   `json:"combo,omitempty"`
	Button      string   `json:"button,omitempty"`
	Count       int      `json:"count,omitempty"`
	Modifiers   []string `json:"modifiers,omitempty"`
	Append      bool     `json:"append,omitempty"`
	Submit      bool     `json:"submit,omitempty"`
	Full        bool     `json:"full,omitempty"`
	Gone        bool     `json:"gone,omitempty"`
	Accept      *bool    `json:"accept,omitempty"`
	TimeoutMS   int      `json:"timeoutMs,omitempty"`
	MS          *int     `json:"ms,omitempty"`   // wait: pause this long instead of waiting for text
	Time        *int     `json:"time,omitempty"` // wait: alias of ms (agents write {"time":4000})
	TargetID    string   `json:"targetId,omitempty"`
	JS          string   `json:"js,omitempty"`
	Snapshot    bool     `json:"snapshot,omitempty"` // attach a fresh snapshot to action results
	MaxElements int      `json:"maxElements,omitempty"`
	Device      string   `json:"device,omitempty"`
	Permissions []string `json:"permissions,omitempty"`
	Path        string   `json:"path,omitempty"`
	MaxText     int      `json:"maxText,omitempty"`
	Shared      bool     `json:"shared,omitempty"` // tab_switch/tab_close: allow a tab of another session
}

type TabInfo struct {
	TargetID string `json:"targetId"`
	URL      string `json:"url"`
	Title    string `json:"title"`
	Current  bool   `json:"current,omitempty"`
}

// ActionReply is what every page action returns.
type ActionReply struct {
	*page.Result
	NewTabs   []TabInfo         `json:"newTabs,omitempty"`
	Snapshot  string            `json:"snapshot,omitempty"`
	Turnstile *turnstile.Status `json:"turnstile,omitempty"`
	Recaptcha *recaptcha.Status `json:"recaptcha,omitempty"`
}

var pageTools = map[string]bool{
	"navigate": true, "snapshot": true, "click": true, "hover": true, "type": true, "select": true,
	"key": true, "keytype": true, "scroll": true, "drag": true, "upload": true, "dialog": true,
	"screenshot": true, "eval": true, "wait": true, "back": true, "forward": true, "reload": true,
	"tab_new": true, "tab_switch": true, "tab_close": true, "tabs": true, "downloads": true,
	"emulate": true, "grant": true, "state_save": true, "state_load": true, "fetch": true,
}

// current returns the page sess is driving, giving it a tab if needed, with
// the pointer overlay set as the profile asks.
func (s *Server) current(ctx context.Context, b *browser.Browser, sess *session) (*page.Page, error) {
	p, err := s.currentTab(ctx, b, sess)
	if err == nil {
		s.applyCursor(ctx, sess, p)
	}
	return p, err
}

func (s *Server) currentTab(ctx context.Context, b *browser.Browser, sess *session) (*page.Page, error) {
	s.mu.Lock()
	cur := sess.cur
	p := sess.ln.pages[cur]
	s.mu.Unlock()
	attached := s.keepTabs(sess.ln)
	pages, err := s.sessionPages(ctx, b, sess)
	if err != nil {
		return nil, err
	}
	alive := false
	for _, t := range pages {
		if t.TargetID == cur {
			alive = true
		}
	}
	if p != nil && alive {
		return p, nil
	}
	front := true
	if !alive {
		switch {
		case !sess.isDefault():
			// A named session never adopts a tab it did not open: it gets a
			// window of its own, which is already the front tab of that window.
			info, err := s.openFor(ctx, b, sess, "about:blank")
			if err != nil {
				return nil, err
			}
			cur, front = target.ID(info.TargetID), false
		case len(pages) == 0 || attached:
			// On an attached (personal) browser never take over one of the
			// user's tabs: brojev works in a tab of its own.
			info, err := b.Open(ctx, "about:blank")
			if err != nil {
				return nil, err
			}
			cur = target.ID(info.TargetID)
		default:
			cur = pages[0].TargetID
		}
	}
	return s.use(ctx, b, sess, cur, front)
}

// openFor opens a tab for sess: a window of its own for a named session, a
// background tab for the default session.
func (s *Server) openFor(ctx context.Context, b *browser.Browser, sess *session, url string) (*browser.PageInfo, error) {
	if sess.isDefault() {
		return b.Open(ctx, url)
	}
	info, err := b.OpenWindow(ctx, url)
	if err != nil {
		return nil, err
	}
	s.claim(sess, target.ID(info.TargetID))
	return info, nil
}

// use makes id the driven tab of sess and, when front is set, brings it to
// the front of its window: Chrome does not render background tabs, so their
// input is not hit-tested and their JS dialogs are deferred.
func (s *Server) use(ctx context.Context, b *browser.Browser, sess *session, id target.ID, front bool) (*page.Page, error) {
	if b.IsGuard(id) {
		return nil, browser.ErrGuardTab
	}
	ln := sess.ln
	s.mu.Lock()
	if p := ln.pages[id]; p != nil {
		changed := sess.cur != id
		sess.cur = id
		s.mu.Unlock()
		if changed && front {
			p.Front(ctx)
		}
		return p, nil
	}
	s.mu.Unlock()
	tab, err := b.Attach(ctx, id)
	if err != nil {
		return nil, err
	}
	p, err := page.New(ctx, id, tab.Session)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if prev := ln.pages[id]; prev != nil {
		p.Close()
		p = prev
	} else {
		ln.pages[id] = p
	}
	sess.cur = id
	s.mu.Unlock()
	if front {
		p.Front(ctx)
	}
	return p, nil
}

func (s *Server) tabs(ctx context.Context, b *browser.Browser, sess *session) ([]TabInfo, error) {
	pages, err := s.sessionPages(ctx, b, sess)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	cur := sess.cur
	s.mu.Unlock()
	out := make([]TabInfo, 0, len(pages))
	for _, t := range pages {
		out = append(out, TabInfo{TargetID: string(t.TargetID), URL: t.URL, Title: t.Title, Current: t.TargetID == cur})
	}
	return out, nil
}

func (s *Server) pageTool(ctx context.Context, b *browser.Browser, sess *session, method string, raw json.RawMessage) (any, error) {
	var a Params
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, fmt.Errorf("%s: bad params: %w", method, err)
		}
	}
	if method == "eval" && strings.TrimSpace(a.JS) == "" {
		// Field report: an eval whose code went under another key ran
		// nothing and answered {"value":null}, which reads like a result.
		return nil, errors.New("eval: js is empty (pass the JavaScript expression to evaluate in js)")
	}
	if method == "wait" {
		delay, err := waitDelay(&a)
		if err != nil {
			return nil, err
		}
		if delay > 0 {
			// A pure delay needs no page, so it does not open a tab for a
			// session that has none yet.
			return sleep(ctx, delay)
		}
	}
	if method == "fetch" {
		// Checked before a tab is taken, so a bad URL opens nothing.
		if err := fetched.CheckURL(a.URL); err != nil {
			return nil, err
		}
	}
	switch method { // tools that do not need a current page
	case "tabs":
		return s.tabs(ctx, b, sess)
	case "downloads":
		return b.Downloads(), nil
	case "tab_new":
		url := a.URL
		if url == "" {
			url = "about:blank"
		}
		info, err := s.openFor(ctx, b, sess, url)
		if err != nil {
			return nil, err
		}
		if _, err := s.use(ctx, b, sess, target.ID(info.TargetID), sess.isDefault()); err != nil {
			return nil, err
		}
		return info, nil
	case "tab_switch":
		if a.TargetID == "" {
			return nil, errors.New("tab_switch: targetId required")
		}
		if !s.canTouch(sess, target.ID(a.TargetID), a.Shared) {
			return nil, errNotYours
		}
		if _, err := s.use(ctx, b, sess, target.ID(a.TargetID), true); err != nil {
			return nil, err
		}
		return s.tabs(ctx, b, sess)
	case "tab_close":
		id := target.ID(a.TargetID)
		if id == "" {
			s.mu.Lock()
			id = sess.cur
			s.mu.Unlock()
		}
		if b.IsGuard(id) {
			return nil, browser.ErrGuardTab
		}
		ln := sess.ln
		attached := s.keepTabs(ln)
		if !s.canTouch(sess, id, a.Shared) {
			return nil, errNotYours
		}
		if attached {
			// The user's own Chrome: never close a tab another session opened.
			s.mu.Lock()
			o := ln.owner[id]
			s.mu.Unlock()
			if o != "" && o != sess.key {
				return nil, errors.New("tab_close: in attach mode a session only closes tabs it opened itself")
			}
		}
		s.mu.Lock()
		if p := ln.pages[id]; p != nil {
			p.Close()
			delete(ln.pages, id)
		}
		for _, o := range s.sessions {
			if o.ln == ln && o.cur == id {
				o.cur = ""
			}
		}
		s.mu.Unlock()
		s.unclaim(ln, id)
		if err := b.CloseTab(ctx, id); err != nil {
			return nil, err
		}
		return s.tabs(ctx, b, sess)
	}

	p, err := s.current(ctx, b, sess)
	if err != nil {
		return nil, err
	}
	switch method {
	case "snapshot":
		ts := p.EnsureTurnstile(ctx)
		rc := p.EnsureRecaptcha(ctx)
		snap, err := p.Snapshot(ctx, page.SnapshotOptions{MaxElements: a.MaxElements, MaxText: a.MaxText})
		if err != nil {
			return nil, err
		}
		snap.Turnstile = ts
		snap.Recaptcha = rc
		return withCaptcha(map[string]any{"text": p.Redact(snap.String()), "url": p.Redact(snap.URL), "title": p.Redact(snap.Title), "elements": len(snap.Elements)}, ts, rc), nil
	case "screenshot":
		img, err := p.Screenshot(ctx, a.Full)
		if err != nil {
			return nil, err
		}
		dir := filepath.Join(Home(), "shots")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		path := filepath.Join(dir, time.Now().Format("20060102-150405.000")+".jpg")
		if err := os.WriteFile(path, img, 0o600); err != nil {
			return nil, err
		}
		return map[string]any{"path": path, "bytes": len(img)}, nil
	case "eval":
		v, err := p.Eval(ctx, a.JS)
		if err != nil {
			return nil, err
		}
		ts := p.EnsureTurnstile(ctx)
		rc := p.EnsureRecaptcha(ctx)
		return withCaptcha(map[string]any{"value": json.RawMessage(orNull(p.RedactBytes(v)))}, ts, rc), nil
	case "wait":
		timeout := time.Duration(a.TimeoutMS) * time.Millisecond
		if timeout <= 0 {
			timeout = 10 * time.Second
		}
		start := time.Now()
		if err := p.WaitText(ctx, a.Text, a.Gone, timeout); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "ms": time.Since(start).Milliseconds()}, nil
	case "fetch":
		return p.Fetch(ctx, a.URL, page.FetchOptions{Dir: filepath.Join(Home(), "fetched"), MaxBytes: fetched.MaxBytes()})
	case "emulate":
		var e page.Emulation
		if a.Device != "" {
			d, ok := page.Devices[a.Device]
			if !ok {
				names := make([]string, 0, len(page.Devices))
				for k := range page.Devices {
					names = append(names, k)
				}
				return nil, fmt.Errorf("emulate: unknown device %q (known: %s)", a.Device, strings.Join(names, ", "))
			}
			e = d
		}
		if len(raw) > 0 { // explicit fields override the preset
			if err := json.Unmarshal(raw, &e); err != nil {
				return nil, err
			}
		}
		if err := p.Emulate(ctx, e); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "applied": e}, nil
	case "grant":
		origin, err := p.Grant(ctx, a.Permissions)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "origin": origin, "permissions": a.Permissions}, nil
	case "state_save", "state_load":
		path := a.Path
		if path == "" {
			path = filepath.Join(Home(), stateFile(sess))
		}
		if method == "state_save" {
			n, err := p.SaveState(ctx, path)
			if err != nil {
				return nil, err
			}
			return map[string]any{"path": path, "cookies": n}, nil
		}
		note, err := p.LoadState(ctx, path)
		if err != nil {
			return nil, err
		}
		return map[string]any{"path": path, "note": note}, nil
	case "dialog":
		if a.Accept == nil {
			if d := p.OpenDialog(); d != nil {
				return d, nil
			}
			return nil, errors.New("dialog: no dialog open; pass accept=true|false to handle one")
		}
		d, err := p.HandleDialog(ctx, *a.Accept, a.Text)
		if err != nil {
			return nil, err
		}
		return s.reply(ctx, b, sess, p, &page.Result{Note: fmt.Sprintf("%s %q handled (accept=%v)", d.Type, d.Message, *a.Accept)}, nil, a, nil, nil)
	}

	before, _ := s.sessionPages(ctx, b, sess)
	var r *page.Result
	switch method {
	case "navigate":
		if a.URL == "" {
			return nil, errors.New("navigate: url required")
		}
		r, err = p.Navigate(ctx, a.URL)
	case "back":
		r, err = p.History(ctx, -1)
	case "forward":
		r, err = p.History(ctx, 1)
	case "reload":
		r, err = p.Reload(ctx)
	case "click":
		o := page.ClickOptions{Button: a.Button, Count: a.Count, Modifiers: a.Modifiers}
		switch {
		case a.Ref != "":
			r, err = p.Click(ctx, a.Ref, o)
		case a.X != nil && a.Y != nil:
			r, err = p.ClickXY(ctx, *a.X, *a.Y, o)
		default:
			err = errors.New("click: ref or x,y required")
		}
	case "hover":
		if a.Ref == "" {
			return nil, errors.New("hover: ref required")
		}
		r, err = p.Hover(ctx, a.Ref)
	case "type":
		if a.Ref == "" {
			return nil, errors.New("type: ref required (use keytype for the focused element)")
		}
		r, err = p.Type(ctx, a.Ref, a.Text, page.TypeOptions{Append: a.Append, Submit: a.Submit, Secret: s.secretFor(sess, a.Text)})
	case "select":
		r, err = p.Select(ctx, a.Ref, a.Values)
	case "key":
		r, err = p.Key(ctx, a.Combo)
	case "keytype":
		r, err = p.KeyType(ctx, a.Text)
	case "scroll":
		if a.DX == 0 && a.DY == 0 {
			a.DY = 600
		}
		if a.X != nil && a.Y != nil {
			r, err = p.ScrollXY(ctx, *a.X, *a.Y, a.DX, a.DY)
		} else {
			r, err = p.Scroll(ctx, a.Ref, a.DX, a.DY)
		}
	case "drag":
		switch {
		case a.From != "" && a.To != "":
			r, err = p.Drag(ctx, a.From, a.To)
		case a.X != nil && a.Y != nil && a.X2 != nil && a.Y2 != nil:
			r, err = p.DragXY(ctx, *a.X, *a.Y, *a.X2, *a.Y2)
		default:
			err = errors.New("drag: from+to refs or x,y,x2,y2 required")
		}
	case "upload":
		r, err = p.Upload(ctx, a.Ref, a.Files)
	default:
		return nil, fmt.Errorf("unknown tool %q", method)
	}
	if err != nil {
		return nil, err
	}
	ts := p.EnsureTurnstile(ctx)
	rc := p.EnsureRecaptcha(ctx)
	return s.reply(ctx, b, sess, p, r, before, a, ts, rc)
}

// reply adds tabs opened by the action and, if asked, a fresh snapshot.
func (s *Server) reply(ctx context.Context, b *browser.Browser, sess *session, p *page.Page, r *page.Result, before []*target.Info, a Params, ts *turnstile.Status, rc *recaptcha.Status) (*ActionReply, error) {
	// A page may echo a typed secret (a GET form puts it in the URL): scrub
	// an exact echo from what the agent is told.
	if r != nil {
		r.URL, r.Title, r.Note = p.Redact(r.URL), p.Redact(r.Title), p.Redact(r.Note)
	}
	out := &ActionReply{Result: r}
	if ts.Present() {
		out.Turnstile = ts
	}
	if rc.Present() {
		out.Recaptcha = rc
	}
	if before != nil {
		seen := map[target.ID]bool{}
		for _, t := range before {
			seen[t.TargetID] = true
		}
		if after, err := s.sessionPages(ctx, b, sess); err == nil {
			for _, t := range after {
				if !seen[t.TargetID] {
					out.NewTabs = append(out.NewTabs, TabInfo{TargetID: string(t.TargetID), URL: p.Redact(t.URL), Title: p.Redact(t.Title)})
				}
			}
		}
		if len(out.NewTabs) > 0 && r.Note == "" {
			r.Note = "a new tab opened; use tab_switch to drive it"
		}
	}
	if a.Snapshot && r.Dialog == nil {
		if snap, err := p.Snapshot(ctx, page.SnapshotOptions{MaxElements: a.MaxElements, MaxText: a.MaxText}); err == nil {
			out.Snapshot = p.Redact(snap.String())
		}
	}
	return out, nil
}

// MaxWaitMS caps a wait delay. A pause of minutes is almost always a
// mistake (seconds taken for milliseconds), and the MCP call itself times
// out after 6 minutes.
const MaxWaitMS = 300000

// waitDelay checks a wait request and returns its delay, or 0 when it waits
// for text. Field report: {"time":4000} used to be ignored and the wait
// returned at once, so the agent went on before the page was ready. Now
// exactly one mode must be given: text (with gone and timeoutMs) or ms,
// with time accepted as an alias of ms.
func waitDelay(a *Params) (time.Duration, error) {
	if a.MS != nil && a.Time != nil {
		return 0, errors.New(`wait: give the delay in one argument, not both "ms" and "time"`)
	}
	if a.MS == nil {
		a.MS, a.Time = a.Time, nil
	}
	switch {
	case a.MS == nil && a.Text == "":
		return 0, errors.New("wait: give text (wait for text) or ms (pause that many milliseconds)")
	case a.MS != nil && a.Text != "":
		return 0, errors.New("wait: give text or ms, not both")
	case a.MS == nil:
		return 0, nil
	case a.Gone || a.TimeoutMS != 0:
		return 0, errors.New("wait: gone and timeoutMs only apply to text; ms is a plain pause")
	case *a.MS < 1 || *a.MS > MaxWaitMS:
		return 0, fmt.Errorf("wait: ms must be between 1 and %d, not %d", MaxWaitMS, *a.MS)
	}
	return time.Duration(*a.MS) * time.Millisecond, nil
}

// sleep pauses for d, or until ctx ends (the caller gave up), and reports
// the time actually slept.
func sleep(ctx context.Context, d time.Duration) (any, error) {
	start := time.Now()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return map[string]any{"ok": true, "ms": time.Since(start).Milliseconds()}, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait: interrupted after %d ms: %w", time.Since(start).Milliseconds(), ctx.Err())
	}
}

// withCaptcha adds the Turnstile and reCAPTCHA statuses to a reply only
// when a widget was detected (in any state); absent ones are left out.
func withCaptcha(m map[string]any, ts *turnstile.Status, rc *recaptcha.Status) map[string]any {
	if ts.Present() {
		m["turnstile"] = ts
	}
	if rc.Present() {
		m["recaptcha"] = rc
	}
	return m
}

func orNull(v []byte) []byte {
	if len(v) == 0 {
		return []byte("null")
	}
	return v
}

// agentEnv lets the Jev loop use (and follow) the tabs of one session.
type agentEnv struct {
	s    *Server
	b    *browser.Browser
	sess *session
}

func (e agentEnv) Current(ctx context.Context) (*page.Page, error) {
	return e.s.current(ctx, e.b, e.sess)
}
func (e agentEnv) Switch(ctx context.Context, id string) (*page.Page, error) {
	return e.s.use(ctx, e.b, e.sess, target.ID(id), true)
}

// TabIDs lists only this session's tabs, so a run never follows a tab that
// another session opened.
func (e agentEnv) TabIDs(ctx context.Context) ([]string, error) {
	ps, err := e.s.sessionPages(ctx, e.b, e.sess)
	ids := make([]string, 0, len(ps))
	for _, p := range ps {
		ids = append(ids, string(p.TargetID))
	}
	return ids, err
}

func (s *Server) run(ctx context.Context, b *browser.Browser, sess *session, raw json.RawMessage) (any, error) {
	var t agent.Task
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, fmt.Errorf("run: bad params: %w", err)
	}
	s.mu.Lock()
	if !s.NoEnvFile {
		LoadEnvFile()
	}
	// Rebuilt when the provider or key changes (forwarded by each MCP server).
	if key, endpoint, _ := jev.KeyFromEnv(); s.jev == nil || s.jev.Key != key || s.jev.Endpoint != endpoint {
		s.llm = nil
		j, err := jev.FromEnv()
		if err != nil {
			s.mu.Unlock()
			return nil, err
		}
		s.jev = j
		if l, err := llm.FromEnv(); err == nil {
			s.llm = l
		}
	}
	j, l := s.jev, s.llm
	s.mu.Unlock()
	r := &agent.Runner{Jev: j, Env: agentEnv{s, b, sess}}
	if l != nil {
		r.LLM = l
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	return r.Run(ctx, t)
}

// LoadEnvFile reads KEY=VALUE lines from $BROJEV_HOME/env into the process
// environment without overriding variables that are already set.
func LoadEnvFile() {
	b, err := os.ReadFile(filepath.Join(Home(), "env"))
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "export "))
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(k, "#") || os.Getenv(k) != "" {
			continue
		}
		os.Setenv(strings.TrimSpace(k), strings.Trim(strings.TrimSpace(v), `"'`))
	}
}
