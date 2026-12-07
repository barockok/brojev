package page

// Pointer overlay tests against real Chrome (BROJEV_E2E=1, see e2e_test.go).
// The shared Chrome is headless, so every test forces the overlay on.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	cdproto "github.com/chromedp/cdproto/cdp"
	cdppage "github.com/chromedp/cdproto/page"
)

func init() {
	// Light, text-free page: the overlay's dark pointer is then the only dark
	// thing on it, which the screenshot tests look for.
	fixtures["/cursor"] = `<title>cursor</title><style>html{overflow:hidden}</style><body style="margin:0;background:#e5e7eb;height:1300px">
<button id=b aria-label="Go" style="position:absolute;left:300px;top:200px;width:160px;height:60px;background:#fde68a;border:0" onclick="out.textContent='clicked'"></button>
<input id=f aria-label="Name" style="position:absolute;left:300px;top:320px;width:240px;height:36px;border:1px solid #9ca3af">
<p id=out style="position:absolute;left:10px;top:500px;color:#6b7280"></p>`
	fixtures["/cursor-csp"] = `<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'none'; script-src 'none'">
<title>csp</title><button id=b style="position:absolute;left:100px;top:100px;width:100px;height:40px">Go</button>`
}

func cursorOn(p *Page, ctx context.Context, d time.Duration) {
	p.SetCursor(ctx, CursorConfig{Enabled: true, Duration: d, Force: true})
}

// mainJSON evaluates js in the page's main world (what page scripts see).
func mainJSON[T any](t *testing.T, p *Page, ctx context.Context, js string) T {
	t.Helper()
	v, err := p.Eval(ctx, js)
	if err != nil {
		t.Fatal(err)
	}
	var out T
	if err := json.Unmarshal(v, &out); err != nil {
		t.Fatalf("%s: %v (%s)", js, err, v)
	}
	return out
}

func center(t *testing.T, p *Page, ctx context.Context, sel string) (float64, float64) {
	t.Helper()
	r := mainJSON[[2]float64](t, p, ctx, `(() => { const r = document.querySelector(`+jsString(sel)+`).getBoundingClientRect(); return [r.x + r.width/2, r.y + r.height/2]; })()`)
	return r[0], r[1]
}

// hostCount is how many overlay hosts the PAGE can see in the DOM.
// The host has no marker, so the page-side helpers recognise it by its fixed
// style fingerprint (what a page would have to guess at).
const hostEl = `[...document.documentElement.children].filter(e => e.style.zIndex === '2147483647' && e.style.pointerEvents === 'none')`
const hostCount = hostEl + `.length`

