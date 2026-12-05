package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/barockok/brojev/internal/page"
	"github.com/barockok/brojev/internal/recaptcha"
	"github.com/barockok/brojev/internal/turnstile"
)

// An eval with no code used to return {"value":null} as if it ran.
func TestEvalEmptyJSIsAnError(t *testing.T) {
	s := &Server{}
	for _, raw := range []string{`{}`, `{"js":""}`, `{"js":"  "}`} {
		_, err := s.pageTool(context.Background(), nil, nil, "eval", json.RawMessage(raw))
		if err == nil || !strings.Contains(err.Error(), "eval: js is empty") {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

// Captcha status objects ride on replies only when a widget is there.
func TestCaptchaOmittedWhenAbsent(t *testing.T) {
	absentTS := &turnstile.Status{State: turnstile.StateAbsent}
	absentRC := &recaptcha.Status{State: recaptcha.StateAbsent}
	idleRC := &recaptcha.Status{Detected: true, State: recaptcha.StateIdle}
	solvedTS := &turnstile.Status{Detected: true, State: turnstile.StateSolved}

	m := withCaptcha(map[string]any{"value": 1}, absentTS, absentRC)
	if _, ok := m["turnstile"]; ok {
		t.Fatalf("absent turnstile kept: %v", m)
	}
	if _, ok := m["recaptcha"]; ok {
		t.Fatalf("absent recaptcha kept: %v", m)
	}
	if m := withCaptcha(map[string]any{}, nil, nil); len(m) != 0 {
		t.Fatalf("nil statuses: %v", m)
	}
	m = withCaptcha(map[string]any{}, solvedTS, idleRC)
	if m["turnstile"] != solvedTS || m["recaptcha"] != idleRC {
		t.Fatalf("detected statuses dropped: %v", m)
	}

	s := &Server{}
	r, err := s.reply(context.Background(), nil, nil, nil, &page.Result{}, nil, Params{}, absentTS, absentRC)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(r)
	if strings.Contains(string(b), "turnstile") || strings.Contains(string(b), "recaptcha") {
		t.Fatalf("action reply: %s", b)
	}
	// Detected in any state, including an idle invisible reCAPTCHA, is kept.
	r, _ = s.reply(context.Background(), nil, nil, nil, &page.Result{}, nil, Params{}, solvedTS, idleRC)
	if r.Turnstile == nil || r.Recaptcha == nil {
		t.Fatalf("detected dropped: %+v", r)
	}
}

// wait with ms is a pure delay that needs no page; time is its alias, and
// exactly one of text and ms must be given.
func TestWaitDelay(t *testing.T) {
	s := &Server{}
	ctx := context.Background()
	start := time.Now()
	out, err := s.pageTool(ctx, nil, nil, "wait", json.RawMessage(`{"time":120}`))
	if err != nil {
		t.Fatal(err)
	}
	m := out.(map[string]any)
	if el := time.Since(start); el < 120*time.Millisecond || m["ok"] != true || m["ms"].(int64) < 120 {
		t.Fatalf("delay %v: %v", el, m)
	}
	for raw, want := range map[string]string{
		`{}`:                     "give text",
		`{"ms":5,"text":"x"}`:    "not both",
		`{"ms":5,"time":5}`:      `not both "ms" and "time"`,
		`{"ms":0}`:               "between 1 and 300000",
		`{"ms":300001}`:          "between 1 and 300000",
		`{"ms":5,"timeoutMs":9}`: "only apply to text",
	} {
		if _, err := s.pageTool(ctx, nil, nil, "wait", json.RawMessage(raw)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", raw, err, want)
		}
	}
	// A cancelled context ends the delay early.
	cctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	start = time.Now()
	if _, err := s.pageTool(cctx, nil, nil, "wait", json.RawMessage(`{"ms":5000}`)); err == nil || time.Since(start) > time.Second {
		t.Fatalf("cancel: %v after %v", err, time.Since(start))
	}
}

// fetch refuses anything but http(s) before it takes a tab.
func TestFetchRejectsOtherSchemes(t *testing.T) {
	s := &Server{}
	for _, u := range []string{"", "file:///etc/passwd", "javascript:alert(1)", "data:text/plain,x", "chrome://settings"} {
		raw, _ := json.Marshal(map[string]string{"url": u})
		if _, err := s.pageTool(context.Background(), nil, nil, "fetch", raw); err == nil || !strings.Contains(err.Error(), "http or https") {
			t.Errorf("%q: %v", u, err)
		}
	}
}
