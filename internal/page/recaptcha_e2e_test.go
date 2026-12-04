package page

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/barockok/brojev/internal/recaptcha"
)

// fakeGrid stands in for Jev. script returns one score per cell for the nth
// ask (1-based); cells outside q.Only are not asked and come back as -1.
type fakeGrid struct {
	mu     sync.Mutex
	script func(call int, q *rcQuestion) map[int]float64
	asked  []*rcQuestion
	err    error
}

func (f *fakeGrid) Ask(ctx context.Context, q *rcQuestion) (*rcAnswer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, q)
	if f.err != nil {
		return nil, f.err
	}
	want := f.script(len(f.asked), q)
	out := &rcAnswer{Grid: make([]float64, len(q.Cells)), Tile: make([]float64, len(q.Cells)), MS: 7, CostUSD: 0.001}
	for i := range q.Cells {
		v := -1.0 // not asked
		if q.Only == nil || q.Only[i] {
			v = want[i] // 0 when the script does not list the cell
		}
		out.Grid[i], out.Tile[i] = v, v
	}
	return out, nil
}

func picks(idx ...int) map[int]float64 {
	m := map[int]float64{}
	for _, i := range idx {
		m[i] = 0.9
	}
	return m
}

func onlyKeys(m map[int]bool) []int {
	if m == nil {
		return nil
	}
	var out []int
	for i := range m {
		out = append(out, i)
	}
	sort.Ints(out)
	return out
}

type rcFakeSolver struct {
	token string
	err   error
	got   recaptcha.Target
	calls int
}

func (f *rcFakeSolver) Solve(ctx context.Context, t recaptcha.Target) (string, error) {
	f.calls++
	f.got = t
	return f.token, f.err
}

func rcOpts(v recaptchaVisual) recaptchaOptions {
	return recaptchaOptions{
		Total: 60 * time.Second, ClickWait: 1500 * time.Millisecond, Visual: v,
	}
}

func pageToken(t *testing.T, p *Page, ctx context.Context) string {
	t.Helper()
	v, err := p.Eval(ctx, `document.getElementById('g-recaptcha-response').value`)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Trim(string(v), `"`)
}

func wantSolved(t *testing.T, st *recaptcha.Status) {
	t.Helper()
	if st == nil || st.State != recaptcha.StateSolved {
		t.Fatalf("status: %+v", st)
	}
}

func TestRecaptchaAbsent(t *testing.T) {
	p, ctx := open(t, "/form")
	st := p.EnsureRecaptcha(ctx)
	if st == nil || st.Detected || st.State != recaptcha.StateAbsent || st.Line() != "" {
		t.Fatalf("form page: %+v", st)
	}
	if st := p.DetectRecaptcha(ctx); st.Detected {
		t.Fatalf("detect on form page: %+v", st)
	}
}

func TestRecaptchaDetect(t *testing.T) {
	p, ctx := open(t, "/recaptcha-pass")
	st := p.DetectRecaptcha(ctx)
	if !st.Detected || st.Sitekey != rcFixtureKey || st.Invisible || st.State != recaptcha.StateUnresolved {
		t.Fatalf("detect: %+v", st)
	}
	p2, ctx2 := open(t, "/recaptcha-invisible")
	st = p2.DetectRecaptcha(ctx2)
	if !st.Detected || !st.Invisible || st.State != recaptcha.StateIdle || st.Line() != "" {
		t.Fatalf("invisible: %+v", st)
	}
}

func TestRecaptchaInvisibleIsIdle(t *testing.T) {
	p, ctx := open(t, "/recaptcha-invisible")
	st := p.ensureRecaptcha(ctx, rcOpts(nil))
	if st == nil || st.State != recaptcha.StateIdle || st.Line() != "" {
		t.Fatalf("invisible: %+v", st)
	}
}

