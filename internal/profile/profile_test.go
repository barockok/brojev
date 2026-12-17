package profile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultsAddUseRemove(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BROJEV_PROFILE", "")
	t.Setenv("BROJEV_ATTACH", "")

	p, err := Active(home)
	if err != nil || p.Name != "default" || p.Dir != filepath.Join(home, "profile") || p.Attach {
		t.Fatalf("default active: %+v %v", p, err)
	}
	c, _ := Load(home)
	if ch, ok := c.Get(home, "chrome"); !ok || !ch.Attach || ch.Dir != ChromeDataDir() {
		t.Fatalf("chrome built-in: %+v", ch)
	}

	work, err := c.Add(home, Profile{Name: "work"})
	if err != nil || work.Dir != filepath.Join(home, "profiles", "work") {
		t.Fatalf("add: %+v %v", work, err)
	}
	c.Active = "work"
	if err := c.Save(home); err != nil {
		t.Fatal(err)
	}
	if p, _ := Active(home); p.Name != "work" || p.Dir != work.Dir {
		t.Fatalf("active after use: %+v", p)
	}
	if fi, err := os.Stat(filepath.Join(home, "config.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("config perms: %v %v", fi.Mode(), err)
	}

	c, _ = Load(home)
	if err := c.Remove("work"); err != nil || c.Active != "" {
		t.Fatalf("remove: %v active=%q", err, c.Active)
	}
	if err := c.Remove("default"); err == nil {
		t.Fatal("built-in must not be removable")
	}
	if _, err := c.Add(home, Profile{Name: "Bad Name"}); err == nil {
		t.Fatal("bad name accepted")
	}
	if _, err := c.Add(home, Profile{Name: "default", Dir: "/elsewhere"}); err == nil {
		t.Fatal("built-in dir change accepted")
	}
}

func TestRealChromeDirForcesAttach(t *testing.T) {
	home := t.TempDir()
	c, _ := Load(home)
	p, err := c.Add(home, Profile{Name: "mine", Dir: ChromeDataDir()})
	if err != nil && !strings.Contains(err.Error(), "no Chrome profile") {
		t.Fatal(err)
	}
	if err == nil && !p.Attach {
		t.Fatal("real Chrome dir must use attach")
	}
}

func TestChromeSubProfiles(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Local State"), []byte(`{"profile":{"last_used":"Profile 3","info_cache":{
		"Default":{"name":"Personal","user_name":"me@example.com"},"Profile 3":{"name":"Work","user_name":"me@work.com"}}}}`), 0o600)
	subs, err := ChromeProfiles(dir)
	if err != nil || len(subs) != 2 || subs[1].Directory != "Profile 3" || !subs[1].LastUsed || subs[0].Email != "me@example.com" {
		t.Fatalf("subs: %+v %v", subs, err)
	}
	home := t.TempDir()
	c, _ := Load(home)
	if _, err := c.Add(home, Profile{Name: "w", Dir: dir, ChromeProfile: "Profile 9"}); err == nil || !strings.Contains(err.Error(), `"Profile 3" (Work)`) {
		t.Fatalf("unknown sub-profile should list known ones: %v", err)
	}
	if p, err := c.Add(home, Profile{Name: "w", Dir: dir, ChromeProfile: "Profile 3"}); err != nil || p.ChromeProfile != "Profile 3" {
		t.Fatalf("valid sub-profile: %+v %v", p, err)
	}
}

func TestEnvOverride(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BROJEV_PROFILE", "/tmp/x")
	t.Setenv("BROJEV_CHROME_PROFILE", "Profile 2")
	t.Setenv("BROJEV_ATTACH", "1")
	p, err := Active(home)
	if err != nil || p.Dir != "/tmp/x" || p.ChromeProfile != "Profile 2" || !p.Attach {
		t.Fatalf("env override: %+v %v", p, err)
	}
}

func TestResolve(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BROJEV_PROFILE", "")
	t.Setenv("BROJEV_ATTACH", "")
	c, _ := Load(home)
	if _, err := c.Add(home, Profile{Name: "work"}); err != nil {
		t.Fatal(err)
	}
	if err := c.Save(home); err != nil {
		t.Fatal(err)
	}

	// No name: the active profile.
	if p, err := Resolve(home, ""); err != nil || p.Name != "default" {
		t.Fatalf("resolve default: %+v %v", p, err)
	}
	// A name picks that profile whatever is active.
	if p, err := Resolve(home, "work"); err != nil || p.Name != "work" || p.Dir != filepath.Join(home, "profiles", "work") {
		t.Fatalf("resolve work: %+v %v", p, err)
	}
	// Unknown names list what exists.
	_, err := Resolve(home, "nope")
	if err == nil || !strings.Contains(err.Error(), "work") || !strings.Contains(err.Error(), "default") {
		t.Fatalf("resolve unknown: %v", err)
	}
	// An ad hoc daemon-wide profile leaves nothing to choose.
	t.Setenv("BROJEV_PROFILE", filepath.Join(home, "adhoc"))
	if p, err := Resolve(home, ""); err != nil || p.Name != "env:BROJEV_PROFILE" {
		t.Fatalf("resolve env: %+v %v", p, err)
	}
	if _, err := Resolve(home, "work"); err == nil || !strings.Contains(err.Error(), "BROJEV_PROFILE") {
		t.Fatalf("resolve by name under BROJEV_PROFILE: %v", err)
	}
}

func TestHeadlessConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BROJEV_PROFILE", "")
	t.Setenv("BROJEV_ATTACH", "")
	cfg := `{
  "active": "default",
  "profiles": {
    "default": {"headless": false},
    "ig-ai":   {"dir": "` + filepath.Join(home, "ig") + `", "headless": true},
    "plain":   {"dir": "` + filepath.Join(home, "plain") + `"},
    "zidni":   {"dir": "` + filepath.Join(home, "z") + `", "attach": true, "headless": true},
    "chrome":  {"headless": true}
  }
}`
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		want *bool // stored setting after resolve
		eff  [2]bool
	}{
		{"default", ptr(false), [2]bool{false, false}},
		{"ig-ai", ptr(true), [2]bool{true, true}},
		{"plain", nil, [2]bool{false, true}},
		{"zidni", nil, [2]bool{false, true}}, // attach: ignored
		{"chrome", nil, [2]bool{false, true}},
	} {
		p, err := Resolve(home, tc.name)
		if err != nil {
			t.Fatal(err)
		}
		if (p.Headless == nil) != (tc.want == nil) || (p.Headless != nil && *p.Headless != *tc.want) {
			t.Errorf("%s: headless = %v, want %v", tc.name, p.Headless, tc.want)
		}
		if got := [2]bool{p.HeadlessOr(false), p.HeadlessOr(true)}; got != tc.eff {
			t.Errorf("%s: effective = %v, want %v", tc.name, got, tc.eff)
		}
	}
	// The built-in default keeps its dir and gains the setting.
	if p, _ := Active(home); p.Dir != filepath.Join(home, "profile") || !p.Builtin || p.Headless == nil || *p.Headless {
		t.Fatalf("built-in default override: %+v", p)
	}
	// BROJEV_ATTACH forces attach, which drops headless.
	t.Setenv("BROJEV_ATTACH", "1")
	if p, _ := Resolve(home, "ig-ai"); p.Headless != nil {
		t.Fatalf("attach via env kept headless: %+v", p)
	}
}

func TestHeadlessAdd(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BROJEV_PROFILE", "")
	t.Setenv("BROJEV_ATTACH", "")
	c, _ := Load(home)
	if p, err := c.Add(home, Profile{Name: "bot", Headless: ptr(true)}); err != nil || p.Headless == nil || !*p.Headless {
		t.Fatalf("add headless: %+v %v", p, err)
	}
	if p, err := c.Add(home, Profile{Name: "default", Headless: ptr(true)}); err != nil || p.Headless == nil || !*p.Headless || !p.Builtin {
		t.Fatalf("add default headless: %+v %v", p, err)
	}
	if p, err := c.Add(home, Profile{Name: "att", Attach: true, Headless: ptr(true)}); err != nil || p.Headless != nil {
		t.Fatalf("attach must drop headless: %+v %v", p, err)
	}
	if err := c.Save(home); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(home, "config.json"))
	s := string(b)
	if strings.Count(s, `"headless": true`) != 2 {
		t.Fatalf("stored config: %s", s)
	}
	// Absent stays absent: old configs round-trip unchanged.
	c2, _ := Load(home)
	c2.Add(home, Profile{Name: "old"})
	c2.Save(home)
	b, _ = os.ReadFile(filepath.Join(home, "config.json"))
	if strings.Count(string(b), `"headless"`) != 2 {
		t.Fatalf("absent headless written: %s", b)
	}
}

func ptr(b bool) *bool { return &b }

func tp(b bool) *bool { return &b }

// TestShowCursorConfig: a profile's "show_cursor" is read from config.json
// (also on the built-ins), CursorOr falls back to the engine default when it
// is absent, and unlike headless it is kept in attach mode (the user's real
// Chrome is a headed window the owner may watch).
func TestShowCursorConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BROJEV_PROFILE", "")
	t.Setenv("BROJEV_ATTACH", "")
	cfg := `{"profiles": {
  "default": {"show_cursor": true},
  "on":  {"dir": "` + filepath.Join(home, "on") + `", "show_cursor": true},
  "off": {"dir": "` + filepath.Join(home, "off") + `", "show_cursor": false},
  "att": {"dir": "` + filepath.Join(home, "att") + `", "attach": true, "show_cursor": true},
  "none": {"dir": "` + filepath.Join(home, "none") + `"}
}}`
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		def  bool
		want bool
	}{
		{"default", false, true}, {"on", false, true}, {"off", true, false},
		{"att", false, true}, {"none", false, false}, {"none", true, true}, {"chrome", true, true},
	} {
		p, ok := c.Get(home, tc.name)
		if !ok {
			t.Fatalf("no profile %s", tc.name)
		}
		if got := p.CursorOr(tc.def); got != tc.want {
			t.Errorf("%s CursorOr(%v) = %v, want %v", tc.name, tc.def, got, tc.want)
		}
	}
	if p, err := Resolve(home, "on"); err != nil || p.ShowCursor == nil || !*p.ShowCursor {
		t.Fatalf("resolve: %+v %v", p, err)
	}
}

// TestShowCursorAdd: add stores the setting (also on built-ins), and an
// absent setting writes no key.
func TestShowCursorAdd(t *testing.T) {
	home := t.TempDir()
	c, _ := Load(home)
	p, err := c.Add(home, Profile{Name: "w", ShowCursor: tp(true)})
	if err != nil || p.ShowCursor == nil || !*p.ShowCursor {
		t.Fatalf("add: %+v %v", p, err)
	}
	if _, err := c.Add(home, Profile{Name: "default", ShowCursor: tp(true)}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Add(home, Profile{Name: "plain"}); err != nil {
		t.Fatal(err)
	}
	if err := c.Save(home); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(home, "config.json"))
	if n := strings.Count(string(b), `"show_cursor"`); n != 2 {
		t.Fatalf("config.json has %d show_cursor keys: %s", n, b)
	}
	c, _ = Load(home)
	if d, _ := c.Get(home, "default"); !d.CursorOr(false) {
		t.Fatalf("builtin default lost show_cursor: %+v", d)
	}
}

// chrome and chrome_args come from config.json: an agent that adds the
// profile again keeps them, an attach-mode profile drops them, and a
// built-in default may set them.
func TestLaunchSettings(t *testing.T) {
	home := t.TempDir()
	c := &Config{Profiles: map[string]Profile{
		"brand-us": {Dir: filepath.Join(home, "us"), Chrome: "/usr/bin/brave-browser", ChromeArgs: []string{"--proxy-server=http://127.0.0.1:8001"}},
		"default":  {ChromeArgs: []string{"--lang=en"}},
		"real":     {Dir: filepath.Join(home, "real"), Attach: true, Chrome: "/usr/bin/x", ChromeArgs: []string{"--a"}},
	}}
	p, _ := c.Get(home, "brand-us")
	if p.Chrome != "/usr/bin/brave-browser" || len(p.ChromeArgs) != 1 {
		t.Errorf("brand-us = %+v", p)
	}
	if d, _ := c.Get(home, "default"); len(d.ChromeArgs) != 1 {
		t.Errorf("default = %+v", d)
	}
	if r, _ := c.Get(home, "real"); r.Chrome != "" || r.ChromeArgs != nil {
		t.Errorf("attach profile keeps launch settings: %+v", r)
	}
	// What the profile tool's add passes: no launch settings.
	got, err := c.Add(home, Profile{Name: "brand-us", Dir: filepath.Join(home, "us")})
	if err != nil || got.Chrome != "/usr/bin/brave-browser" || len(got.ChromeArgs) != 1 {
		t.Errorf("re-add = %+v, %v", got, err)
	}
	got, err = c.Add(home, Profile{Name: "default"})
	if err != nil || len(got.ChromeArgs) != 1 {
		t.Errorf("re-add default = %+v, %v", got, err)
	}
}

func TestCheckLaunch(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "browser")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		p    Profile
		want string
	}{
		{Profile{Name: "a", Chrome: exe, ChromeArgs: []string{"--proxy-server=http://127.0.0.1:8001", "--disable-quic"}}, ""},
		{Profile{Name: "a"}, ""},
		{Profile{Name: "a", Chrome: "brave-browser"}, "absolute path"},
		{Profile{Name: "a", Chrome: filepath.Join(dir, "missing")}, "no such file"},
		{Profile{Name: "a", Chrome: plain}, "not an executable"},
		{Profile{Name: "a", Chrome: dir}, "not an executable"},
		{Profile{Name: "a", ChromeArgs: []string{"proxy"}}, "not a --flag"},
		{Profile{Name: "a", ChromeArgs: []string{"--user-data-dir=/tmp/x"}}, "--user-data-dir"},
		{Profile{Name: "a", ChromeArgs: []string{"--remote-debugging-port=9222"}}, "--remote-debugging-port"},
		{Profile{Name: "a", ChromeArgs: []string{"--remote-debugging-address=0.0.0.0"}}, "--remote-debugging-address"},
		{Profile{Name: "a", ChromeArgs: []string{"--headless=new"}}, "--headless"},
	}
	for _, tt := range tests {
		err := tt.p.CheckLaunch()
		if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
			t.Errorf("%+v: err = %v, want %q", tt.p, err, tt.want)
		}
	}
}
