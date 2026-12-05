package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/barockok/brojev/internal/profile"
)

func bp(b bool) *bool { return &b }

// TestLaunchHeadless: the profile's own setting wins over Server.Headless;
// absent, or in attach mode, the server default applies.
func TestLaunchHeadless(t *testing.T) {
	for _, tc := range []struct {
		name     string
		server   bool
		headless *bool
		attach   bool
		want     bool
	}{
		{"absent, server headed", false, nil, false, false},
		{"absent, server headless", true, nil, false, true},
		{"true over headed server", false, bp(true), false, true},
		{"false over headless server", true, bp(false), false, false},
		{"true, same as server", true, bp(true), false, true},
		{"attach ignores true", false, bp(true), true, false},
		{"attach ignores false", true, bp(false), true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{Headless: tc.server}
			o := s.chromeOptions(profile.Profile{Name: "p", Dir: "/d", Headless: tc.headless, Attach: tc.attach})
			if o.Headless != tc.want || o.Attach != tc.attach || o.Profile != "/d" {
				t.Fatalf("options = %+v, want headless=%v", o, tc.want)
			}
		})
	}
}

// TestLinkKeepsLatestHeadless: a link made before config.json changed picks
// up the new setting for its next launch.
func TestLinkKeepsLatestHeadless(t *testing.T) {
	s := &Server{}
	p := profile.Profile{Name: "p", Dir: "/d"}
	ln, err := s.linkForLocked(p)
	if err != nil {
		t.Fatal(err)
	}
	p.Headless = bp(true)
	if ln2, err := s.linkForLocked(p); err != nil || ln2 != ln || !s.chromeOptions(ln.prof).Headless {
		t.Fatalf("link = %v (same %v), headless not refreshed: %+v", err, ln2 == ln, ln.prof)
	}
}

// TestProfileToolHeadless: add takes headless, list and current show it, and
// attach mode drops it with a note.
func TestProfileToolHeadless(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BROJEV_HOME", home)
	t.Setenv("BROJEV_PROFILE", "")
	t.Setenv("BROJEV_ATTACH", "")
	t.Setenv("BROJEV_CDP_URL", "")
	s := &Server{Headless: false}
	ctx := context.Background()
	call := func(p ProfileParams) any {
		t.Helper()
		raw, _ := json.Marshal(p)
		out, err := s.profileTool(ctx, Request{Method: "profile", Params: raw})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	out := call(ProfileParams{Action: "add", Name: "bot", Headless: bp(true)})
	if m := out.(map[string]any); !strings.Contains(m["note"].(string), "next time") {
		t.Fatalf("add note: %v", m["note"])
	}
	out = call(ProfileParams{Action: "add", Name: "att", Dir: filepath.Join(home, "att"), Attach: true, Headless: bp(true)})
	if m := out.(map[string]any); !strings.Contains(m["note"].(string), "headless ignored") || m["added"].(profile.Profile).Headless != nil {
		t.Fatalf("attach add: %v", m)
	}
	// Old clients send no headless: nothing is stored.
	call(ProfileParams{Action: "add", Name: "old"})
	b, _ := os.ReadFile(filepath.Join(home, "config.json"))
	if strings.Count(string(b), `"headless"`) != 1 {
		t.Fatalf("config.json: %s", b)
	}

	got := map[string]*bool{}
	for _, in := range call(ProfileParams{Action: "list"}).([]ProfileInfo) {
		got[in.Name] = in.LaunchHeadless
	}
	for name, want := range map[string]*bool{"bot": bp(true), "old": bp(false), "default": bp(false), "att": nil, "chrome": nil} {
		if g := got[name]; (g == nil) != (want == nil) || (g != nil && *g != *want) {
			t.Errorf("list %s launchHeadless = %v, want %v", name, g, want)
		}
	}
	cur := call(ProfileParams{Action: "current", Name: "bot"}).(ProfileInfo)
	if cur.Headless == nil || !*cur.Headless || cur.LaunchHeadless == nil || !*cur.LaunchHeadless {
		t.Fatalf("current: %+v", cur)
	}
	j, _ := json.Marshal(cur)
	if !strings.Contains(string(j), `"headless":true`) || !strings.Contains(string(j), `"launchHeadless":true`) {
		t.Fatalf("current JSON: %s", j)
	}
}
