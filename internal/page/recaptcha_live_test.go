package page

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/chromedp/cdproto/target"

	"github.com/barockok/brojev/internal/recaptcha"
)

// TestRecaptchaLive runs the production resolver against Google's own demo
// page. It is opt-in and uses the network and Jev; repeated runs lower the
// trust Google gives this address, so run it rarely:
//
//	set -a; . ~/.brojev/env; set +a
//	BROJEV_E2E=1 BROJEV_RECAPTCHA_LIVE=1 BROJEV_HEADED=1 go test ./internal/page/ -run TestRecaptchaLive -count=1 -v
//
// The grid solve works in headed Chrome (9 of 10 in the spike) and poorly in
// headless (3 of 10).
func TestRecaptchaLive(t *testing.T) {
	if os.Getenv("BROJEV_RECAPTCHA_LIVE") != "1" {
		t.Skip("set BROJEV_RECAPTCHA_LIVE=1 (network, Jev, headed Chrome)")
	}
	vis, note := recaptchaVisualFromEnv()
	if vis == nil {
		t.Skipf("grid solve unavailable: %s", note)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	info, err := shared.b.Open(ctx, "https://www.google.com/recaptcha/api2/demo")
	if err != nil {
		t.Fatal(err)
	}
	tab, err := shared.b.Attach(ctx, target.ID(info.TargetID))
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(ctx, tab.ID, tab.Session)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		p.Close()
		shared.b.CloseTab(context.Background(), tab.ID)
	})
	_ = p.Front(ctx)

	start := time.Now()
	st := p.ensureRecaptcha(ctx, recaptchaOptions{Total: 90 * time.Second, Visual: vis})
	t.Logf("status after %.1fs: %+v", time.Since(start).Seconds(), st)
	if st == nil || st.State != recaptcha.StateSolved {
		t.Fatalf("not solved: %+v", st)
	}
	if !p.recaptchaToken(ctx) {
		t.Fatal("solved but the page has no token")
	}
}
