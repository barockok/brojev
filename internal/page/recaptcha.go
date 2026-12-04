package page

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/chromedp/cdproto/cdp/jsonv2"

	"github.com/barockok/brojev/internal/recaptcha"
)

type rcRect struct{ X, Y, W, H float64 }

// recaptchaOptions are the knobs of one attempt. Zero values mean defaults;
// tests shrink the waits.
type recaptchaOptions struct {
	Total       time.Duration // whole attempt
	ClickWait   time.Duration // wait for a token or a challenge after the checkbox click
	Settle      time.Duration // pause for the challenge fade-in
	MaxVerifies int
	MaxAsks     int
	Visual      recaptchaVisual
	VisualNote  string // why Visual is nil, for the unresolved reason
	Solver      recaptcha.Solver
}

func (o recaptchaOptions) withDefaults() recaptchaOptions {
	if o.Total <= 0 {
		o.Total = 90 * time.Second
	}
	if o.ClickWait <= 0 {
		o.ClickWait = 6 * time.Second
	}
	if o.Settle <= 0 {
		o.Settle = 1200 * time.Millisecond
	}
	if o.MaxVerifies <= 0 {
		o.MaxVerifies = 6
	}
	if o.MaxAsks <= 0 {
		o.MaxAsks = 20
	}
	return o
}

func recaptchaTimeout() time.Duration {
	if ms, err := strconv.Atoi(strings.TrimSpace(os.Getenv("RECAPTCHA_TIMEOUT_MS"))); err == nil && ms > 0 {
		return time.Duration(ms) * time.Millisecond
	}
	return 90 * time.Second
}

// rcWidget is what the frame tree says about the page's reCAPTCHA.
type rcWidget struct {
	anchor *frame
	a      recaptcha.Anchor
	bframe *frame // the challenge frame, nil until the widget creates it
}

// findRecaptcha looks for the anchor and challenge frames in the frame tree.
// It reads URLs only, so it costs no eval.
func findRecaptcha(fs []*frame) *rcWidget {
	var w *rcWidget
	for _, f := range fs {
		if a, ok := recaptcha.ParseAnchor(f.URL); ok {
			w = &rcWidget{anchor: f, a: a}
			break
		}
	}
	if w == nil {
		return nil
	}
	for _, f := range fs {
		if recaptcha.IsChallengeURL(f.URL) {
			w.bframe = f
			break
		}
	}
	return w
}

// challengeOpen reports whether the challenge frame is on screen. Google
// parks its owner far above the page until a challenge opens.
func challengeOpen(o box, ok bool) bool {
	return ok && o.W >= 100 && o.H >= 100 && o.Y > -1000
}

func (p *Page) rcOpen(ctx context.Context, fs []*frame, w *rcWidget) bool {
	if w.bframe == nil {
		return false
	}
	origin, _ := p.offsets(ctx, fs)
	o, ok := origin[w.bframe.ID]
	return challengeOpen(o, ok)
}

func baseStatus(w *rcWidget) *recaptcha.Status {
	return &recaptcha.Status{
		Detected: true, Sitekey: w.a.Sitekey, Enterprise: w.a.Enterprise, Invisible: w.a.Invisible,
		State: recaptcha.StateUnresolved,
	}
}

const rcTokenJS = `[...document.querySelectorAll('textarea[name="g-recaptcha-response"], #g-recaptcha-response')].some(e => !!e.value)`

func (p *Page) recaptchaToken(ctx context.Context) bool {
	v, err := p.Eval(ctx, rcTokenJS)
	if err != nil {
		return false
	}
	var ok bool
	return jsonv2.Unmarshal(v, &ok) == nil && ok
}

// DetectRecaptcha reports the widget without acting.
func (p *Page) DetectRecaptcha(ctx context.Context) *recaptcha.Status {
	fs, err := p.frames(ctx)
	if err != nil {
		return &recaptcha.Status{State: recaptcha.StateAbsent}
	}
	w := findRecaptcha(fs)
	if w == nil {
		return &recaptcha.Status{State: recaptcha.StateAbsent}
	}
	st := baseStatus(w)
	switch {
	case p.recaptchaToken(ctx):
		st.State = recaptcha.StateSolved
	case w.a.Invisible && !p.rcOpen(ctx, fs, w):
		st.State = recaptcha.StateIdle
	default:
		st.Reason = "waiting for token"
	}
	return st
}

// EnsureRecaptcha detects and, when needed, resolves a reCAPTCHA v2 on this
// page. It is safe to call after every action: with no widget it costs one
// frame-tree read and no eval. It never returns a hard error; failures are in
// Status.Reason.
func (p *Page) EnsureRecaptcha(ctx context.Context) *recaptcha.Status {
	vis, note := recaptchaVisualFromEnv()
	return p.ensureRecaptcha(ctx, recaptchaOptions{
		Total: recaptchaTimeout(), Visual: vis, VisualNote: note, Solver: recaptcha.FromEnv(),
	})
}

