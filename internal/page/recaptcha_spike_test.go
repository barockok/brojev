package page

// Spike: can Jev solve the reCAPTCHA v2 image grid? Opt-in, real network:
//
//	set -a; . ~/.brojev/env; set +a
//	BROJEV_E2E=1 BROJEV_RECAPTCHA_SPIKE=1 RC_OUT=/tmp/rc go test ./internal/page/ -run 'TestRecaptchaSpike' -count=1 -v
//
// It runs only against Google's own demo page (google.com/recaptcha/api2/demo).

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"math"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/target"

	"github.com/barockok/brojev/internal/jev"
)

const rcDemo = "https://www.google.com/recaptcha/api2/demo"

func rcEnabled(t *testing.T) string {
	t.Helper()
	if os.Getenv("BROJEV_RECAPTCHA_SPIKE") != "1" {
		t.Skip("set BROJEV_RECAPTCHA_SPIKE=1")
	}
	out := os.Getenv("RC_OUT")
	if out == "" {
		out = filepath.Join(os.TempDir(), "rc-spike")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	return out
}

func rcOpen(t *testing.T, timeout time.Duration) (*Page, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	info, err := shared.b.Open(ctx, rcDemo)
	if err != nil {
		t.Fatal(err)
	}
	id := target.ID(info.TargetID)
	tab, err := shared.b.Attach(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(ctx, tab.ID, tab.Session)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		p.Close()
		shared.b.CloseTab(context.Background(), id)
		cancel()
	})
	_ = p.Front(ctx)
	return p, ctx
}

// rcFrame finds the reCAPTCHA frame whose URL contains part ("/anchor" or "/bframe").
func rcFrame(ctx context.Context, p *Page, part string) (*frame, box, bool) {
	fs, err := p.frames(ctx)
	if err != nil {
		return nil, box{}, false
	}
	origin, _ := p.offsets(ctx, fs)
	for _, f := range fs {
		if strings.Contains(f.URL, "/recaptcha/") && strings.Contains(f.URL, part) {
			o, ok := origin[f.ID]
			return f, o, ok
		}
	}
	return nil, box{}, false
}

func rcToken(ctx context.Context, p *Page) string {
	v, err := p.Eval(ctx, `(() => { const e=document.querySelector('#g-recaptcha-response,[name="g-recaptcha-response"]'); return e&&e.value?e.value:"" })()`)
	if err != nil {
		return ""
	}
	var s string
	_ = json.Unmarshal([]byte(v), &s)
	return s
}

type rcRect struct{ X, Y, W, H float64 }

type rcChallenge struct {
	Visible     bool     `json:"visible"`
	Instruction string   `json:"instruction"`
	Target      string   `json:"target"`
	Table       string   `json:"table"`
	Rows        int      `json:"rows"`
	Cols        int      `json:"cols"`
	Tiles       []rcRect `json:"tiles"`
	Selected    []bool   `json:"selected"`
	Grid        *rcRect  `json:"grid"`
	Verify      *rcRect  `json:"verify"`
	VerifyText  string   `json:"verifyText"`
	Errors      []string `json:"errors"`
	Blocked     string   `json:"blocked"`
	Body        string   `json:"body"`
}

const rcChallengeJS = `(() => {
  const r = e => { if(!e) return null; const b=e.getBoundingClientRect(); return {X:b.x,Y:b.y,W:b.width,H:b.height} };
  const vis = e => !!e && e.getClientRects().length>0 && getComputedStyle(e).display!=='none' && getComputedStyle(e).visibility!=='hidden';
  const out = {visible:false,instruction:"",target:"",table:"",rows:0,cols:0,tiles:[],selected:[],grid:null,verify:null,verifyText:"",errors:[],blocked:"",body:""};
  const dos = document.querySelector('.rc-doscaptcha-header');
  if (dos && vis(dos)) out.blocked = (document.querySelector('.rc-doscaptcha-body')||dos).innerText.trim().slice(0,200);
  const ins = document.querySelector('.rc-imageselect-instructions');
  if (ins) { out.instruction = ins.innerText.replace(/\s+/g,' ').trim(); const s=ins.querySelector('strong'); out.target = s ? s.innerText.trim() : ""; }
  const tb = document.querySelector('table[class*="rc-imageselect-table"]');
  if (tb) {
    out.table = tb.className; out.grid = r(tb);
    out.rows = tb.rows.length; out.cols = tb.rows.length ? tb.rows[0].cells.length : 0;
    for (const td of tb.querySelectorAll('td')) { out.tiles.push(r(td)); out.selected.push(td.classList.contains('rc-imageselect-tileselected')); }
    out.visible = vis(tb);
  }
  const vb = document.querySelector('#recaptcha-verify-button');
  if (vb) { out.verify = r(vb); out.verifyText = vb.innerText.trim(); }
  for (const c of ['rc-imageselect-incorrect-response','rc-imageselect-error-select-more','rc-imageselect-error-dynamic-more','rc-imageselect-error-select-something']) {
    const e = document.querySelector('.'+c); if (e && vis(e)) out.errors.push(c);
  }
  out.body = (document.body.innerText||"").replace(/\s+/g,' ').slice(0,300);
  return out;
})()`

