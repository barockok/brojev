// Package profile manages named Chrome profiles brojev can drive, stored in
// <home>/config.json. Built-ins: "default" (dedicated <home>/profile) and
// "chrome" (the user's real Chrome data dir, attach mode).
//
// A profile may set "headless": true or false to override the engine-wide
// default (brojev daemon --headless, BROJEV_HEADLESS, embed.Config.Headless)
// for the Chrome brojev launches on it; absent means the engine default. An
// attach-mode profile joins a Chrome that is already running, so its
// headless setting is ignored.
package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
)

type Profile struct {
	Name string `json:"name"`
	// Dir is the Chrome user data dir (--user-data-dir).
	Dir string `json:"dir"`
	// ChromeProfile selects a person inside Dir (--profile-directory),
	// e.g. "Default" or "Profile 3". Empty uses Chrome's last used one.
	ChromeProfile string `json:"chromeProfile,omitempty"`
	// Attach connects through chrome://inspect remote debugging instead of
	// a debug-port launch. Required for Chrome's default data dir.
	Attach bool `json:"attach,omitempty"`
	// Headless overrides the engine-wide headless default for the Chrome
	// launched on this profile: nil (absent) uses the default. It applies
	// when brojev launches that Chrome; one already running keeps its mode.
	// Always nil on an attach-mode profile (see Effective).
	Headless *bool `json:"headless,omitempty"`
	// ShowCursor draws a visible artificial pointer in the page while the
	// agent acts, so the owner watching a headed window can follow along
	// (package page, cursor.go). nil uses the engine default (off). It has no
	// effect on a headless Chrome. Unlike Headless it is kept in attach mode:
	// the user's real Chrome is a window someone may be watching.
	ShowCursor *bool `json:"show_cursor,omitempty"`
	// Chrome is the browser binary for this profile (any Chromium-based
	// browser), overriding $BROJEV_CHROME and the usual install locations.
	// ChromeArgs are extra flags for it, added after $BROJEV_CHROME_ARGS.
	// Both are read from config.json, which the owner or an embedding
	// program writes; the profile tool never sets them, and an agent that
	// adds a profile again keeps them. They apply when brojev launches the
	// Chrome; one already running keeps its flags. An attach-mode profile
	// joins a running Chrome, so both are dropped there (see effective).
	Chrome     string   `json:"chrome,omitempty"`
	ChromeArgs []string `json:"chrome_args,omitempty"`
	Builtin    bool     `json:"builtin,omitempty"`
}

// reservedFlags are the Chrome flags brojev sets itself. A profile's
// chrome_args cannot set them: a second --user-data-dir or debugging flag
// would point the launch at another data dir or expose the debug port, and
// headless is the profile's own headless setting.
var reservedFlags = []string{"--user-data-dir", "--profile-directory", "--remote-debugging-port",
	"--remote-debugging-pipe", "--remote-debugging-address", "--remote-allow-origins", "--headless"}

// CheckLaunch checks the profile's own launch settings: Chrome, when set,
// is an absolute path to an executable file, and ChromeArgs are flags that
// do not touch what brojev sets itself.
func (p Profile) CheckLaunch() error {
	if p.Chrome != "" {
		if !filepath.IsAbs(p.Chrome) {
			return fmt.Errorf("profile %q: chrome %q must be an absolute path", p.Name, p.Chrome)
		}
		st, err := os.Stat(p.Chrome)
		if err != nil {
			return fmt.Errorf("profile %q: chrome: %w", p.Name, err)
		}
		if st.IsDir() || st.Mode().Perm()&0o111 == 0 {
			return fmt.Errorf("profile %q: chrome %s is not an executable file", p.Name, p.Chrome)
		}
	}
	for _, a := range p.ChromeArgs {
		if !strings.HasPrefix(a, "--") {
			return fmt.Errorf("profile %q: chrome_args entry %q is not a --flag", p.Name, a)
		}
		name, _, _ := strings.Cut(a, "=")
		for _, r := range reservedFlags {
			if name == r {
				return fmt.Errorf("profile %q: chrome_args cannot set %s, which brojev sets itself", p.Name, r)
			}
		}
	}
	return nil
}

// CursorOr reports whether the pointer overlay is wanted on p, given the
// engine-wide default def: p.ShowCursor when set, else def.
func (p Profile) CursorOr(def bool) bool {
	if p.ShowCursor != nil {
		return *p.ShowCursor
	}
	return def
}

// HeadlessOr reports whether Chrome on p launches headless, given the
// engine-wide default def: p.Headless when set, else def. Attach mode never
// launches with a debug port, so it keeps def as before.
func (p Profile) HeadlessOr(def bool) bool {
	if p.Headless != nil && !p.Attach {
		return *p.Headless
	}
	return def
}