func TestRecaptchaPassOnClick(t *testing.T) {
	t.Setenv("RECAPTCHA_VISUAL", "off")
	p, ctx := open(t, "/recaptcha-pass")
	st := p.EnsureRecaptcha(ctx)
	wantSolved(t, st)
	if st.VisualUsed || st.SolverUsed || st.Line() != "RECAPTCHA: solved" {
		t.Fatalf("status: %+v", st)
	}
	if pageToken(t, p, ctx) != "fixture-token" {
		t.Fatal("no token in the page")
	}
	// Already solved: no second click, same answer.
	wantSolved(t, p.EnsureRecaptcha(ctx))
}

func TestRecaptchaStaticGrid(t *testing.T) {
	p, ctx := open(t, "/recaptcha-static")
	fv := &fakeGrid{script: func(call int, q *rcQuestion) map[int]float64 { return picks(1, 4, 7) }}
	st := p.ensureRecaptcha(ctx, rcOpts(fv))
	wantSolved(t, st)
	if !st.VisualUsed || st.SolverUsed || st.Asks != 1 || st.Rounds != 1 || st.CostUSD <= 0 || st.VisualMS != 7 {
		t.Fatalf("status: %+v", st)
	}
	q := fv.asked[0]
	if q.Target != "traffic lights" || q.Rows != 3 || q.Cols != 3 || len(q.Cells) != 9 || q.Only != nil {
		t.Fatalf("question: %+v", q)
	}
	for name, img := range map[string][]byte{"grid": q.Grid, "tiles": q.Tiles} {
		if len(img) < 8 || string(img[1:4]) != "PNG" {
			t.Fatalf("%s is not a PNG (%d bytes)", name, len(img))
		}
	}
	if q.TileScale <= 0 {
		t.Fatalf("tile scale %v", q.TileScale)
	}
	if pageToken(t, p, ctx) != "fixture-token" {
		t.Fatal("no token in the page")
	}
}

func TestRecaptchaDynamicGrid(t *testing.T) {
	p, ctx := open(t, "/recaptcha-dynamic")
	fv := &fakeGrid{script: func(call int, q *rcQuestion) map[int]float64 {
		switch call {
		case 1:
			return picks(0, 4) // both tiles match
		case 2:
			return picks(0) // the replacement of tile 0 matches, tile 4's does not
		}
		return nil // nothing left
	}}
	st := p.ensureRecaptcha(ctx, rcOpts(fv))
	wantSolved(t, st)
	if st.Asks != 3 || st.Rounds != 1 {
		t.Fatalf("asks/rounds: %+v", st)
	}
	var onlys [][]int
	for _, q := range fv.asked {
		onlys = append(onlys, onlyKeys(q.Only))
	}
	if want := [][]int{nil, {0, 4}, {0}}; !reflect.DeepEqual(onlys, want) {
		t.Fatalf("only per ask = %v, want %v", onlys, want)
	}
}

func TestRecaptchaSquaresGrid(t *testing.T) {
	p, ctx := open(t, "/recaptcha-squares")
	fv := &fakeGrid{script: func(call int, q *rcQuestion) map[int]float64 { return picks(5, 6, 9, 10) }}
	st := p.ensureRecaptcha(ctx, rcOpts(fv))
	wantSolved(t, st)
	if q := fv.asked[0]; q.Rows != 4 || q.Cols != 4 || len(q.Cells) != 16 || q.Target != "a bus" {
		t.Fatalf("question: %+v", q)
	}
}

