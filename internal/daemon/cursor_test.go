package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/barockok/brojev/internal/page"
	"github.com/barockok/brojev/internal/profile"
)

// TestCursorConfig: the overlay is on only for a profile that asks for it
// (or the engine default does), and never for a headless profile.
func TestCursorConfig(t *testing.T) {
	t.Setenv("BROJEV_CURSOR_MS", "")
	for _, tc := range []struct {
		name   string
		server func() *Server
		prof   profile.Profile
		want   bool
	}{
		{"nothing set", func() *Server { return &Server{} }, profile.Profile{Name: "p"}, false},
		{"profile on", func() *Server { return &Server{} }, profile.Profile{Name: "p", ShowCursor: bp(true)}, true},
		{"engine default on", func() *Server { return &Server{ShowCursor: true} }, profile.Profile{Name: "p"}, true},
		{"profile off over engine on", func() *Server { return &Server{ShowCursor: true} }, profile.Profile{Name: "p", ShowCursor: bp(false)}, false},
		{"headless profile is skipped", func() *Server { return &Server{} }, profile.Profile{Name: "p", ShowCursor: bp(true), Headless: bp(true)}, false},
		{"headless engine is skipped", func() *Server { return &Server{Headless: true} }, profile.Profile{Name: "p", ShowCursor: bp(true)}, false},
		{"headed profile over headless engine", func() *Server { return &Server{Headless: true} }, profile.Profile{Name: "p", ShowCursor: bp(true), Headless: bp(false)}, true},
		{"attach is the user's headed Chrome", func() *Server { return &Server{Headless: true} }, profile.Profile{Name: "p", ShowCursor: bp(true), Attach: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.server().cursorConfig(tc.prof)
			if c.Enabled != tc.want {
				t.Fatalf("Enabled = %v, want %v", c.Enabled, tc.want)
			}
			if c.Force {
				t.Fatal("daemon must never force the overlay onto a headless Chrome")
			}
		})
	}
}

func TestCursorConfigDuration(t *testing.T) {
	s := &Server{ShowCursor: true}
	for env, want := range map[string]time.Duration{"": page.DefaultCursorDuration, "0": 0, "600": 600 * time.Millisecond, "junk": page.DefaultCursorDuration} {
		t.Setenv("BROJEV_CURSOR_MS", env)
		if got := s.cursorConfig(profile.Profile{Name: "p"}).Duration; got != want {
			t.Errorf("BROJEV_CURSOR_MS=%q: %v, want %v", env, got, want)
		}
	}
}

// TestProfileToolShowCursor: add stores show_cursor, list and current show it.
func TestProfileToolShowCursor(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BROJEV_HOME", home)
	for _, k := range []string{"BROJEV_PROFILE", "BROJEV_ATTACH", "BROJEV_CDP_URL"} {
		t.Setenv(k, "")
	}
	s := &Server{}
	call := func(p ProfileParams) any {
		t.Helper()
		raw, _ := json.Marshal(p)
		out, err := s.profileTool(context.Background(), Request{Method: "profile", Params: raw})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	call(ProfileParams{Action: "add", Name: "watch", ShowCursor: bp(true)})
	call(ProfileParams{Action: "add", Name: "quiet"})
	got := map[string]*bool{}
	for _, in := range call(ProfileParams{Action: "list"}).([]ProfileInfo) {
		got[in.Name] = in.ShowCursor
	}
	if got["watch"] == nil || !*got["watch"] || got["quiet"] != nil {
		t.Fatalf("list show_cursor: watch=%v quiet=%v", got["watch"], got["quiet"])
	}
	cur := call(ProfileParams{Action: "current", Name: "watch"}).(ProfileInfo)
	j, _ := json.Marshal(cur)
	if !strings.Contains(string(j), `"show_cursor":true`) {
		t.Fatalf("current JSON: %s", j)
	}
	// A raw wire call (what the MCP layer sends) takes the same key.
	var p ProfileParams
	if err := json.Unmarshal([]byte(`{"action":"add","name":"w2","show_cursor":true}`), &p); err != nil || p.ShowCursor == nil || !*p.ShowCursor {
		t.Fatalf("wire key: %+v %v", p, err)
	}
}
