package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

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