func TestCursorClick(t *testing.T) {
	p, ctx := open(t, "/cursor")
	cursorOn(p, ctx, 150*time.Millisecond)
	s := snap(t, p, ctx)
	start := time.Now()
	need[*Result](t)(p.Click(ctx, find(t, s, "button", "Go"), ClickOptions{}))
	if el := time.Since(start); el < 150*time.Millisecond {
		t.Fatalf("click returned after %v: it did not wait for the 150 ms pointer trip", el)
	}
	text(t, p, ctx, "clicked")

	// Exactly one host, with a closed shadow root (the page reads null).
	if n := mainJSON[int](t, p, ctx, hostCount); n != 1 {
		t.Fatalf("hosts = %d, want 1", n)
	}
	if sr := mainJSON[bool](t, p, ctx, `(`+hostEl+`)[0].shadowRoot === null`); !sr {
		t.Fatal("shadow root is open")
	}
	st, err := p.CursorState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cx, cy := center(t, p, ctx, "#b")
	if math.Hypot(st.X-cx, st.Y-cy) > 1 || !st.Has {
		t.Fatalf("pointer at %v,%v, want the click point %v,%v", st.X, st.Y, cx, cy)
	}
	// No stable marker: the host carries nothing but its inline style.
	if a := mainJSON[string](t, p, ctx, `(`+hostEl+`)[0].getAttributeNames().join(',') + '|' + (`+hostEl+`)[0].id + '|' + (`+hostEl+`)[0].className + '|' + (`+hostEl+`)[0].localName`); a != "style|||div" {
		t.Fatalf("host attributes/id/class/tag = %q, want only an inline style on a plain div", a)
	}
	if n := mainJSON[int](t, p, ctx, `document.querySelectorAll('[data-brojev-cursor], [id*=brojev], [class*=brojev]').length`); n != 0 {
		t.Fatalf("%d elements carry a brojev marker", n)
	}
	// Never in the way: no layout box, no hit testing.
	got := mainJSON[map[string]string](t, p, ctx, `(() => { const h = (`+hostEl+`)[0], cs = getComputedStyle(h);
		const hit = document.elementFromPoint(`+jsNum(cx)+`, `+jsNum(cy)+`);
		return {pos: cs.position, pe: cs.pointerEvents, z: cs.zIndex, w: cs.width, h: cs.height, hit: hit.id, parent: h.parentNode.localName}; })()`)
	if got["pos"] != "fixed" || got["pe"] != "none" || got["z"] != "2147483647" || got["w"] != "0px" || got["h"] != "0px" || got["parent"] != "html" {
		t.Fatalf("host style: %v", got)
	}
	if got["hit"] != "b" {
		t.Fatalf("elementFromPoint at the pointer returned %q, want the page's own button", got["hit"])
	}
}

func jsNum(f float64) string { return fmt.Sprintf("%g", f) }

// The pointer really travels (not a jump to the end) and the click waits for
// it; the ripple is on screen right after the click.
func TestCursorAnimatesAndRipples(t *testing.T) {
	p, ctx := open(t, "/cursor")
	cursorOn(p, ctx, 1200*time.Millisecond)
	ref := find(t, snap(t, p, ctx), "button", "Go")
	cx, cy := center(t, p, ctx, "#b")
	res := make(chan error, 1)
	start := time.Now()
	go func() { _, err := p.Click(ctx, ref, ClickOptions{}); res <- err }()
	time.Sleep(500 * time.Millisecond)
	st, err := p.CursorState(ctx)
	if err != nil || !st.Moving {
		t.Fatalf("mid-trip state: %+v %v", st, err)
	}
	if d := math.Hypot(st.PointerX-cx, st.PointerY-cy); d < 20 {
		t.Fatalf("pointer is painted %.1f px from the target mid-trip: it is jumping, not travelling", d)
	}
	if text := mainJSON[string](t, p, ctx, "document.querySelector('#out').textContent"); text != "" {
		t.Fatalf("the click landed (%q) before the pointer arrived", text)
	}
	if err := <-res; err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el < 1200*time.Millisecond {
		t.Fatalf("click took %v, less than the 1.2 s trip", el)
	}
	st, _ = p.CursorState(ctx)
	if st.Ripples < 1 {
		t.Fatalf("no ripple after the click: %+v", st)
	}
	if d := math.Hypot(st.PointerX-cx, st.PointerY-cy); d > 2 {
		t.Fatalf("pointer ends %.1f px from the target", d)
	}
}

func TestCursorNoLayoutEffect(t *testing.T) {
	p, ctx := open(t, "/cursor")
	const metrics = `JSON.stringify([document.documentElement.scrollHeight, document.documentElement.scrollWidth, document.body.scrollHeight,
		document.querySelector('#b').getBoundingClientRect(), document.querySelector('#f').getBoundingClientRect(), innerWidth, innerHeight])`
	before := mainJSON[string](t, p, ctx, metrics)
	cursorOn(p, ctx, 0)
	s := snap(t, p, ctx)
	need[*Result](t)(p.Click(ctx, find(t, s, "button", "Go"), ClickOptions{}))
	if n := mainJSON[int](t, p, ctx, hostCount); n != 1 {
		t.Fatalf("hosts = %d", n)
	}
	if after := mainJSON[string](t, p, ctx, metrics); after != before {
		t.Fatalf("layout changed with the overlay on:\n%s\n%s", before, after)
	}
}

