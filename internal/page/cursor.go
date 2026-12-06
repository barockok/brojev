package page

// A visible artificial pointer for the person watching a headed window.
//
// brojev's real input is CDP Input.dispatchMouseEvent, which moves no
// on-screen cursor, so a watcher sees things happen with nothing to follow.
// When enabled, the page draws a pointer, a click ripple, a typing badge with
// a field outline and a scroll hint (cursor.js), all from brojev over CDP:
// nothing is installed in Chrome.
//
// The overlay is cosmetic and must never cost an action: every method here
// swallows its own errors, and the page never sees an exception from it.

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	cdproto "github.com/chromedp/cdproto/cdp"
	cdppage "github.com/chromedp/cdproto/page"

	"github.com/barockok/brojev/internal/cursor"
)

//go:embed cursor.js
var cursorLib string

const (
	// cursorDwell is a short pause after the pointer arrives and before the
	// click, so the watcher sees it land first.
	cursorDwell = 70 * time.Millisecond
	// DefaultCursorDuration is how long the pointer takes to travel to its
	// target before the real input is sent.
	DefaultCursorDuration = cursor.DefaultDuration
)

// ParseCursorMS reads BROJEV_CURSOR_MS (see cursor.ParseMS).
func ParseCursorMS(s string) time.Duration { return cursor.ParseMS(s) }

// CursorConfig turns the overlay on or off for a page.
type CursorConfig struct {
	Enabled bool
	// Duration is the pointer travel time per action; 0 jumps. Use
	// DefaultCursorDuration for the default.
	Duration time.Duration
	// Force draws the overlay even in a headless Chrome. Tests and the demo
	// use it; normal sessions leave it off so a headless profile pays
	// nothing.
	Force bool
}

// cursorState is the Go side of the overlay: the settings, and where the
// pointer last was (the page's own copy dies with each document).
type cursorState struct {
	mu     sync.Mutex
	on     bool
	dur    time.Duration
	force  bool
	skip   bool // headless Chrome: decided once, not asked again per action
	script cdppage.ScriptIdentifier
	x, y   float64
	have   bool
}

func (c *cursorState) snapshot() (bool, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.on, c.dur
}

// SetCursor turns the overlay on or off, or changes its travel time. It is
// cheap to call before every action: nothing happens when the setting is
// unchanged. Enabling installs the overlay on every new document (so it
// survives navigation) and draws it into the current one. A headless Chrome
// is skipped unless cfg.Force.
func (p *Page) SetCursor(ctx context.Context, cfg CursorConfig) {
	c := &p.cur
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.on == cfg.Enabled && (!cfg.Enabled || (c.dur == cfg.Duration && c.force == cfg.Force)) {
		return
	}
	if !cfg.Enabled {
		c.skip = false
		p.cursorOffLocked(ctx)
		return
	}
	if c.skip && !cfg.Force {
		return
	}
	if c.on {
		c.dur, c.force = cfg.Duration, cfg.Force
		return
	}
	if !cfg.Force && p.isHeadless(ctx) {
		c.skip = true // no window to watch: pay nothing from now on
		return
	}
	src := cursorLib + "\n__bjCursor.ensure();"
	res, err := cdproto.Call(ctx, p.S, cdppage.AddScriptToEvaluateOnNewDocument, cdppage.AddScriptToEvaluateOnNewDocumentParams{
		Source: src, WorldName: worldName,
	})
	if err != nil {
		return // a target that is closing, or not scriptable: skip silently
	}
	c.script, c.on, c.dur, c.force = res.Identifier, true, cfg.Duration, cfg.Force
	p.cursorEval(ctx, "__bjCursor.ensure()", nil)
}

// isHeadless reports whether this Chrome runs headless: its user agent says
// so, whatever the profile's config claimed (a Chrome already running keeps
// its mode, and BROJEV_CDP_URL joins any Chrome).
func (p *Page) isHeadless(ctx context.Context) bool {
	var ua string
	fs, err := p.frames(ctx)
	if err != nil || len(fs) == 0 || p.eval(ctx, fs[0], "navigator.userAgent", &ua) != nil {
		return false
	}
	return strings.Contains(ua, "HeadlessChrome")
}

// cursorOffLocked removes the overlay from the page and from future
// documents. Errors are ignored: the tab may already be gone.
func (p *Page) cursorOffLocked(ctx context.Context) {
	c := &p.cur
	if c.script != "" {
		_, _ = cdproto.Call(ctx, p.S, cdppage.RemoveScriptToEvaluateOnNewDocument, cdppage.RemoveScriptToEvaluateOnNewDocumentParams{Identifier: c.script})
	}
	p.cursorEval(ctx, "__bjCursor.remove()", nil)
	c.on, c.script, c.have = false, "", false
}