func (p *Page) ensureRecaptcha(ctx context.Context, o recaptchaOptions) *recaptcha.Status {
	if p.OpenDialog() != nil {
		return nil
	}
	p.rcMu.Lock()
	defer p.rcMu.Unlock()
	o = o.withDefaults()
	ctx, cancel := context.WithTimeout(ctx, o.Total)
	defer cancel()

	fs, err := p.frames(ctx)
	if err != nil {
		if errors.Is(err, ErrDialogOpen) {
			return nil
		}
		return &recaptcha.Status{State: recaptcha.StateAbsent}
	}
	w := findRecaptcha(fs)
	if w == nil {
		return &recaptcha.Status{State: recaptcha.StateAbsent}
	}
	st := baseStatus(w)
	if p.recaptchaToken(ctx) {
		st.State = recaptcha.StateSolved
		return st
	}
	open := p.rcOpen(ctx, fs, w)
	if w.a.Invisible && !open {
		st.State = recaptcha.StateIdle
		return st
	}

	// At most two cycles per page and sitekey, a second apart.
	key := fs[0].URL + "|" + w.a.Sitekey
	if p.rcTries == nil || len(p.rcTries) > 128 {
		p.rcTries = map[string]tsAttempt{}
	}
	a := p.rcTries[key]
	st.Attempts = a.cycles
	if a.cycles >= 2 {
		st.Reason = "gave up after 2 attempts"
		return st
	}
	if !a.last.IsZero() && time.Since(a.last) < time.Second {
		st.Reason = "cooling down"
		return st
	}
	a.cycles++
	a.last = time.Now()
	p.rcTries[key] = a
	st.Attempts = a.cycles

	solved := func() *recaptcha.Status {
		delete(p.rcTries, key)
		st.State, st.Reason = recaptcha.StateSolved, ""
		return st
	}
	var reasons []string

	_ = p.Front(ctx)
	if !open && !w.a.Invisible {
		if err := p.rcClickCheckbox(ctx, w.anchor); err != nil {
			reasons = append(reasons, "checkbox click failed: "+err.Error())
		} else {
			tok, nowOpen := p.rcWaitReveal(ctx, w, o.ClickWait)
			// A click sent to a frame that has just loaded can be lost. When
			// nothing happened and the box is still unchecked, click once more.
			if !tok && !nowOpen && ctx.Err() == nil && !p.rcChecked(ctx, w.anchor) {
				if err := p.rcClickCheckbox(ctx, w.anchor); err == nil {
					tok, nowOpen = p.rcWaitReveal(ctx, w, o.ClickWait)
				}
			}
			if tok {
				return solved()
			}
			if !nowOpen {
				reasons = append(reasons, "checkbox click gave no token and opened no challenge")
			}
			open = nowOpen
		}
	}

	if open {
		switch {
		case o.Visual != nil:
			g := p.solveRecaptchaGrid(ctx, o)
			st.Rounds, st.Asks, st.VisualMS, st.CostUSD = g.Rounds, g.Asks, g.MS, g.Cost
			st.VisualUsed = g.Asks > 0
			if g.Solved {
				return solved()
			}
			reasons = append(reasons, g.Reason)
		case o.VisualNote != "":
			reasons = append(reasons, o.VisualNote)
		default:
			reasons = append(reasons, "grid solve unavailable")
		}
	}

	switch {
	case o.Solver == nil:
		reasons = append(reasons, "CapSolver not configured")
	case w.a.Sitekey == "":
		reasons = append(reasons, "sitekey missing")
	default:
		st.SolverUsed = true
		token, err := o.Solver.Solve(ctx, recaptcha.Target{
			URL: fs[0].URL, Sitekey: w.a.Sitekey, Enterprise: w.a.Enterprise, Invisible: w.a.Invisible,
		})
		switch {
		case err != nil:
			reasons = append(reasons, "solver failed: "+err.Error())
		default:
			// CapSolver bills successful solves only.
			st.CostUSD += recaptcha.CostUSD(w.a.Enterprise)
			if err := p.injectRecaptchaToken(ctx, token); err != nil {
				reasons = append(reasons, "token injection failed: "+err.Error())
			} else {
				return solved()
			}
		}
	}
	st.Reason = strings.Join(reasons, "; ")
	return st
}