func dark(c color.Color) bool {
	r, g, b, _ := c.RGBA()
	return r>>8 < 50 && g>>8 < 60 && b>>8 < 80
}

func countDark(t *testing.T, data []byte) int {
	t.Helper()
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if dark(img.At(x, y)) {
				n++
			}
		}
	}
	return n
}

// rawShot is a capture that does not hide the overlay (what the demo uses):
// the positive control showing the pointer is visible to pixel checks.
func rawShot(t *testing.T, p *Page, ctx context.Context) []byte {
	t.Helper()
	res, err := cdproto.Call(ctx, p.S, cdppage.CaptureScreenshot, cdppage.CaptureScreenshotParams{Format: cdppage.CaptureScreenshotFormatPng})
	if err != nil {
		t.Fatal(err)
	}
	return res.Data
}

func TestCursorHiddenInScreenshots(t *testing.T) {
	p, _ := open(t, "/cursor")
	// Software-rendered CI Chrome takes seconds per capture, and this test
	// takes several: it gets a budget of its own, not open()'s 60 s.
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	cursorOn(p, ctx, 2500*time.Millisecond)
	if n := countDark(t, need[[]byte](t)(p.Screenshot(ctx, false))); n != 0 {
		t.Fatalf("%d dark pixels on a plain page", n)
	}
	// visible polls raw (overlay-visible) captures until the pointer shows:
	// a capture needs a rendered frame, which can lag on a loaded machine.
	visible := func(what string) {
		t.Helper()
		n := 0
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			if n = countDark(t, rawShot(t, p, ctx)); n >= 40 {
				return
			}
		}
		t.Fatalf("%s: only %d dark pixels in a capture that does not hide the overlay", what, n)
	}
	// A long trip: the pointer is mid-flight while we capture.
	s := snap(t, p, ctx)
	ref := find(t, s, "button", "Go")
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); p.Click(ctx, ref, ClickOptions{}) }()
	time.Sleep(300 * time.Millisecond)

	visible("control")
	if n := countDark(t, need[[]byte](t)(p.Screenshot(ctx, false))); n != 0 {
		t.Fatalf("overlay visible in an agent screenshot: %d dark pixels", n)
	}
	clip := need[[]byte](t)(p.ScreenshotClip(ctx, Clip{X: 0, Y: 0, W: 1000, H: 700, Scale: 1}))
	if n := countDark(t, clip); n != 0 {
		t.Fatalf("overlay visible in a clipped screenshot: %d dark pixels", n)
	}
	wg.Wait()
	// Restored after the hides: a new trip is drawn again (the state alone
	// would not show a stuck display:none counter painting nothing).
	wg.Add(1)
	go func() { defer wg.Done(); p.cursorMove(ctx, 900, 700) }()
	time.Sleep(300 * time.Millisecond)
	visible("after the captures")
	// A full-page capture takes the same hide/restore path as the two above
	// (Screenshot hides once, whatever it captures). On headless Linux CI
	// Chrome has been seen to never answer a beyond-viewport capture, with
	// or without an overlay, so it gets a short budget and a skip, not the
	// whole test's.
	fctx, fcancel := context.WithTimeout(ctx, 20*time.Second)
	full, ferr := p.Screenshot(fctx, true)
	fcancel()
	if ferr != nil {
		t.Logf("full-page capture unavailable here (%v); viewport and clip captures were checked", ferr)
	} else if n := countDark(t, full); n != 0 {
		t.Fatalf("overlay visible in a full-page screenshot: %d dark pixels", n)
	}
	wg.Wait()
	if st, err := p.CursorState(ctx); err != nil || st.Display != "block" {
		t.Fatalf("overlay not restored after capture: %+v %v", st, err)
	}
}