// closeCursor is Page.Close's part: take the overlay out so a tab that is
// reused (or a Chrome that outlives brojev) is left clean.
func (p *Page) closeCursor() {
	c := &p.cur
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.on {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	p.cursorOffLocked(ctx)
}

// cursorEval runs an overlay call in the top frame's isolated world. The
// overlay library is part of every call (it returns at once when already
// loaded), so a document the new-document script has not reached yet still
// works. Errors are returned for tests only; callers ignore them.
func (p *Page) cursorEval(ctx context.Context, expr string, out any) error {
	if p.OpenDialog() != nil {
		return ErrDialogOpen // the renderer is frozen; an evaluation would hang
	}
	fs, err := p.frames(ctx)
	if err != nil || len(fs) == 0 {
		return err
	}
	return p.eval(ctx, fs[0], cursorLib+"\n"+expr, out)
}

// cursorGo starts the pointer's trip to (x, y) and returns how long the
// caller should wait for it to arrive. Nothing blocks here.
func (p *Page) cursorGo(ctx context.Context, x, y float64) time.Duration {
	on, dur := p.cur.snapshot()
	if !on {
		return 0
	}
	c := &p.cur
	c.mu.Lock()
	fx, fy, have := c.x, c.y, c.have
	c.x, c.y, c.have = x, y, true
	c.mu.Unlock()
	if !have {
		fx, fy = cursor.StartPoint(x, y)
	} else if math.Hypot(x-fx, y-fy) < 1 {
		dur = 0 // already there: keep the pointer visible, nothing to animate
	}
	pts := cursor.Path(fx, fy, x, y, cursor.Steps(dur))
	if dur <= 0 {
		pts = pts[len(pts)-1:]
	}
	rows := make([][3]float64, len(pts))
	for i, q := range pts {
		rows[i] = [3]float64{round3(q.T), round3(q.X), round3(q.Y)}
	}
	b, _ := json.Marshal(rows)
	_ = p.cursorEval(ctx, fmt.Sprintf("__bjCursor.move(%s, %d)", b, dur.Milliseconds()), nil)
	return dur
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

// cursorMove moves the pointer to (x, y) and waits for it to arrive, so the
// owner sees it land before the real input follows.
func (p *Page) cursorMove(ctx context.Context, x, y float64) {
	if d := p.cursorGo(ctx, x, y); d > 0 {
		sleep(ctx, d+cursorDwell)
	}
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

func (p *Page) cursorRipple(ctx context.Context, x, y float64, kind string) {
	if on, _ := p.cur.snapshot(); !on {
		return
	}
	_ = p.cursorEval(ctx, fmt.Sprintf("__bjCursor.ripple(%g, %g, %q)", x, y, kind), nil)
}

// cursorTyping shows or clears the typing badge and the field outline. rect
// is the field in top-level viewport px, or nil for the focused element.
func (p *Page) cursorTyping(ctx context.Context, on bool, rect *[4]float64) {
	if enabled, _ := p.cur.snapshot(); !enabled {
		return
	}
	r := "null"
	if rect != nil {
		b, _ := json.Marshal(rect)
		r = string(b)
	}
	_ = p.cursorEval(ctx, fmt.Sprintf("__bjCursor.typing(%v, %s)", on, r), nil)
}

// cursorScrollHint shows a small arrow for a scroll of (dx, dy). It names
// the direction the content moves, as the wheel does.
func (p *Page) cursorScrollHint(ctx context.Context, dx, dy float64) {
	if on, _ := p.cur.snapshot(); !on {
		return
	}
	dir := "down"
	switch {
	case math.Abs(dx) > math.Abs(dy):
		dir = "right"
		if dx < 0 {
			dir = "left"
		}
	case dy < 0:
		dir = "up"
	}
	_ = p.cursorEval(ctx, fmt.Sprintf("__bjCursor.hint(%q)", dir), nil)
}

// hideCursor hides the overlay for a read of pixels or of the page (a
// screenshot, a snapshot) and returns the call that brings it back. The hide
// waits for a rendered frame, so the capture that follows never contains
// the overlay.
func (p *Page) hideCursor(ctx context.Context) (restore func()) {
	if on, _ := p.cur.snapshot(); !on {
		return func() {}
	}
	_ = p.cursorEval(ctx, "__bjCursor.hide()", nil)
	return func() {
		// The caller's context may be spent (it timed out, or was cancelled
		// mid-capture); the overlay must come back regardless.
		rctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = p.cursorEval(rctx, "__bjCursor.show()", nil)
	}
}

// cursorAtRef moves the pointer onto ref and ripples there, for actions that
// act on an element without a mouse click of their own (select, upload). A
// ref that cannot take a pointer (a hidden file input) is skipped.
func (p *Page) cursorAtRef(ctx context.Context, r string) {
	if on, _ := p.cur.snapshot(); !on {
		return
	}
	_, _, pt, err := p.point(ctx, r, "{enabled:false}")
	if err != nil {
		return
	}
	p.cursorMove(ctx, pt.X, pt.Y)
	p.cursorRipple(ctx, pt.X, pt.Y, "left")
}

// CursorState is what the overlay reports about itself, for tests.
type CursorState struct {
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	Has     bool    `json:"has"`
	Hosts   int     `json:"hosts"`
	Display string  `json:"display"`
	Opacity string  `json:"opacity"`
	Typing  bool    `json:"typing"`
	Outline bool    `json:"outline"`
	Hint    bool    `json:"hint"`
	Ripples int     `json:"ripples"` // click ripples on screen
	Moving  bool    `json:"moving"`  // the pointer's trip is still animating
	// PointerX and PointerY are where the pointer is actually painted now
	// (the tip), which differs from X and Y while it is moving.
	PointerX float64 `json:"px"`
	PointerY float64 `json:"py"`
}

// CursorState reads the overlay's state from the page.
func (p *Page) CursorState(ctx context.Context) (CursorState, error) {
	var s CursorState
	err := p.cursorEval(ctx, "__bjCursor.state()", &s)
	return s, err
}
