package page

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"math"
	"math/rand"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	cdproto "github.com/chromedp/cdproto/cdp"
	cdppage "github.com/chromedp/cdproto/page"

	"github.com/barockok/brojev/internal/jev"
	"github.com/barockok/brojev/internal/recaptcha"
)

// recaptchaVisual reads an image grid. The production one is Jev; tests fake it.
type recaptchaVisual interface {
	Ask(ctx context.Context, q *rcQuestion) (*rcAnswer, error)
}

// rcQuestion is one challenge to read. Cells are the tiles in CSS px relative
// to the grid's top-left. Grid is the whole grid, Tiles the same region at
// TileScale image px per CSS px (large enough to cut one image per tile).
type rcQuestion struct {
	Target     string
	Rows, Cols int
	Grid       []byte
	Tiles      []byte
	TileScale  float64
	Cells      []rcRect
	Only       map[int]bool // nil: every cell; else just these
}

// rcAnswer holds, per cell, the chance that it shows the target in each view
// (-1: no answer for that cell or view).
type rcAnswer struct {
	Grid, Tile []float64
	MS         int64
	CostUSD    float64
}

// recaptchaVisualFromEnv builds the grid reader. It is on by default when a
// Jev client can be built (a key for TypeSafe or OpenRouter); the second
// return value says why it is missing otherwise.
func recaptchaVisualFromEnv() (recaptchaVisual, string) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("RECAPTCHA_VISUAL"))) {
	case "off", "0", "false", "no":
		return nil, "the grid solve is off (RECAPTCHA_VISUAL=off)"
	}
	c, err := jev.FromEnv()
	if err != nil {
		return nil, "the grid solve needs Jev: " + err.Error()
	}
	// A grid read is several image requests in parallel; give them room.
	c.HTTP = &http.Client{Timeout: 60 * time.Second}
	return &jevGrid{c: c}, ""
}

// RecaptchaGridAvailable says whether the Jev grid solve is on, and why not
// when it is not. `brojev doctor` prints it.
func RecaptchaGridAvailable() (bool, string) {
	v, note := recaptchaVisualFromEnv()
	return v != nil, note
}

type jevGrid struct{ c *jev.Client }

var rcOrdinal = []string{"first", "second", "third", "fourth"}

func rcAsset(b []byte) jev.Asset {
	return jev.Asset{Type: "image", Format: "png", DataBase64: base64.StdEncoding.EncodeToString(b)}
}

func rcCrop(img image.Image, x0, y0, x1, y1 int) ([]byte, error) {
	b := img.Bounds()
	x0, y0 = max(b.Min.X, x0), max(b.Min.Y, y0)
	x1, y1 = min(b.Max.X, x1), min(b.Max.Y, y1)
	dst := image.NewRGBA(image.Rect(0, 0, x1-x0, y1-y0))
	draw.Draw(dst, dst.Bounds(), img, image.Pt(x0, y0), draw.Src)
	var buf bytes.Buffer
	err := png.Encode(&buf, dst)
	return buf.Bytes(), err
}