func TestCursorNotInSnapshot(t *testing.T) {
	p, ctx := open(t, "/form")
	base := snap(t, p, ctx).String()
	cursorOn(p, ctx, 0)
	s := snap(t, p, ctx)
	need[*Result](t)(p.Hover(ctx, find(t, s, "textbox", "Full name")))
	if n := mainJSON[int](t, p, ctx, hostCount); n != 1 {
		t.Fatalf("hosts = %d", n)
	}
	// While capturing it is display:none.
	hidden := make(chan string, 1)
	restore := p.hideCursor(ctx)
	st, _ := p.CursorState(ctx)
	hidden <- st.Display
	restore()
	if d := <-hidden; d != "none" {
		t.Fatalf("display while hidden = %q", d)
	}
	after := snap(t, p, ctx)
	if st, _ := p.CursorState(ctx); st.Display != "block" {
		t.Fatalf("snapshot left the overlay hidden (display %q)", st.Display)
	}
	if after.String() != base {
		t.Fatalf("snapshot differs with the overlay on:\n%s\n---\n%s", base, after)
	}
	for _, e := range after.Elements {
		if strings.Contains(strings.ToLower(e.Name+e.Role+e.Tag), "brojev") {
			t.Fatalf("overlay leaked into elements: %+v", e)
		}
	}
	if strings.Contains(strings.ToLower(after.Text), "typing") {
		t.Fatalf("overlay text leaked: %q", after.Text)
	}
}

func TestCursorSurvivesNavigation(t *testing.T) {
	p, ctx := open(t, "/nav")
	cursorOn(p, ctx, 0)
	s := snap(t, p, ctx)
	need[*Result](t)(p.Click(ctx, find(t, s, "link", "Next page"), ClickOptions{}))
	text(t, p, ctx, "arrived")
	// No action on the new document: the new-document script made the host.
	deadline := time.Now().Add(2 * time.Second)
	for mainJSON[int](t, p, ctx, hostCount) != 1 {
		if time.Now().After(deadline) {
			t.Fatal("overlay was not re-injected after navigation")
		}
		time.Sleep(50 * time.Millisecond)
	}
	need[*Result](t)(p.Navigate(ctx, shared.base+"/cursor"))
	if n := mainJSON[int](t, p, ctx, hostCount); n != 1 {
		t.Fatalf("after Navigate: hosts = %d", n)
	}
	// The pointer carries on from where it was (Go remembers the position).
	s = snap(t, p, ctx)
	need[*Result](t)(p.Click(ctx, find(t, s, "button", "Go"), ClickOptions{}))
	if st, _ := p.CursorState(ctx); st.Hosts != 1 || !st.Has {
		t.Fatalf("state after navigation + click: %+v", st)
	}
}

func TestCursorCrossOriginFrame(t *testing.T) {
	p, ctx := open(t, "/frames")
	cursorOn(p, ctx, 100*time.Millisecond)
	s := snap(t, p, ctx)
	ref := find(t, s, "button", "Cross button")
	var rect [4]float64
	for _, e := range s.Elements {
		if e.Ref == ref {
			rect = e.Rect
		}
	}
	need[*Result](t)(p.Click(ctx, ref, ClickOptions{}))
	if s2 := snap(t, p, ctx); !strings.Contains(s2.String(), "cross clicked") {
		t.Fatalf("cross-origin click did not land:\n%s", s2)
	}
	// Viewport coordinates, iframe offset included.
	st, err := p.CursorState(ctx)
	if err != nil || !st.Has {
		t.Fatalf("state: %+v %v", st, err)
	}
	if st.X < rect[0] || st.X > rect[0]+rect[2] || st.Y < rect[1] || st.Y > rect[1]+rect[3] {
		t.Fatalf("pointer %v,%v outside the button's viewport rect %v", st.X, st.Y, rect)
	}
	if n := mainJSON[int](t, p, ctx, hostCount); n != 1 {
		t.Fatalf("hosts = %d (subframes must not draw their own)", n)
	}
}