// The grid is captured unscaled and enlarged in Go: what the reader gets must
// still meet Jev's size limits, and TileScale must match the tile image.
func TestRecaptchaShotSizes(t *testing.T) {
	p, ctx := open(t, "/recaptcha-squares")
	var gw, tw int
	var minTile float64
	fv := &fakeGrid{script: func(call int, q *rcQuestion) map[int]float64 {
		if call == 1 {
			if c, err := png.DecodeConfig(bytes.NewReader(q.Grid)); err == nil {
				gw = c.Width
			}
			if c, err := png.DecodeConfig(bytes.NewReader(q.Tiles)); err == nil {
				tw = c.Width
			}
			minTile = q.Cells[0].W * q.TileScale
			for _, r := range q.Cells {
				minTile = min(minTile, r.W*q.TileScale, r.H*q.TileScale)
			}
		}
		return picks(5, 6, 9, 10)
	}}
	wantSolved(t, p.ensureRecaptcha(ctx, rcOpts(fv)))
	if gw < 700 || gw > 1568 {
		t.Fatalf("grid image is %d px wide", gw)
	}
	if minTile < 300 || tw > 1568*4 {
		t.Fatalf("smallest tile is %.0f px (tile image %d px wide)", minTile, tw)
	}
}

func TestRecaptchaResize(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for i, c := range []color.RGBA{{255, 0, 0, 255}, {0, 255, 0, 255}, {0, 0, 255, 255}, {255, 255, 255, 255}} {
		src.SetRGBA(i%2, i/2, c)
	}
	dst := rcResize(src, 8, 8)
	if dst.Bounds().Dx() != 8 || dst.Bounds().Dy() != 8 {
		t.Fatalf("size = %v", dst.Bounds())
	}
	// Corners keep their source colour; the middle is a blend.
	if got := dst.RGBAAt(0, 0); got != (color.RGBA{255, 0, 0, 255}) {
		t.Fatalf("top-left = %v", got)
	}
	if got := dst.RGBAAt(7, 7); got != (color.RGBA{255, 255, 255, 255}) {
		t.Fatalf("bottom-right = %v", got)
	}
	if got := dst.RGBAAt(4, 0); got.R == 0 || got.G == 0 {
		t.Fatalf("top edge middle is not a blend: %v", got)
	}
}

// A click sent to a frame that has just loaded can be lost: the checkbox is
// clicked once more when nothing happened.
func TestRecaptchaCheckboxClickRetried(t *testing.T) {
	p, ctx := open(t, "/recaptcha-lost")
	o := rcOpts(nil)
	o.ClickWait = 700 * time.Millisecond
	st := p.ensureRecaptcha(ctx, o)
	wantSolved(t, st)
	if st.VisualUsed || st.SolverUsed || st.Attempts != 1 {
		t.Fatalf("status: %+v", st)
	}
}

func TestRecaptchaSquaresSkip(t *testing.T) {
	p, ctx := open(t, "/recaptcha-skip")
	fv := &fakeGrid{script: func(call int, q *rcQuestion) map[int]float64 { return nil }}
	st := p.ensureRecaptcha(ctx, rcOpts(fv))
	wantSolved(t, st)
	if st.Rounds != 1 || st.Asks != 1 {
		t.Fatalf("skip: %+v", st)
	}
}

func TestRecaptchaWrongThenRight(t *testing.T) {
	p, ctx := open(t, "/recaptcha-wrong")
	fv := &fakeGrid{script: func(call int, q *rcQuestion) map[int]float64 {
		if call == 1 {
			return picks(2) // wrong
		}
		return picks(0, 3, 6)
	}}
	st := p.ensureRecaptcha(ctx, rcOpts(fv))
	wantSolved(t, st)
	if st.Rounds != 2 || st.Asks != 2 {
		t.Fatalf("wrong then right: %+v", st)
	}
}

func TestRecaptchaSelectMoreEscalates(t *testing.T) {
	p, ctx := open(t, "/recaptcha-more")
	fv := &fakeGrid{script: func(call int, q *rcQuestion) map[int]float64 {
		m := picks(2, 5)
		m[8] = 0.3 // unsure: below the pick bar, above the escalation bar
		return m
	}}
	st := p.ensureRecaptcha(ctx, rcOpts(fv))
	wantSolved(t, st)
	if st.Rounds != 2 || st.Asks != 1 {
		t.Fatalf("escalation should cost one more Verify and no more asks: %+v", st)
	}
}