// Ask sends two views as separate requests, in parallel: one request has a
// pixel budget, so the whole grid goes alone and the tiles go four images to
// a request. Jev rejects images under about 300 px, which Tiles respects.
func (j *jevGrid) Ask(ctx context.Context, q *rcQuestion) (*rcAnswer, error) {
	out := &rcAnswer{Grid: make([]float64, len(q.Cells)), Tile: make([]float64, len(q.Cells))}
	for i := range out.Grid {
		out.Grid[i], out.Tile[i] = -1, -1
	}
	want := func(i int) bool { return q.Only == nil || q.Only[i] }
	var mu sync.Mutex
	var wg sync.WaitGroup
	var errs []string
	var tokens int
	fail := func(err error) {
		mu.Lock()
		errs = append(errs, err.Error())
		mu.Unlock()
	}
	start := time.Now()

	wg.Add(1)
	go func() {
		defer wg.Done()
		qs := map[string]jev.Question{}
		for i := range q.Cells {
			if !want(i) {
				continue
			}
			qs[fmt.Sprintf("g%d", i)] = jev.Question{Type: "noul", Instructions: fmt.Sprintf(
				"`shot` is a photo cut into a grid of %d rows and %d columns of squares, separated by thin white lines. "+
					"Does the square in the %s row from the top and the %s column from the left contain %s, or any visible part of one?",
				q.Rows, q.Cols, rcOrdinal[i/q.Cols], rcOrdinal[i%q.Cols], q.Target)}
		}
		resp, err := j.c.AskQuestions(ctx, map[string]any{"shot": "shot"}, map[string]jev.Asset{"shot": rcAsset(q.Grid)}, qs)
		if err != nil {
			fail(fmt.Errorf("grid: %w", err))
			return
		}
		mu.Lock()
		defer mu.Unlock()
		tokens += resp.Usage.InputTokens
		for i := range q.Cells {
			if a, ok := resp.Answers[fmt.Sprintf("g%d", i)]; ok {
				out.Grid[i] = a.Noul
			}
		}
	}()

	img, err := png.Decode(bytes.NewReader(q.Tiles))
	if err != nil {
		fail(err)
	} else {
		var idx []int
		for i := range q.Cells {
			if want(i) {
				idx = append(idx, i)
			}
		}
		for len(idx) > 0 {
			part := idx[:min(4, len(idx))]
			idx = idx[len(part):]
			wg.Add(1)
			go func() {
				defer wg.Done()
				assets, state, qs := map[string]jev.Asset{}, map[string]any{}, map[string]jev.Question{}
				for _, i := range part {
					r := q.Cells[i]
					crop, err := rcCrop(img, int(r.X*q.TileScale), int(r.Y*q.TileScale), int((r.X+r.W)*q.TileScale), int((r.Y+r.H)*q.TileScale))
					if err != nil {
						continue
					}
					k := fmt.Sprintf("t%d", i)
					assets[k], state[k] = rcAsset(crop), k
					qs[k] = jev.Question{Type: "noul", Instructions: fmt.Sprintf("Does the image `%s` show %s, or any visible part of one?", k, q.Target)}
				}
				resp, err := j.c.AskQuestions(ctx, state, assets, qs)
				if err != nil {
					fail(fmt.Errorf("tiles %v: %w", part, err))
					return
				}
				mu.Lock()
				defer mu.Unlock()
				tokens += resp.Usage.InputTokens
				for _, i := range part {
					if a, ok := resp.Answers[fmt.Sprintf("t%d", i)]; ok {
						out.Tile[i] = a.Noul
					}
				}
			}()
		}
	}
	wg.Wait()
	out.MS = time.Since(start).Milliseconds()
	out.CostUSD = jev.Cost(jev.Usage{InputTokens: tokens})
	// Partial answers are fine (a tile without a signal is never picked), but
	// nothing at all is a failure to report.
	got := false
	for i := range q.Cells {
		if want(i) && (out.Grid[i] >= 0 || out.Tile[i] >= 0) {
			got = true
		}
	}
	if !got && len(errs) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return out, nil
}

// rcChallenge is the challenge frame's DOM, read in one eval.
type rcChallenge struct {
	Visible     bool     `json:"visible"`
	Instruction string   `json:"instruction"`
	Target      string   `json:"target"`
	Rows        int      `json:"rows"`
	Cols        int      `json:"cols"`
	Tiles       []rcRect `json:"tiles"`
	Selected    []bool   `json:"selected"`
	Grid        *rcRect  `json:"grid"`
	Verify      *rcRect  `json:"verify"`
	VerifyText  string   `json:"verifyText"`
	Reload      *rcRect  `json:"reload"`
	Errors      []string `json:"errors"`
	Blocked     string   `json:"blocked"`
}