// effective drops settings that do not apply: headless on an attach-mode
// profile (it joins an already running Chrome).
func (p Profile) effective() Profile {
	if p.Attach {
		p.Headless = nil
		p.Chrome, p.ChromeArgs = "", nil
	}
	return p
}

type Config struct {
	Active   string             `json:"active,omitempty"`
	Profiles map[string]Profile `json:"profiles,omitempty"`
}

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// ChromeDataDir is the user's real Chrome data dir on this OS.
func ChromeDataDir() string {
	h, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(h, "Library", "Application Support", "Google", "Chrome")
	case "windows":
		return filepath.Join(os.Getenv("LOCALAPPDATA"), "Google", "Chrome", "User Data")
	}
	return filepath.Join(h, ".config", "google-chrome")
}

func builtins(home string) map[string]Profile {
	return map[string]Profile{
		"default": {Name: "default", Dir: filepath.Join(home, "profile"), Builtin: true},
		"chrome":  {Name: "chrome", Dir: ChromeDataDir(), Attach: true, Builtin: true},
	}
}

func path(home string) string { return filepath.Join(home, "config.json") }

func Load(home string) (*Config, error) {
	c := &Config{Profiles: map[string]Profile{}}
	b, err := os.ReadFile(path(home))
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("profile: %s: %w", path(home), err)
	}
	if c.Profiles == nil {
		c.Profiles = map[string]Profile{}
	}
	return c, nil
}

func (c *Config) Save(home string) error {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	tmp := path(home) + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path(home))
}