func TestRecaptchaDynamicMoreEscalates(t *testing.T) {
	p, ctx := open(t, "/recaptcha-dynmore")
	fv := &fakeGrid{script: func(call int, q *rcQuestion) map[int]float64 {
		if call == 1 {
			return picks(0, 4)
		}
		return map[int]float64{0: 0.3}
	}}
	st := p.ensureRecaptcha(ctx, rcOpts(fv))
	wantSolved(t, st)
	if st.Rounds != 2 || st.Asks != 2 {
		t.Fatalf("dynamic escalation: %+v", st)
	}
}

func TestRecaptchaReloadOnSelectSomething(t *testing.T) {
	p, ctx := open(t, "/recaptcha-something")
	fv := &fakeGrid{script: func(call int, q *rcQuestion) map[int]float64 {
		if call == 1 {
			return nil // Jev sees nothing: Skip, and Google says select something
		}
		return picks(1, 4, 7)
	}}
	st := p.ensureRecaptcha(ctx, rcOpts(fv))
	wantSolved(t, st)
	if st.Asks != 2 {
		t.Fatalf("reload then ask again: %+v", st)
	}
}

func TestRecaptchaBlockNotice(t *testing.T) {
	p, ctx := open(t, "/recaptcha-block")
	fv := &fakeGrid{script: func(call int, q *rcQuestion) map[int]float64 { return nil }}
	st := p.ensureRecaptcha(ctx, rcOpts(fv))
	if st == nil || st.State != recaptcha.StateUnresolved || !strings.Contains(st.Reason, "Google blocked this browser") {
		t.Fatalf("block: %+v", st)
	}
	if len(fv.asked) != 0 {
		t.Fatalf("asked Jev %d times about a block notice", len(fv.asked))
	}
	if !strings.HasPrefix(st.Line(), "RECAPTCHA: unresolved (Google blocked this browser") {
		t.Fatalf("line = %q", st.Line())
	}
}

func TestRecaptchaVerifyBudget(t *testing.T) {
	p, ctx := open(t, "/recaptcha-static")
	fv := &fakeGrid{script: func(call int, q *rcQuestion) map[int]float64 { return picks(2) }} // never right
	o := rcOpts(fv)
	o.MaxVerifies = 3
	st := p.ensureRecaptcha(ctx, o)
	if st == nil || st.State != recaptcha.StateUnresolved || st.Rounds != 3 || !strings.Contains(st.Reason, "3 verifies") {
		t.Fatalf("budget: %+v", st)
	}
}

func TestRecaptchaAskBudget(t *testing.T) {
	p, ctx := open(t, "/recaptcha-static")
	fv := &fakeGrid{script: func(call int, q *rcQuestion) map[int]float64 { return picks(2) }}
	o := rcOpts(fv)
	o.MaxAsks = 2
	st := p.ensureRecaptcha(ctx, o)
	if st == nil || st.State != recaptcha.StateUnresolved || st.Asks != 2 || !strings.Contains(st.Reason, "2 asks") {
		t.Fatalf("budget: %+v", st)
	}
}

func TestRecaptchaSolverFallback(t *testing.T) {
	p, ctx := open(t, "/recaptcha-stuck")
	fs := &rcFakeSolver{token: "solver-token"}
	o := rcOpts(nil)
	o.ClickWait = 700 * time.Millisecond
	o.Solver = fs
	st := p.ensureRecaptcha(ctx, o)
	wantSolved(t, st)
	if !st.SolverUsed || st.VisualUsed || st.CostUSD != 0.0008 {
		t.Fatalf("status: %+v", st)
	}
	if fs.got.Sitekey != rcFixtureKey || !strings.HasSuffix(fs.got.URL, "/recaptcha-stuck") || fs.got.Enterprise || fs.got.Invisible {
		t.Fatalf("solver target: %+v", fs.got)
	}
	if pageToken(t, p, ctx) != "solver-token" {
		t.Fatal("token not injected")
	}
	v, err := p.Eval(ctx, `window.cbCalls + ':' + window.cbToken`)
	if err != nil || string(v) != `"1:solver-token"` {
		t.Fatalf("callback = %s, %v", v, err)
	}
}