const rcChallengeJS = `(() => {
  const r = e => { if (!e) return null; const b = e.getBoundingClientRect(); return {X:b.x, Y:b.y, W:b.width, H:b.height} };
  const vis = e => !!e && e.getClientRects().length > 0 && getComputedStyle(e).display !== 'none' && getComputedStyle(e).visibility !== 'hidden';
  const out = {visible:false, instruction:"", target:"", rows:0, cols:0, tiles:[], selected:[], grid:null, verify:null, verifyText:"", reload:null, errors:[], blocked:""};
  const dos = document.querySelector('.rc-doscaptcha-header');
  if (dos && vis(dos)) out.blocked = ((document.querySelector('.rc-doscaptcha-body') || dos).innerText || "").replace(/\s+/g, ' ').trim().slice(0, 200) || "try again later";
  const ins = document.querySelector('.rc-imageselect-instructions');
  if (ins) { out.instruction = ins.innerText.replace(/\s+/g, ' ').trim(); const s = ins.querySelector('strong'); out.target = s ? s.innerText.trim() : ""; }
  const tb = document.querySelector('table[class*="rc-imageselect-table"]');
  if (tb) {
    out.grid = r(tb);
    out.rows = tb.rows.length; out.cols = tb.rows.length ? tb.rows[0].cells.length : 0;
    for (const td of tb.querySelectorAll('td')) { out.tiles.push(r(td)); out.selected.push(td.classList.contains('rc-imageselect-tileselected')); }
    out.visible = vis(tb);
  }
  const vb = document.querySelector('#recaptcha-verify-button');
  if (vb) { out.verify = r(vb); out.verifyText = vb.innerText.trim(); }
  out.reload = r(document.querySelector('#recaptcha-reload-button'));
  for (const c of ['rc-imageselect-incorrect-response', 'rc-imageselect-error-select-more', 'rc-imageselect-error-dynamic-more', 'rc-imageselect-error-select-something']) {
    const e = document.querySelector('.' + c); if (e && vis(e)) out.errors.push(c);
  }
  return out;
})()`

const rcImagesLoadedJS = `[...document.querySelectorAll('table[class*="rc-imageselect-table"] img')].every(i => i.complete && i.naturalWidth > 0) && !document.querySelector('.rc-imageselect-dynamic-selected')`

// rcRead reads the challenge frame. The returned box is the frame's origin in
// top-level viewport coordinates.
func (p *Page) rcRead(ctx context.Context) (*rcChallenge, *frame, box, error) {
	fs, err := p.frames(ctx)
	if err != nil {
		return nil, nil, box{}, err
	}
	w := findRecaptcha(fs)
	if w == nil || w.bframe == nil {
		return nil, nil, box{}, fmt.Errorf("no challenge frame")
	}
	origin, _ := p.offsets(ctx, fs)
	o, ok := origin[w.bframe.ID]
	var c rcChallenge
	if err := p.eval(ctx, w.bframe, rcChallengeJS, &c); err != nil {
		return nil, w.bframe, o, err
	}
	if !challengeOpen(o, ok) {
		c.Visible = false
	}
	return &c, w.bframe, o, nil
}

// rcSettled waits for an open challenge whose images are loaded and whose
// fade-in is over (or for the block notice), and returns it. The pause also
// covers the browser's hit testing for a frame that just moved on screen:
// clicks sent within the first second can land a tile off.
func (p *Page) rcSettled(ctx context.Context, wait, settle time.Duration) (*rcChallenge, box, error) {
	deadline := time.Now().Add(wait)
	var last error
	for time.Now().Before(deadline) && ctx.Err() == nil {
		c, f, o, err := p.rcRead(ctx)
		if err == nil && c.Blocked != "" {
			return c, o, nil
		}
		if err == nil && c.Visible && c.Grid != nil && len(c.Tiles) > 0 {
			var loaded bool
			_ = p.eval(ctx, f, rcImagesLoadedJS, &loaded)
			if loaded {
				sleepCtx(ctx, settle)
				if c, _, o, err = p.rcRead(ctx); err == nil && c.Visible && len(c.Tiles) > 0 {
					return c, o, nil
				}
				continue
			}
		}
		last = err
		sleepCtx(ctx, 250*time.Millisecond)
	}
	if last != nil {
		return nil, box{}, fmt.Errorf("no challenge within %s (%v)", wait, last)
	}
	return nil, box{}, fmt.Errorf("no challenge within %s", wait)
}