func rcRead(ctx context.Context, p *Page) (*rcChallenge, *frame, box, error) {
	f, o, ok := rcFrame(ctx, p, "/bframe")
	if f == nil {
		return nil, nil, box{}, fmt.Errorf("no bframe")
	}
	var c rcChallenge
	if err := p.eval(ctx, f, rcChallengeJS, &c); err != nil {
		return nil, f, o, err
	}
	// The frame owner is parked off-screen until a challenge opens.
	if !ok || o.W < 100 || o.H < 100 || o.Y < -1000 {
		c.Visible = false
	}
	return &c, f, o, nil
}

// rcClickCheckbox clicks "I'm not a robot" with real input.
func rcClickCheckbox(ctx context.Context, p *Page) error {
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		f, o, ok := rcFrame(ctx, p, "/anchor")
		if f != nil && ok {
			var r *rcRect
			err := p.eval(ctx, f, `(() => { const e=document.querySelector('#recaptcha-anchor'); if(!e) return null; const b=e.getBoundingClientRect(); return b.width? {X:b.x,Y:b.y,W:b.width,H:b.height}:null })()`, &r)
			if err == nil && r != nil {
				time.Sleep(800 * time.Millisecond)
				_, err := p.ClickXY(ctx, o.X+r.X+r.W/2, o.Y+r.Y+r.H/2, ClickOptions{})
				return err
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("reCAPTCHA checkbox did not appear")
}

// TestRecaptchaSpikeProbe clicks the checkbox once and dumps what opens.
func TestRecaptchaSpikeProbe(t *testing.T) {
	out := rcEnabled(t)
	p, ctx := rcOpen(t, 90*time.Second)
	if err := rcClickCheckbox(ctx, p); err != nil {
		t.Fatal(err)
	}
	var c *rcChallenge
	var o box
	for i := 0; i < 40; i++ {
		time.Sleep(250 * time.Millisecond)
		if tok := rcToken(ctx, p); tok != "" {
			t.Logf("token without a challenge (%d chars)", len(tok))
			return
		}
		var err error
		if c, _, o, err = rcRead(ctx, p); err == nil && (c.Visible || c.Blocked != "") {
			break
		}
	}
	blob, _ := json.MarshalIndent(c, "", " ")
	t.Logf("bframe origin %+v\n%s", o, blob)
	if shot, err := p.Screenshot(ctx, false); err == nil {
		_ = os.WriteFile(filepath.Join(out, "probe.png"), shot, 0o644)
	}
}

// ---- Jev signals ----

type rcSignals struct {
	Grid   []float64 `json:"grid"` // whole-grid image, one noul per cell
	Tile   []float64 `json:"tile"` // one cropped image per cell
	Box    *jev.Box  `json:"box"`  // where the object is in the whole grid
	BoxC   float64   `json:"boxConf"`
	Any    float64   `json:"any"` // is the object in the grid at all
	MS     int64     `json:"ms"`
	Tokens int       `json:"tokens"`
	Err    string    `json:"err,omitempty"`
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

func rcAsset(b []byte) jev.Asset {
	return jev.Asset{Type: "image", Format: "png", DataBase64: base64.StdEncoding.EncodeToString(b)}
}

var rcOrdinal = []string{"first", "second", "third", "fourth"}

// rcAsk asks Jev about one challenge. gridShot is the whole grid; tileShot is
// the same region at tileScale image px per CSS px, cut into one image per
// cell. cells are the tile rects relative to the grid's top-left, in CSS px.
// The two views go in separate requests (one request has a pixel budget), the
// tiles in chunks.
func rcAsk(ctx context.Context, c *jev.Client, gridShot, tileShot []byte, tileScale float64, target string, rows, cols int, cells []rcRect, only map[int]bool) *rcSignals {
	out := &rcSignals{Grid: make([]float64, len(cells)), Tile: make([]float64, len(cells))}
	for i := range out.Grid {
		out.Grid[i], out.Tile[i] = -1, -1
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	start := time.Now()
	fail := func(err error) {
		mu.Lock()
		out.Err += err.Error() + "; "
		mu.Unlock()
	}

	// Whole grid: one noul per cell, a box, and "is it there at all".
	wg.Add(1)
	go func() {
		defer wg.Done()
		qs := map[string]jev.Question{
			"box": {Type: "box", Instructions: fmt.Sprintf("the %s in `shot`", target)},
			"any": {Type: "noul", Instructions: fmt.Sprintf("Is at least one of these visible anywhere in `shot`: %s?", target)},
		}
		for i := range cells {
			if only != nil && !only[i] {
				continue
			}
			qs[fmt.Sprintf("g%d", i)] = jev.Question{Type: "noul", Instructions: fmt.Sprintf(
				"`shot` is a photo cut into a grid of %d rows and %d columns of squares, separated by thin white lines. "+
					"Does the square in the %s row from the top and the %s column from the left contain %s, or any visible part of one?",
				rows, cols, rcOrdinal[i/cols], rcOrdinal[i%cols], target)}
		}
		resp, err := c.AskQuestions(ctx, map[string]any{"shot": "shot"}, map[string]jev.Asset{"shot": rcAsset(gridShot)}, qs)
		if err != nil {
			fail(fmt.Errorf("grid: %w", err))
			return
		}
		mu.Lock()
		defer mu.Unlock()
		out.Tokens += resp.Usage.InputTokens
		for i := range cells {
			if a, ok := resp.Answers[fmt.Sprintf("g%d", i)]; ok {
				out.Grid[i] = a.Noul
			}
		}
		if a, ok := resp.Answers["box"]; ok {
			out.Box, out.BoxC = a.Box, a.Confidence
		}
		if a, ok := resp.Answers["any"]; ok {
			out.Any = a.Noul
		}
	}()

	// One cropped image per cell.
	img, err := png.Decode(bytes.NewReader(tileShot))
	if err != nil {
		fail(err)
	} else {
		chunk := 4
		if v, err := strconv.Atoi(os.Getenv("RC_TILE_CHUNK")); err == nil && v > 0 {
			chunk = v
		}
		var idx []int
		for i := range cells {
			if only == nil || only[i] {
				idx = append(idx, i)
			}
		}
		for len(idx) > 0 {
			part := idx[:min(chunk, len(idx))]
			idx = idx[len(part):]
			wg.Add(1)
			go func() {
				defer wg.Done()
				assets, state, qs := map[string]jev.Asset{}, map[string]any{}, map[string]jev.Question{}
				for _, i := range part {
					r := cells[i]
					crop, err := rcCrop(img, int(r.X*tileScale), int(r.Y*tileScale), int((r.X+r.W)*tileScale), int((r.Y+r.H)*tileScale))
					if err != nil {
						continue
					}
					k := fmt.Sprintf("t%d", i)
					if d := os.Getenv("RC_TILE_DUMP"); d != "" {
						_ = os.WriteFile(filepath.Join(d, k+".png"), crop, 0o644)
					}
					assets[k], state[k] = rcAsset(crop), k
					qs[k] = jev.Question{Type: "noul", Instructions: fmt.Sprintf("Does the image `%s` show %s, or any visible part of one?", k, target)}
				}
				resp, err := c.AskQuestions(ctx, state, assets, qs)
				if err != nil {
					fail(fmt.Errorf("tiles %v: %w", part, err))
					return
				}
				mu.Lock()
				defer mu.Unlock()
				out.Tokens += resp.Usage.InputTokens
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
	return out
}

func rcJev(t *testing.T) *jev.Client {
	t.Helper()
	c, err := jev.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	c.HTTP = &http.Client{Timeout: 90 * time.Second}
	return c
}

// rcSettled waits for an open challenge whose images are loaded and whose
// fade-in is over, and returns it with the grid screenshot.
func rcSettled(ctx context.Context, p *Page, wait time.Duration) (*rcChallenge, box, error) {
	deadline := time.Now().Add(wait)
	var last error
	for time.Now().Before(deadline) {
		c, f, o, err := rcRead(ctx, p)
		if err == nil && c.Blocked != "" {
			return c, o, nil
		}
		if err == nil && c.Visible && c.Grid != nil && len(c.Tiles) > 0 {
			var loaded bool
			_ = p.eval(ctx, f, `[...document.querySelectorAll('table[class*="rc-imageselect-table"] img')].every(i => i.complete && i.naturalWidth > 0) && !document.querySelector('.rc-imageselect-dynamic-selected')`, &loaded)
			if loaded {
				time.Sleep(1200 * time.Millisecond) // fade-in
				c, _, o, err = rcRead(ctx, p)
				if err != nil || !c.Visible {
					continue
				}
				return c, o, nil
			}
		}
		last = err
		time.Sleep(250 * time.Millisecond)
	}
	return nil, box{}, fmt.Errorf("no settled challenge within %s (%v)", wait, last)
}

// rcShots captures the grid twice: whole (about 780 px wide) and at a scale
// that makes every tile at least 262 px, Jev's lower image bound being 256.
func rcShots(ctx context.Context, p *Page, c *rcChallenge, o box) (grid, tiles []byte, tileScale float64, err error) {
	clip := Clip{X: o.X + c.Grid.X, Y: o.Y + c.Grid.Y, W: c.Grid.W, H: c.Grid.H, Scale: 780 / c.Grid.W}
	if grid, err = p.ScreenshotClip(ctx, clip); err != nil {
		return
	}
	minSide := c.Tiles[0].W
	for _, t := range c.Tiles {
		minSide = min(minSide, t.W, t.H)
	}
	px := 320.0
	if v, err := strconv.ParseFloat(os.Getenv("RC_TILE_PX"), 64); err == nil && v > 0 {
		px = v
	}
	tileScale = px / minSide
	clip.Scale = tileScale
	tiles, err = p.ScreenshotClip(ctx, clip)
	return
}

func rcCells(c *rcChallenge) []rcRect {
	cells := make([]rcRect, len(c.Tiles))
	for i, r := range c.Tiles {
		cells[i] = rcRect{X: r.X - c.Grid.X, Y: r.Y - c.Grid.Y, W: r.W, H: r.H}
	}
	return cells
}

type rcSample struct {
	N           int        `json:"n"`
	Instruction string     `json:"instruction"`
	Target      string     `json:"target"`
	Rows        int        `json:"rows"`
	Cols        int        `json:"cols"`
	Image       string     `json:"image"`
	Signals     *rcSignals `json:"signals"`
}

// TestRecaptchaSpikeCollect gathers challenges without answering them: it
// reloads for a new one each time, and records what Jev says about each.
func TestRecaptchaSpikeCollect(t *testing.T) {
	out := rcEnabled(t)
	c := rcJev(t)
	n := 12
	if v, err := strconv.Atoi(os.Getenv("RC_N")); err == nil && v > 0 {
		n = v
	}
	p, ctx := rcOpen(t, time.Duration(n)*40*time.Second+60*time.Second)
	if err := rcClickCheckbox(ctx, p); err != nil {
		t.Fatal(err)
	}
	logf, err := os.Create(filepath.Join(out, "collect.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer logf.Close()
	for i := 1; i <= n; i++ {
		ch, o, err := rcSettled(ctx, p, 20*time.Second)
		if err != nil {
			if tok := rcToken(ctx, p); tok != "" {
				t.Logf("passed without a challenge")
				return
			}
			t.Fatalf("challenge %d: %v", i, err)
		}
		if ch.Blocked != "" {
			t.Fatalf("blocked by Google after %d challenges: %s", i-1, ch.Blocked)
		}
		shot, tiles, tileScale, err := rcShots(ctx, p, ch, o)
		if err != nil {
			t.Fatal(err)
		}
		name := fmt.Sprintf("c%02d.png", i)
		_ = os.WriteFile(filepath.Join(out, name), shot, 0o644)
		s := rcSample{N: i, Instruction: ch.Instruction, Target: ch.Target, Rows: ch.Rows, Cols: ch.Cols, Image: name}
		s.Signals = rcAsk(ctx, c, shot, tiles, tileScale, ch.Target, ch.Rows, ch.Cols, rcCells(ch), nil)
		blob, _ := json.Marshal(s)
		fmt.Fprintln(logf, string(blob))
		t.Logf("%d: %q %dx%d jev %d ms %d tok err=%q", i, ch.Instruction, ch.Rows, ch.Cols, s.Signals.MS, s.Signals.Tokens, s.Signals.Err)
		// A new challenge: the reload button, with real input.
		_, f, _, _ := rcRead(ctx, p)
		var r *rcRect
		_ = p.eval(ctx, f, `(() => { const b=document.querySelector('#recaptcha-reload-button').getBoundingClientRect(); return {X:b.x,Y:b.y,W:b.width,H:b.height} })()`, &r)
		if r == nil {
			t.Fatal("no reload button")
		}
		if _, err := p.ClickXY(ctx, o.X+r.X+r.W/2, o.Y+r.Y+r.H/2, ClickOptions{}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2500 * time.Millisecond)
	}
}

// ---- solving ----

type rcStep struct {
	Run         int       `json:"run"`
	Step        int       `json:"step"`
	Instruction string    `json:"instruction"`
	Kind        string    `json:"kind"` // dynamic, static, squares
	Image       string    `json:"image"`
	P           []float64 `json:"p"`
	Picked      []int     `json:"picked"`
	Action      string    `json:"action"` // pick, verify
	Button      string    `json:"button,omitempty"`
	After       string    `json:"after,omitempty"`
	Errors      []string  `json:"errors,omitempty"`
	JevMS       int64     `json:"jevMs"`
	Tokens      int       `json:"tokens"`
	Err         string    `json:"err,omitempty"`
}

type rcRun struct {
	Run       int     `json:"run"`
	Solved    bool    `json:"solved"`
	NoGrid    bool    `json:"noGrid,omitempty"` // passed on the checkbox click alone
	Blocked   string  `json:"blocked,omitempty"`
	Verifies  int     `json:"verifies"`
	Asks      int     `json:"asks"`
	Seconds   float64 `json:"seconds"`
	Tokens    int     `json:"tokens"`
	Reason    string  `json:"reason,omitempty"`
	WrongSeen int     `json:"wrongSeen"` // "please try again" style errors after a verify
}

func rcKind(c *rcChallenge) string {
	switch {
	case c.Rows == 4:
		return "squares"
	case strings.Contains(strings.ToLower(c.Instruction), "none left"):
		return "dynamic"
	}
	return "static"
}

func rcClickIn(ctx context.Context, p *Page, o box, r rcRect) error {
	// A point in the middle third of the target, not its exact center.
	x := o.X + r.X + r.W*(0.35+0.3*rand.Float64())
	y := o.Y + r.Y + r.H*(0.35+0.3*rand.Float64())
	_, err := p.ClickXY(ctx, x, y, ClickOptions{})
	time.Sleep(time.Duration(280+rand.Intn(420)) * time.Millisecond)
	return err
}

// rcSolve works one page until a token appears or the budget is spent.
func rcSolve(t *testing.T, ctx context.Context, p *Page, c *jev.Client, out string, run int, logf *os.File) (res rcRun) {
	res = rcRun{Run: run}
	start := time.Now()
	defer func() { res.Seconds = time.Since(start).Seconds() }()
	th := 0.5
	if v, err := strconv.ParseFloat(os.Getenv("RC_TH"), 64); err == nil {
		th = v
	}
	if err := rcClickCheckbox(ctx, p); err != nil {
		res.Reason = err.Error()
		return res
	}
	const maxAsks, maxVerifies = 30, 10
	for step := 1; ; step++ {
		if tok := rcToken(ctx, p); tok != "" {
			res.Solved, res.NoGrid = true, res.Asks == 0
			return res
		}
		if res.Asks >= maxAsks || res.Verifies >= maxVerifies || time.Since(start) > 3*time.Minute {
			res.Reason = "budget"
			return res
		}
		ch, o, err := rcSettled(ctx, p, 12*time.Second)
		if err != nil {
			if rcToken(ctx, p) != "" {
				continue
			}
			res.Reason = err.Error()
			return res
		}
		if ch.Blocked != "" {
			res.Blocked, res.Reason = ch.Blocked, "blocked"
			return res
		}
		shot, tiles, tileScale, err := rcShots(ctx, p, ch, o)
		if err != nil {
			res.Reason = err.Error()
			return res
		}
		st := rcStep{Run: run, Step: step, Instruction: ch.Instruction, Kind: rcKind(ch), Image: fmt.Sprintf("r%02d-s%02d.png", run, step), Errors: ch.Errors, Button: ch.VerifyText}
		_ = os.WriteFile(filepath.Join(out, st.Image), shot, 0o644)
		sig := rcAsk(ctx, c, shot, tiles, tileScale, ch.Target, ch.Rows, ch.Cols, rcCells(ch), nil)
		res.Asks++
		res.Tokens += sig.Tokens
		st.JevMS, st.Tokens, st.Err = sig.MS, sig.Tokens, sig.Err
		for i := range ch.Tiles {
			g, tl := sig.Grid[i], sig.Tile[i]
			v := (g + tl) / 2
			if g < 0 {
				v = tl
			}
			if tl < 0 {
				v = g
			}
			st.P = append(st.P, math.Round(v*100)/100)
			if v >= th && !ch.Selected[i] {
				st.Picked = append(st.Picked, i)
			}
		}
		for _, i := range st.Picked {
			if err := rcClickIn(ctx, p, o, ch.Tiles[i]); err != nil {
				st.Err += " click: " + err.Error()
			}
		}
		// Refreshing grids: picked tiles are replaced, so look again first.
		if st.Kind == "dynamic" && len(st.Picked) > 0 {
			st.Action = "pick"
			blob, _ := json.Marshal(st)
			fmt.Fprintln(logf, string(blob))
			continue
		}
		st.Action = "verify"
		before := ch.Instruction + "|" + fmt.Sprint(len(ch.Tiles))
		if ch.Verify == nil {
			res.Reason = "no verify button"
			return res
		}
		time.Sleep(time.Duration(300+rand.Intn(400)) * time.Millisecond)
		if err := rcClickIn(ctx, p, o, *ch.Verify); err != nil {
			st.Err += " verify: " + err.Error()
		}
		res.Verifies++
		// What happened: a token, an error line, or the next challenge.
		st.After = "unknown"
		for i := 0; i < 24; i++ {
			time.Sleep(250 * time.Millisecond)
			if rcToken(ctx, p) != "" {
				st.After = "token"
				break
			}
			n, _, _, err := rcRead(ctx, p)
			if err != nil {
				continue
			}
			if n.Blocked != "" {
				st.After = "blocked"
				break
			}
			if len(n.Errors) > 0 {
				st.After, st.Errors = "error", n.Errors
				res.WrongSeen++
				break
			}
			if !n.Visible {
				continue
			}
			if n.Instruction+"|"+fmt.Sprint(len(n.Tiles)) != before && i >= 4 {
				st.After = "next challenge"
				break
			}
		}
		blob, _ := json.Marshal(st)
		fmt.Fprintln(logf, string(blob))
	}
}

// TestRecaptchaSpikeSolve solves fresh challenges end to end.
func TestRecaptchaSpikeSolve(t *testing.T) {
	out := rcEnabled(t)
	c := rcJev(t)
	runs := 5
	if v, err := strconv.Atoi(os.Getenv("RC_RUNS")); err == nil && v > 0 {
		runs = v
	}
	logf, err := os.Create(filepath.Join(out, "solve.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer logf.Close()
	solved := 0
	for run := 1; run <= runs; run++ {
		var res rcRun
		t.Run(fmt.Sprintf("run%02d", run), func(t *testing.T) {
			p, ctx := rcOpen(t, 4*time.Minute)
			res = rcSolve(t, ctx, p, c, out, run, logf)
			if shot, err := p.Screenshot(ctx, false); err == nil {
				_ = os.WriteFile(filepath.Join(out, fmt.Sprintf("r%02d-end.png", run)), shot, 0o644)
			}
		})
		blob, _ := json.Marshal(res)
		fmt.Fprintln(logf, string(blob))
		t.Logf("RUN %s", blob)
		if res.Solved {
			solved++
		}
		if res.Blocked != "" {
			t.Logf("stopping: Google blocked this browser")
			break
		}
		time.Sleep(3 * time.Second)
	}
	t.Logf("SUMMARY solved %d/%d", solved, runs)
}
