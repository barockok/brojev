package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/target"

	"github.com/barockok/brojev/internal/version"
)

func TestDoInProcess(t *testing.T) {
	profileHome(t)
	deadChrome(t) // a stray browser-level call must not launch Chrome
	s := &Server{}
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	raw, err := s.Do(ctx, "", "ping", nil)
	if err != nil {
		t.Fatal(err)
	}
	var ping struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &ping); err != nil || ping.Version != version.Version {
		t.Fatalf("ping: %s %v", raw, err)
	}
	// The profile tool needs no browser: the same JSON the socket would send.
	raw, err = s.Do(ctx, "x", "profile", json.RawMessage(`{"action":"list"}`))
	if err != nil || !strings.Contains(string(raw), `"name":"work"`) {
		t.Fatalf("profile list: %s %v", raw, err)
	}
	raw, err = s.Do(ctx, "x", "profile", json.RawMessage(`{"action":"chrome-profiles","name":"work"}`))
	if err == nil || !strings.Contains(err.Error(), "no Chrome profiles") {
		t.Fatalf("profile chrome-profiles: %s %v", raw, err)
	}
	// Errors from the browser path come back as errors, not as JSON.
	if _, err := s.Do(ctx, "x", "status", nil); err == nil {
		t.Fatal("status against a dead Chrome succeeded")
	}
	if _, err := s.Do(ctx, "x", "hello", nil); err == nil || !strings.Contains(err.Error(), "in-process") {
		t.Fatalf("hello: err = %v", err)
	}
}

// deadChrome points the daemon at a Chrome that is not there, so page calls
// get as far as creating and acquiring their session and then fail fast,
// without launching anything.
func deadChrome(t *testing.T) {
	t.Helper()
	dead := httptest.NewServer(http.NotFoundHandler())
	t.Setenv("BROJEV_CDP_URL", dead.URL)
	dead.Close()
}

func TestSessionsLastUsed(t *testing.T) {
	profileHome(t)
	deadChrome(t)
	s := &Server{}
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if got := s.Sessions(); len(got) != 0 {
		t.Fatalf("fresh server has sessions: %+v", got)
	}
	before := time.Now()
	if _, err := s.Do(ctx, "base", "snapshot", json.RawMessage(`{"session":"a"}`)); err == nil {
		t.Fatal("snapshot against a dead Chrome succeeded")
	}
	time.Sleep(5 * time.Millisecond)
	if _, err := s.Do(ctx, "base", "snapshot", json.RawMessage(`{"session":"b"}`)); err == nil {
		t.Fatal("snapshot against a dead Chrome succeeded")
	}
	got := s.Sessions()
	if len(got) != 2 {
		t.Fatalf("sessions = %+v, want 2", got)
	}
	// Most recently used first.
	if got[0].Key != "base#b" || got[0].Name != "b" || got[0].Base != "base" || got[1].Key != "base#a" {
		t.Fatalf("sessions = %+v", got)
	}
	if got[1].LastUsed.Before(before) || !got[0].LastUsed.After(got[1].LastUsed) {
		t.Fatalf("lastUsed not recorded: %+v", got)
	}
	// Using a again moves it to the front.
	time.Sleep(5 * time.Millisecond)
	_, _ = s.Do(ctx, "base", "snapshot", json.RawMessage(`{"session":"a"}`))
	if got := s.Sessions(); got[0].Key != "base#a" {
		t.Fatalf("after reuse: %+v", got)
	}
	// An unnamed caller gets one window per profile, keyed with @profile.
	_, _ = s.Do(ctx, "solo", "snapshot", nil)
	found := false
	for _, si := range s.Sessions() {
		if si.Key == "solo@external" && si.Name == "" && si.Profile == "external" {
			found = true
		}
	}
	if !found {
		t.Fatalf("unnamed session missing: %+v", s.Sessions())
	}
}

func TestCloseSession(t *testing.T) {
	profileHome(t)
	s := &Server{}
	ctx := context.Background()
	a, err := s.sessionFor(named("x", "a", ""))
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.sessionFor(named("x", "b", ""))
	if err != nil {
		t.Fatal(err)
	}
	def, err := s.sessionFor(sessionReq{id: defaultSession, base: defaultSession})
	if err != nil {
		t.Fatal(err)
	}
	// Tabs owned by a and b. No live browser (ln.b == nil): bookkeeping only,
	// nothing to close over CDP.
	s.claim(a, target.ID("tab-a"))
	s.claim(b, target.ID("tab-b"))

	if err := s.CloseSession(ctx, "nope"); err == nil {
		t.Fatal("closing an unknown session succeeded")
	}
	if err := s.CloseSession(ctx, def.key); err == nil || !strings.Contains(err.Error(), "default") {
		t.Fatalf("closing the default session: err = %v", err)
	}
	if err := s.CloseSession(ctx, a.key); err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, si := range s.Sessions() {
		keys[si.Key] = true
	}
	if keys[a.key] || !keys[b.key] || !keys[def.key] {
		t.Fatalf("sessions after close: %v", keys)
	}
	if o := a.ln.owner["tab-a"]; o != "" {
		t.Fatalf("closed session still owns its tab: %q", o)
	}
	if o := b.ln.owner["tab-b"]; o != b.key {
		t.Fatalf("other session lost its tab: %q", o)
	}
	// The same name comes back as a new, empty session.
	again, err := s.sessionFor(named("x", "a", ""))
	if err != nil || again == a || len(again.owned) != 0 {
		t.Fatalf("reopened session: %+v %v", again, err)
	}
}

// A server that was only Init-ed (never served), or not even that, shuts
// down and closes without panicking, any number of times.
func TestInitWithoutServe(t *testing.T) {
	profileHome(t)
	ctx := context.Background()

	bare := &Server{}
	if _, err := bare.Do(ctx, "", "shutdown", nil); err != nil {
		t.Fatal(err)
	}
	if err := bare.Close(ctx); err != nil {
		t.Fatal(err)
	}

	s := &Server{}
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	if err := s.Init(); err != nil { // idempotent
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.Do(ctx, "", "shutdown", nil); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// Serve after Close returns at once instead of listening forever.
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve after Close did not return")
	}
}