// rcShots captures the grid once at its natural size and enlarges it in Go:
// the whole grid to about 780 px wide, and a copy in which every tile is at
// least 320 px, since Jev rejects images under about 300 px.
//
// It never asks Chrome for a scaled capture. Chrome re-renders the page at
// the requested scale for that, and on headless Linux clicks sent for a while
// afterwards land off their targets (seen with the 3.3x scale of 4x4 grids).
func (p *Page) rcShots(ctx context.Context, c *rcChallenge, o box) (grid, tiles []byte, tileScale float64, err error) {
	before := p.rcViewport(ctx)
	clip := Clip{X: o.X + c.Grid.X, Y: o.Y + c.Grid.Y, W: c.Grid.W, H: c.Grid.H, Scale: 1}
	// A background tab can stall Page.captureScreenshot on headless Linux
	// even when focus emulation reports it visible (as for Turnstile).
	_, _ = cdproto.Call(ctx, p.S, cdppage.BringToFront, cdproto.Empty{})
	raw, err := p.ScreenshotClip(ctx, clip)
	p.rcViewportSettled(ctx, before)
	if err != nil {
		return nil, nil, 0, err
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, 0, err
	}
	minSide := c.Tiles[0].W
	for _, t := range c.Tiles {
		minSide = min(minSide, t.W, t.H)
	}
	natural := float64(img.Bounds().Dx()) / c.Grid.W // image px per CSS px
	if grid, err = rcEncodeScaled(img, 780/c.Grid.W/natural); err != nil {
		return nil, nil, 0, err
	}
	tileScale = max(natural, 320/minSide)
	tiles, err = rcEncodeScaled(img, tileScale/natural)
	return grid, tiles, tileScale, err
}

// rcEncodeScaled returns img as PNG, enlarged by f (never reduced).
func rcEncodeScaled(img image.Image, f float64) ([]byte, error) {
	if f > 1.01 {
		b := img.Bounds()
		img = rcResize(img, int(math.Round(float64(b.Dx())*f)), int(math.Round(float64(b.Dy())*f)))
	}
	var buf bytes.Buffer
	err := png.Encode(&buf, img)
	return buf.Bytes(), err
}

// rcResize scales img to w x h with bilinear sampling.
func rcResize(img image.Image, w, h int) *image.RGBA {
	b := img.Bounds()
	src := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(src, src.Bounds(), img, b.Min, draw.Src)
	sw, sh := b.Dx(), b.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		fy := (float64(y)+0.5)*float64(sh)/float64(h) - 0.5
		y0 := int(math.Floor(fy))
		wy := fy - float64(y0)
		y1 := min(max(y0+1, 0), sh-1)
		y0 = min(max(y0, 0), sh-1)
		for x := 0; x < w; x++ {
			fx := (float64(x)+0.5)*float64(sw)/float64(w) - 0.5
			x0 := int(math.Floor(fx))
			wx := fx - float64(x0)
			x1 := min(max(x0+1, 0), sw-1)
			x0 = min(max(x0, 0), sw-1)
			p00, p01 := src.PixOffset(x0, y0), src.PixOffset(x1, y0)
			p10, p11 := src.PixOffset(x0, y1), src.PixOffset(x1, y1)
			d := dst.PixOffset(x, y)
			for ch := 0; ch < 4; ch++ {
				top := float64(src.Pix[p00+ch])*(1-wx) + float64(src.Pix[p01+ch])*wx
				bot := float64(src.Pix[p10+ch])*(1-wx) + float64(src.Pix[p11+ch])*wx
				dst.Pix[d+ch] = uint8(math.Round(top*(1-wy) + bot*wy))
			}
		}
	}
	return dst
}

const rcViewportJS = `[window.innerWidth, window.innerHeight, window.devicePixelRatio].join('x')`

func (p *Page) rcViewport(ctx context.Context) string {
	v, err := p.Eval(ctx, rcViewportJS)
	if err != nil {
		return ""
	}
	return string(v)
}

// rcViewportSettled waits until the viewport is back to what it was before a
// scaled clip screenshot. Chrome emulates the scale for the capture and
// restores it a moment later; a click sent in between lands off its target.
func (p *Page) rcViewportSettled(ctx context.Context, before string) {
	if before == "" {
		return
	}
	deadline := time.Now().Add(2 * time.Second)
	for stable := 0; stable < 2 && time.Now().Before(deadline) && ctx.Err() == nil; {
		if p.rcViewport(ctx) == before {
			stable++
		} else {
			stable = 0
		}
		sleepCtx(ctx, 60*time.Millisecond)
	}
}

// rcClickIn clicks a point in the middle third of r (a rect in the challenge
// frame), with real input, then pauses like a person.
func (p *Page) rcClickIn(ctx context.Context, o box, r rcRect) error {
	x := o.X + r.X + r.W*(0.35+0.3*rand.Float64())
	y := o.Y + r.Y + r.H*(0.35+0.3*rand.Float64())
	_, err := p.ClickXY(ctx, x, y, ClickOptions{})
	sleepCtx(ctx, time.Duration(280+rand.Intn(420))*time.Millisecond)
	return err
}