// All returns built-ins merged with user profiles (a user profile may
// override a built-in's chromeProfile/attach/headless but not its dir: a
// dir in such an entry is ignored), sorted.
func (c *Config) All(home string) []Profile {
	m := builtins(home)
	for k, p := range c.Profiles {
		if b, ok := m[k]; ok { // overrides of a built-in: sub-profile, attach and headless only
			b.ChromeProfile = p.ChromeProfile
			if k != "chrome" { // the real Chrome dir always needs attach
				b.Attach = p.Attach
			}
			b.Headless = p.Headless
			b.ShowCursor = p.ShowCursor
			b.Chrome, b.ChromeArgs = p.Chrome, p.ChromeArgs
			m[k] = b
			continue
		}
		p.Name = k
		m[k] = p
	}
	out := make([]Profile, 0, len(m))
	for _, p := range m {
		out = append(out, p.effective())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (c *Config) Get(home, name string) (Profile, bool) {
	for _, p := range c.All(home) {
		if p.Name == name {
			return p, true
		}
	}
	return Profile{}, false
}

// Active resolves the profile to drive: $BROJEV_PROFILE (a dir, ad hoc)
// wins, then the configured active name, then "default".
func Active(home string) (Profile, error) {
	if d := os.Getenv("BROJEV_PROFILE"); d != "" {
		return Profile{Name: "env:BROJEV_PROFILE", Dir: d, ChromeProfile: os.Getenv("BROJEV_CHROME_PROFILE"), Attach: os.Getenv("BROJEV_ATTACH") == "1"}, nil
	}
	c, err := Load(home)
	if err != nil {
		return Profile{}, err
	}
	name := c.Active
	if name == "" {
		name = "default"
	}
	p, ok := c.Get(home, name)
	if !ok {
		return Profile{}, fmt.Errorf("active profile %q no longer exists; run: brojev profile use default", name)
	}
	if os.Getenv("BROJEV_ATTACH") == "1" {
		p.Attach = true
	}
	return p.effective(), nil
}

// Resolve returns the profile a session asked for by name; an empty name is
// the active one. A daemon started with $BROJEV_PROFILE drives that single
// ad hoc profile, so nothing can be chosen by name there.
func Resolve(home, name string) (Profile, error) {
	if name == "" {
		return Active(home)
	}
	if os.Getenv("BROJEV_PROFILE") != "" {
		return Profile{}, fmt.Errorf("profile %q: BROJEV_PROFILE is set in the daemon environment, so it drives that one profile only", name)
	}
	c, err := Load(home)
	if err != nil {
		return Profile{}, err
	}
	p, ok := c.Get(home, name)
	if !ok {
		var names []string
		for _, k := range c.All(home) {
			names = append(names, k.Name)
		}
		return Profile{}, fmt.Errorf("no profile %q (known: %s); add it with the profile tool", name, strings.Join(names, ", "))
	}
	if os.Getenv("BROJEV_ATTACH") == "1" {
		p.Attach = true
	}
	return p.effective(), nil
}

// Add creates or updates a named profile. An empty dir means a new
// dedicated data dir at <home>/profiles/<name>. A headless setting on an
// attach-mode profile is dropped (attach joins a running Chrome); the
// returned profile shows what was stored.
func (c *Config) Add(home string, p Profile) (Profile, error) {
	if !nameRe.MatchString(p.Name) {
		return Profile{}, fmt.Errorf("profile name %q: use lowercase letters, digits, - or _ (max 32)", p.Name)
	}
	if b, ok := builtins(home)[p.Name]; ok {
		if p.Dir != "" && p.Dir != b.Dir {
			return Profile{}, fmt.Errorf("%q is built in; its dir cannot change (add a new name instead)", p.Name)
		}
		o := Profile{ChromeProfile: p.ChromeProfile, Attach: p.Attach, Headless: p.Headless, ShowCursor: p.ShowCursor}
		if old, ok := c.Profiles[p.Name]; ok {
			o.Chrome, o.ChromeArgs = old.Chrome, old.ChromeArgs // owner-set launch settings stay
		}
		if p.Name == "chrome" {
			o.Headless = nil // always attach mode
		}
		c.Profiles[p.Name] = o.effective()
		got, _ := c.Get(home, p.Name)
		return got, nil
	}
	if p.Dir == "" {
		p.Dir = filepath.Join(home, "profiles", p.Name)
	}
	abs, err := filepath.Abs(expand(p.Dir))
	if err != nil {
		return Profile{}, err
	}
	p.Dir = abs
	if filepath.Clean(abs) == filepath.Clean(ChromeDataDir()) {
		p.Attach = true // Chrome 136+ ignores --remote-debugging-port here
	}
	if p.ChromeProfile != "" {
		if subs, err := ChromeProfiles(abs); err == nil && len(subs) > 0 && !hasSub(subs, p.ChromeProfile) {
			return Profile{}, fmt.Errorf("no Chrome profile %q in %s; known: %s", p.ChromeProfile, abs, describeSubs(subs))
		}
	}
	p.Builtin = false
	if old, ok := c.Profiles[p.Name]; ok && p.Chrome == "" && p.ChromeArgs == nil {
		p.Chrome, p.ChromeArgs = old.Chrome, old.ChromeArgs // owner-set launch settings stay
	}
	p = p.effective()
	stored := p
	stored.Name = ""
	c.Profiles[p.Name] = stored
	return p, nil
}

func (c *Config) Remove(name string) error {
	if name == "default" || name == "chrome" {
		if _, ok := c.Profiles[name]; ok {
			delete(c.Profiles, name) // drop overrides only
			return nil
		}
		return fmt.Errorf("%q is built in and cannot be removed", name)
	}
	if _, ok := c.Profiles[name]; !ok {
		return fmt.Errorf("no profile %q", name)
	}
	delete(c.Profiles, name)
	if c.Active == name {
		c.Active = ""
	}
	return nil
}

func expand(p string) string {
	if strings.HasPrefix(p, "~/") {
		h, _ := os.UserHomeDir()
		return filepath.Join(h, p[2:])
	}
	return p
}

// Sub is a person inside a Chrome data dir.
type Sub struct {
	Directory string `json:"directory"` // "Default", "Profile 3"
	Name      string `json:"name"`      // display name
	Email     string `json:"email,omitempty"`
	LastUsed  bool   `json:"lastUsed,omitempty"`
}

// ChromeProfiles lists the people in a Chrome data dir from its Local State.
func ChromeProfiles(dir string) ([]Sub, error) {
	b, err := os.ReadFile(filepath.Join(dir, "Local State"))
	if err != nil {
		return nil, err
	}
	var ls struct {
		Profile struct {
			LastUsed  string `json:"last_used"`
			InfoCache map[string]struct {
				Name     string `json:"name"`
				UserName string `json:"user_name"`
			} `json:"info_cache"`
		} `json:"profile"`
	}
	if err := json.Unmarshal(b, &ls); err != nil {
		return nil, err
	}
	var out []Sub
	for d, v := range ls.Profile.InfoCache {
		out = append(out, Sub{Directory: d, Name: v.Name, Email: v.UserName, LastUsed: d == ls.Profile.LastUsed})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Directory < out[j].Directory })
	return out, nil
}

func hasSub(subs []Sub, d string) bool {
	for _, s := range subs {
		if s.Directory == d {
			return true
		}
	}
	return false
}

func describeSubs(subs []Sub) string {
	var parts []string
	for _, s := range subs {
		parts = append(parts, fmt.Sprintf("%q (%s)", s.Directory, s.Name))
	}
	return strings.Join(parts, ", ")
}