func TestRecaptchaSolverAfterVisualFailure(t *testing.T) {
	p, ctx := open(t, "/recaptcha-solver")
	fv := &fakeGrid{err: errors.New("boom"), script: nil}
	fs := &rcFakeSolver{token: "solver-token"}
	o := rcOpts(fv)
	o.Solver = fs
	st := p.ensureRecaptcha(ctx, o)
	wantSolved(t, st)
	if !st.SolverUsed || !st.VisualUsed {
		t.Fatalf("status: %+v", st)
	}
	if pageToken(t, p, ctx) != "solver-token" {
		t.Fatal("token not injected")
	}
	// The open challenge covers the page with a click-catching backdrop: it
	// must be parked once the token is in.
	fs2, err := p.frames(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if w := findRecaptcha(fs2); w == nil || p.rcOpen(ctx, fs2, w) {
		t.Fatal("the challenge is still open after the solver token")
	}
}

// A solver that fails costs nothing: CapSolver bills successful solves only.
func TestRecaptchaSolverFailureCostsNothing(t *testing.T) {
	p, ctx := open(t, "/recaptcha-stuck")
	o := rcOpts(nil)
	o.ClickWait = 700 * time.Millisecond
	o.Solver = &rcFakeSolver{err: errors.New("no balance")}
	st := p.ensureRecaptcha(ctx, o)
	if st == nil || st.State != recaptcha.StateUnresolved || !st.SolverUsed || st.CostUSD != 0 {
		t.Fatalf("status: %+v", st)
	}
	if !strings.Contains(st.Reason, "no balance") {
		t.Fatalf("reason = %q", st.Reason)
	}
}

func TestRecaptchaNothingConfiguredExplains(t *testing.T) {
	p, ctx := open(t, "/recaptcha-static")
	o := rcOpts(nil)
	o.VisualNote = "the grid solve is off (RECAPTCHA_VISUAL=off)"
	st := p.ensureRecaptcha(ctx, o)
	if st == nil || st.State != recaptcha.StateUnresolved || st.SolverUsed {
		t.Fatalf("status: %+v", st)
	}
	for _, want := range []string{"RECAPTCHA_VISUAL=off", "CapSolver not configured"} {
		if !strings.Contains(st.Reason, want) {
			t.Fatalf("reason %q lacks %q", st.Reason, want)
		}
	}
}

func TestRecaptchaTwoAttemptBound(t *testing.T) {
	p, ctx := open(t, "/recaptcha-stuck")
	o := rcOpts(nil)
	o.ClickWait = 400 * time.Millisecond
	cycles, last := 0, (*recaptcha.Status)(nil)
	for i := 0; i < 6 && (last == nil || last.Reason != "gave up after 2 attempts"); i++ {
		last = p.ensureRecaptcha(ctx, o)
		if last.State != recaptcha.StateUnresolved {
			t.Fatalf("call %d: %+v", i, last)
		}
		if strings.Contains(last.Reason, "checkbox click gave no token") {
			cycles++
			if !strings.Contains(last.Reason, "CapSolver not configured") {
				t.Fatalf("reason = %q", last.Reason)
			}
		}
		time.Sleep(1100 * time.Millisecond)
	}
	if cycles != 2 || last.Reason != "gave up after 2 attempts" || last.Attempts != 2 {
		t.Fatalf("cycles = %d, last = %+v", cycles, last)
	}
}

func TestRecaptchaSnapshotLine(t *testing.T) {
	p, ctx := open(t, "/recaptcha-pass")
	st := p.ensureRecaptcha(ctx, rcOpts(nil))
	wantSolved(t, st)
	s := snap(t, p, ctx)
	s.Recaptcha = st
	if !strings.Contains(s.String(), "RECAPTCHA: solved") {
		t.Fatalf("snapshot:\n%s", s)
	}
}