type rcOutcome int

const (
	rcUnknown   rcOutcome = iota
	rcToken               // Google accepted
	rcBlocked             // block notice
	rcMore                // select more / check the new images
	rcSomething           // select something, or reload
	rcWrong               // incorrect response
	rcNext                // a new challenge
)

// rcAfterVerify waits for what Verify did: a token, a block, an error line or
// a new challenge.
func (p *Page) rcAfterVerify(ctx context.Context, before *rcChallenge) (rcOutcome, string) {
	sleepCtx(ctx, 500*time.Millisecond)
	for i := 0; i < 28 && ctx.Err() == nil; i++ {
		if p.recaptchaToken(ctx) {
			return rcToken, ""
		}
		if n, _, _, err := p.rcRead(ctx); err == nil {
			if n.Blocked != "" {
				return rcBlocked, n.Blocked
			}
			for _, e := range n.Errors {
				switch e {
				case "rc-imageselect-error-select-more", "rc-imageselect-error-dynamic-more":
					return rcMore, ""
				case "rc-imageselect-error-select-something":
					return rcSomething, ""
				case "rc-imageselect-incorrect-response":
					return rcWrong, ""
				}
			}
			if n.Visible && i >= 3 && (n.Instruction != before.Instruction || len(n.Tiles) != len(before.Tiles)) {
				return rcNext, ""
			}
		}
		sleepCtx(ctx, 250*time.Millisecond)
	}
	return rcUnknown, ""
}

type rcGridResult struct {
	Solved       bool
	Reason       string
	Rounds, Asks int
	MS           int64
	Cost         float64
}