func TestCursorOffRemoves(t *testing.T) {
	p, ctx := open(t, "/cursor")
	cursorOn(p, ctx, 0)
	s := snap(t, p, ctx)
	need[*Result](t)(p.Click(ctx, find(t, s, "button", "Go"), ClickOptions{}))
	if mainJSON[int](t, p, ctx, hostCount) != 1 {
		t.Fatal("overlay not drawn")
	}
	p.SetCursor(ctx, CursorConfig{})
	if n := mainJSON[int](t, p, ctx, hostCount); n != 0 {
		t.Fatalf("hosts after off = %d", n)
	}
	need[*Result](t)(p.Navigate(ctx, shared.base+"/cursor"))
	need[*Result](t)(p.Click(ctx, find(t, snap(t, p, ctx), "button", "Go"), ClickOptions{}))
	if n := mainJSON[int](t, p, ctx, hostCount); n != 0 {
		t.Fatalf("overlay came back after navigation with the setting off: %d", n)
	}
}

func TestCursorCloseRemoves(t *testing.T) {
	p, ctx := open(t, "/cursor")
	cursorOn(p, ctx, 0)
	need[*Result](t)(p.ClickXY(ctx, 100, 100, ClickOptions{}))
	if mainJSON[int](t, p, ctx, hostCount) != 1 {
		t.Fatal("overlay not drawn")
	}
	p.closeCursor()
	if n := mainJSON[int](t, p, ctx, hostCount); n != 0 {
		t.Fatalf("hosts after close = %d", n)
	}
}

// A headless Chrome has no window to watch: without Force nothing is drawn
// and nothing is paid.
func TestCursorSkipsHeadless(t *testing.T) {
	p, ctx := open(t, "/cursor")
	if !strings.Contains(mainJSON[string](t, p, ctx, "navigator.userAgent"), "HeadlessChrome") {
		t.Skip("Chrome is headed")
	}
	p.SetCursor(ctx, CursorConfig{Enabled: true, Duration: DefaultCursorDuration})
	start := time.Now()
	need[*Result](t)(p.Click(ctx, find(t, snap(t, p, ctx), "button", "Go"), ClickOptions{}))
	if n := mainJSON[int](t, p, ctx, hostCount); n != 0 {
		t.Fatalf("overlay drawn in headless Chrome: %d", n)
	}
	if on, _ := p.cur.snapshot(); on {
		t.Fatal("enabled in headless Chrome")
	}
	_ = start
}

func TestCursorTypingBadge(t *testing.T) {
	p, ctx := open(t, "/cursor")
	cursorOn(p, ctx, 80*time.Millisecond)
	s := snap(t, p, ctx)
	// Typing is instant, so watch from outside while it runs: the badge and
	// outline are up from the click until a short linger after the last key,
	// and the action itself can take longer than that on a loaded machine.
	ref := find(t, s, "textbox", "Name")
	done := make(chan struct{})
	go func() { defer close(done); p.Type(ctx, ref, "Ada", TypeOptions{}) }()
	var st CursorState
	var err error
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if st, err = p.CursorState(ctx); err == nil && st.Typing && st.Outline {
			break
		}
	}
	if err != nil || !st.Typing || !st.Outline {
		t.Fatalf("badge and outline never showed while typing: %+v %v", st, err)
	}
	<-done
	time.Sleep(900 * time.Millisecond)
	if st, _ = p.CursorState(ctx); st.Typing || st.Outline {
		t.Fatalf("badge and outline should be gone: %+v", st)
	}
	// The page's own style is untouched: the field has no outline of ours.
	if got := mainJSON[string](t, p, ctx, `document.querySelector('#f').getAttribute('style')`); strings.Contains(got, "shadow") {
		t.Fatalf("overlay changed the field's style: %q", got)
	}
	if v := mainJSON[string](t, p, ctx, `document.querySelector('#f').value`); v != "Ada" {
		t.Fatalf("typed %q", v)
	}
}