// rcClickCheckbox clicks "I'm not a robot" with real input through the
// frame offsets, as for a person.
func (p *Page) rcClickCheckbox(ctx context.Context, an *frame) error {
	deadline := time.Now().Add(8 * time.Second)
	for {
		p.revealFrameChain(ctx, an)
		fs, err := p.frames(ctx)
		if err != nil {
			return err
		}
		origin, _ := p.offsets(ctx, fs)
		if o, ok := origin[an.ID]; ok {
			var r *rcRect
			err := p.eval(ctx, an, `(() => { const e = document.querySelector('#recaptcha-anchor'); if (!e) return null; const b = e.getBoundingClientRect(); return b.width ? {X:b.x, Y:b.y, W:b.width, H:b.height} : null })()`, &r)
			if err == nil && r != nil {
				sleepCtx(ctx, 500*time.Millisecond)
				_, err := p.ClickXY(ctx, o.X+r.X+r.W*(0.4+0.2*rand.Float64()), o.Y+r.Y+r.H*(0.4+0.2*rand.Float64()), ClickOptions{})
				return err
			}
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return errors.New("checkbox did not appear")
		}
		sleepCtx(ctx, 250*time.Millisecond)
	}
}

// rcChecked reports whether the checkbox shows as checked.
func (p *Page) rcChecked(ctx context.Context, an *frame) bool {
	var ok bool
	_ = p.eval(ctx, an, `(() => { const e = document.querySelector('#recaptcha-anchor'); return !!e && e.getAttribute('aria-checked') === 'true' })()`, &ok)
	return ok
}

// rcWaitReveal polls up to wait for a token or an open challenge.
func (p *Page) rcWaitReveal(ctx context.Context, w *rcWidget, wait time.Duration) (token, open bool) {
	deadline := time.Now().Add(wait)
	for {
		if p.recaptchaToken(ctx) {
			return true, false
		}
		if fs, err := p.frames(ctx); err == nil {
			if nw := findRecaptcha(fs); nw != nil && p.rcOpen(ctx, fs, nw) {
				return false, true
			}
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return p.recaptchaToken(context.WithoutCancel(ctx)), false
		}
		sleepCtx(ctx, 250*time.Millisecond)
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// injectRecaptchaToken fills every response textarea, parks an open challenge
// and calls the widget callback, found from data-callback or from
// ___grecaptcha_cfg.clients. It runs in the page's main world, where those
// names live.
func (p *Page) injectRecaptchaToken(ctx context.Context, token string) error {
	js := fmt.Sprintf(`(() => {
  const token = %s;
  const areas = [...document.querySelectorAll('textarea[name="g-recaptcha-response"], #g-recaptcha-response')];
  if (!areas.length) {
    const ta = document.createElement('textarea');
    ta.name = 'g-recaptcha-response';
    ta.style.display = 'none';
    (document.querySelector('.g-recaptcha') || document.body).appendChild(ta);
    areas.push(ta);
  }
  const set = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set;
  for (const el of areas) {
    if (el.localName !== 'textarea') continue;
    set.call(el, token);
    el.dispatchEvent(new Event('input', {bubbles: true}));
    el.dispatchEvent(new Event('change', {bubbles: true}));
  }
  const named = (path) => {
    try { let o = window; for (const k of String(path).split('.')) o = o[k]; return typeof o === 'function' ? o : null; } catch (e) { return null; }
  };
  let cb = null;
  for (const el of document.querySelectorAll('[data-callback]')) { cb = named(el.getAttribute('data-callback')); if (cb) break; }
  const cfg = window.___grecaptcha_cfg;
  if (!cb && cfg && cfg.clients) {
    const seen = new Set();
    let budget = 5000;
    const walk = (o, depth) => {
      if (!o || typeof o !== 'object' || depth > 6 || budget-- <= 0 || seen.has(o)) return null;
      seen.add(o);
      for (const k of Object.keys(o)) {
        let v; try { v = o[k]; } catch (e) { continue; }
        if (k === 'callback') {
          if (typeof v === 'function') return v;
          if (typeof v === 'string' && named(v)) return named(v);
        }
        const r = walk(v, depth + 1);
        if (r) return r;
      }
      return null;
    };
    for (const id of Object.keys(cfg.clients)) { cb = walk(cfg.clients[id], 0); if (cb) break; }
  }
  // An open challenge sits in a wrapper under <body> that also holds a
  // full-page backdrop catching every click. The widget never learns about
  // this token, so park the wrapper the way Google does when it closes.
  for (const f of document.querySelectorAll('iframe[src*="/recaptcha/"][src*="/bframe"]')) {
    let d = f;
    while (d.parentElement && d.parentElement !== document.body) d = d.parentElement;
    if (d !== f && d.parentElement === document.body) { d.style.visibility = 'hidden'; d.style.top = '-10000px'; }
  }
  let called = false;
  if (cb) { try { cb(token); called = true; } catch (e) {} }
  return {value: areas.some(e => e.value === token), called};
})()`, jsString(token))
	v, err := p.Eval(ctx, js)
	if err != nil {
		return err
	}
	var got struct {
		Value  bool `json:"value"`
		Called bool `json:"called"`
	}
	if err := jsonv2.Unmarshal(v, &got); err != nil {
		return err
	}
	if !got.Value {
		return errors.New("the response textarea did not take the token")
	}
	return nil
}