// solveRecaptchaGrid reads the open challenge with the visual and clicks its
// answer until Google gives a token or a budget runs out. Real input only.
func (p *Page) solveRecaptchaGrid(ctx context.Context, o recaptchaOptions) rcGridResult {
	var res rcGridResult
	var scores []float64 // best known score per tile of the current challenge
	var lastPicks []int  // tiles clicked on the last pass, replaced on dynamic grids
	askErrs := 0
	reset := func() { scores, lastPicks = nil, nil }
	reload := func(c *rcChallenge, fo box) {
		if c.Reload != nil {
			_ = p.rcClickIn(ctx, fo, *c.Reload)
			sleepCtx(ctx, time.Second)
		}
		reset()
	}

	for {
		if p.recaptchaToken(ctx) {
			res.Solved = true
			return res
		}
		switch {
		case ctx.Err() != nil:
			res.Reason = "grid solve timed out"
			return res
		case res.Rounds >= o.MaxVerifies:
			res.Reason = fmt.Sprintf("grid solve gave up after %d verifies", res.Rounds)
			return res
		case res.Asks >= o.MaxAsks:
			res.Reason = fmt.Sprintf("grid solve gave up after %d asks", res.Asks)
			return res
		}
		ch, fo, err := p.rcSettled(ctx, 12*time.Second, o.Settle)
		if err != nil {
			if ctx.Err() != nil {
				continue
			}
			if p.recaptchaToken(ctx) {
				continue
			}
			res.Reason = "grid solve: " + err.Error()
			return res
		}
		if ch.Blocked != "" {
			res.Reason = "Google blocked this browser: " + clip(ch.Blocked, 120)
			return res
		}
		kind := recaptcha.KindOf(ch.Rows, ch.Instruction)
		if len(scores) != len(ch.Tiles) {
			scores = make([]float64, len(ch.Tiles))
			for i := range scores {
				scores[i] = -1
			}
			lastPicks = nil
		}
		// A refreshing grid replaces what was picked: ask only about those.
		var only map[int]bool
		if kind == recaptcha.KindDynamic && len(lastPicks) > 0 {
			only = map[int]bool{}
			for _, i := range lastPicks {
				only[i] = true
			}
		}

		grid, tiles, scale, err := p.rcShots(ctx, ch, fo)
		shotAt := time.Now()
		if err != nil {
			res.Reason = "grid solve: screenshot failed: " + err.Error()
			return res
		}
		cells := make([]rcRect, len(ch.Tiles))
		for i, r := range ch.Tiles {
			cells[i] = rcRect{X: r.X - ch.Grid.X, Y: r.Y - ch.Grid.Y, W: r.W, H: r.H}
		}
		res.Asks++
		ans, err := o.Visual.Ask(ctx, &rcQuestion{
			Target: ch.Target, Rows: ch.Rows, Cols: ch.Cols, Grid: grid, Tiles: tiles, TileScale: scale, Cells: cells, Only: only,
		})
		if err != nil {
			if ctx.Err() != nil {
				continue
			}
			if askErrs++; askErrs >= 2 {
				res.Reason = "grid solve: jev failed: " + err.Error()
				return res
			}
			sleepCtx(ctx, 500*time.Millisecond)
			continue
		}
		askErrs = 0
		res.MS += ans.MS
		res.Cost += ans.CostUSD
		for i := range scores {
			if only == nil || only[i] {
				scores[i] = recaptcha.Score(ans.Grid[i], ans.Tile[i])
			}
		}
		var picks []int
		for _, i := range recaptcha.Picks(scores, ch.Selected) {
			if only == nil || only[i] {
				picks = append(picks, i)
			}
		}
		// A click sent right after a clipped screenshot can land off its
		// target, so leave the browser a moment to restore its viewport.
		// This covers the Verify or Skip click when nothing is picked too.
		if since := time.Since(shotAt); since < 500*time.Millisecond {
			sleepCtx(ctx, 500*time.Millisecond-since)
		}
		for _, i := range picks {
			if err := p.rcClickIn(ctx, fo, ch.Tiles[i]); err != nil {
				res.Reason = "grid solve: click failed: " + err.Error()
				return res
			}
		}
		lastPicks = picks
		if kind == recaptcha.KindDynamic && len(picks) > 0 {
			continue
		}

		// Verify (Skip when nothing is picked).
		if ch.Verify == nil {
			res.Reason = "grid solve: no verify button"
			return res
		}
		sleepCtx(ctx, time.Duration(300+rand.Intn(400))*time.Millisecond)
		// The error line above the button comes and goes as tiles are
		// clicked, which moves the button: read it again.
		verify := *ch.Verify
		if cur, _, _ := p.rcCurrent(ctx); cur != nil && cur.Verify != nil {
			verify = *cur.Verify
		}
		if err := p.rcClickIn(ctx, fo, verify); err != nil {
			res.Reason = "grid solve: click failed: " + err.Error()
			return res
		}
		res.Rounds++
		out, note := p.rcAfterVerify(ctx, ch)

		// "Select more" and "check the new images": lower the bar once and
		// take the best tile left, or reload when there is none.
		for out == rcMore && res.Rounds < o.MaxVerifies && ctx.Err() == nil {
			cur, cfo, _ := p.rcCurrent(ctx)
			if cur == nil || len(cur.Tiles) != len(scores) {
				break
			}
			i := recaptcha.BestUnpicked(scores, cur.Selected)
			if i < 0 {
				reload(cur, cfo)
				break
			}
			if err := p.rcClickIn(ctx, cfo, cur.Tiles[i]); err != nil {
				res.Reason = "grid solve: click failed: " + err.Error()
				return res
			}
			scores[i] = -1
			sleepCtx(ctx, time.Duration(300+rand.Intn(400))*time.Millisecond)
			after, _, _ := p.rcCurrent(ctx) // the error line is gone, the button moved
			if after == nil || after.Verify == nil {
				break
			}
			cur = after
			if err := p.rcClickIn(ctx, cfo, *cur.Verify); err != nil {
				res.Reason = "grid solve: click failed: " + err.Error()
				return res
			}
			res.Rounds++
			out, note = p.rcAfterVerify(ctx, cur)
		}
		switch out {
		case rcToken:
			res.Solved = true
			return res
		case rcBlocked:
			res.Reason = "Google blocked this browser: " + clip(note, 120)
			return res
		case rcSomething:
			if cur, cfo, _ := p.rcCurrent(ctx); cur != nil {
				reload(cur, cfo)
			}
		case rcWrong, rcNext, rcUnknown:
			reset()
		}
	}
}

// rcCurrent re-reads the challenge and its frame origin without waiting.
func (p *Page) rcCurrent(ctx context.Context) (*rcChallenge, box, error) {
	c, _, o, err := p.rcRead(ctx)
	if err != nil || !c.Visible || len(c.Tiles) == 0 {
		return nil, box{}, err
	}
	return c, o, nil
}