func TestCursorHoverDragScroll(t *testing.T) {
	p, ctx := open(t, "/drag")
	cursorOn(p, ctx, 60*time.Millisecond)
	s := snap(t, p, ctx)
	item, zone := find(t, s, "", "Item"), find(t, s, "", "Drop zone")
	need[*Result](t)(p.Hover(ctx, item))
	st, _ := p.CursorState(ctx)
	ix, iy := center(t, p, ctx, "#item")
	if !st.Has || math.Hypot(st.X-ix, st.Y-iy) > 1 {
		t.Fatalf("hover: pointer %+v, want %v,%v", st, ix, iy)
	}
	need[*Result](t)(p.Drag(ctx, item, zone))
	zx, zy := center(t, p, ctx, "#zone")
	st, _ = p.CursorState(ctx)
	if math.Hypot(st.X-zx, st.Y-zy) > 1 {
		t.Fatalf("drag: pointer %+v, want the drop point %v,%v", st, zx, zy)
	}
	text(t, p, ctx, "dropped item")

	need[*Result](t)(p.ScrollXY(ctx, 400, 300, 0, 300))
	// The hint is shown again when the scroll ends, however long it took.
	if st, _ = p.CursorState(ctx); !st.Hint || math.Hypot(st.X-400, st.Y-300) > 1 {
		t.Fatalf("scroll: %+v", st)
	}
}

// Under a CSP that blocks all styles and scripts, the overlay still draws:
// CDP-injected code and CSSOM styling are not subject to it.
func TestCursorUnderCSP(t *testing.T) {
	p, ctx := open(t, "/cursor-csp")
	cursorOn(p, ctx, 0)
	need[*Result](t)(p.ClickXY(ctx, 150, 120, ClickOptions{}))
	if n := mainJSON[int](t, p, ctx, hostCount); n != 1 {
		t.Fatalf("hosts = %d under CSP", n)
	}
	if n := countDark(t, rawShot(t, p, ctx)); n < 40 {
		t.Fatalf("pointer not painted under CSP: %d dark pixels", n)
	}
}

// A failing overlay never fails an action: here the page throws its
// document away mid-session and the click still lands.
func TestCursorNeverFailsAction(t *testing.T) {
	p, ctx := open(t, "/cursor")
	cursorOn(p, ctx, 0)
	need[*Result](t)(p.ClickXY(ctx, 50, 50, ClickOptions{}))
	if _, err := p.Eval(ctx, `(`+hostEl+`)[0].remove()`); err != nil {
		t.Fatal(err)
	}
	s := snap(t, p, ctx)
	need[*Result](t)(p.Click(ctx, find(t, s, "button", "Go"), ClickOptions{}))
	text(t, p, ctx, "clicked")
	if n := mainJSON[int](t, p, ctx, hostCount); n != 1 {
		t.Fatalf("overlay not rebuilt after the page removed it: %d", n)
	}
}

func TestCursorFades(t *testing.T) {
	if testing.Short() {
		t.Skip("waits 3 s")
	}
	p, ctx := open(t, "/cursor")
	cursorOn(p, ctx, 0)
	need[*Result](t)(p.ClickXY(ctx, 50, 50, ClickOptions{}))
	if st, _ := p.CursorState(ctx); st.Opacity != "1" {
		t.Fatalf("opacity right after an action: %q", st.Opacity)
	}
	time.Sleep(3300 * time.Millisecond)
	if st, _ := p.CursorState(ctx); st.Opacity != "0" {
		t.Fatalf("opacity after 3 s idle: %q", st.Opacity)
	}
}
