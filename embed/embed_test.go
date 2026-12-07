package embed

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// isolate snapshots the variables Start writes, so each test restores them.
func isolate(t *testing.T) {
	t.Helper()
	for _, k := range append(slices.Clone(strayEnv), "BROJEV_HOME", "BROJEV_TEST_EMBED", "TURNSTILE_VISUAL",
		"TYPESAFE_API_KEY", "JEV_API_KEY", "OPENROUTER_API_KEY", "TEXT_MODEL_API_KEY", "JEV_PROVIDER") {
		t.Setenv(k, os.Getenv(k)) // registers the restore
		os.Unsetenv(k)
	}
}

func start(t *testing.T, cfg Config) *Engine {
	t.Helper()
	e, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close(context.Background()) })
	return e
}

func TestStartConfiguresEnv(t *testing.T) {
	isolate(t)
	if _, err := Start(context.Background(), Config{}); err == nil {
		t.Fatal("Start without Home succeeded")
	}
	t.Setenv("BROJEV_CDP_URL", "http://127.0.0.1:1") // stray: must be dropped
	t.Setenv("BROJEV_PIN_PROFILE", "elsewhere")      // stray: must be dropped
	t.Setenv("BROJEV_NO_SPAWN", "1")                 // stray: must be dropped
	t.Setenv("TURNSTILE_VISUAL", "inherited")        // not ours: left alone, then overridden by Env
	t.Setenv("OPENROUTER_API_KEY", "from-the-shell") // not ours: left alone
	home := filepath.Join(t.TempDir(), "h")
	e := start(t, Config{Home: home, Env: map[string]string{
		"BROJEV_TEST_EMBED": "yes",
		"TURNSTILE_VISUAL":  "jev",
		"BROJEV_PROFILE":    "", // named but empty: unset
	}})
	for k, want := range map[string]string{
		"BROJEV_HOME":        home,
		"BROJEV_TEST_EMBED":  "yes",
		"TURNSTILE_VISUAL":   "jev",
		"OPENROUTER_API_KEY": "from-the-shell",
	} {
		if got := os.Getenv(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	for _, k := range []string{"BROJEV_CDP_URL", "BROJEV_PIN_PROFILE", "BROJEV_NO_SPAWN", "BROJEV_PROFILE"} {
		if v, ok := os.LookupEnv(k); ok {
			t.Errorf("%s still set to %q", k, v)
		}
	}
	if st, err := os.Stat(home); err != nil || !st.IsDir() {
		t.Fatalf("home not created: %v", err)
	}

	// One engine per process.
	if _, err := Start(context.Background(), Config{Home: home}); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("second Start: err = %v", err)
	}
	// Close frees the slot, and a closed engine refuses work.
	if err := e.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Do(context.Background(), "", "ping", nil); err == nil {
		t.Fatal("Do after Close succeeded")
	}
	start(t, Config{Home: home})
}

func TestStartRejectsHomeInEnv(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	if _, err := Start(context.Background(), Config{Home: dir, Env: map[string]string{"BROJEV_HOME": filepath.Join(dir, "other")}}); err == nil {
		t.Fatal("conflicting BROJEV_HOME in Env accepted")
	}
}

// Without a browser: requests that need none go through the in-process path,
// both directly and over MCP.
func TestEngineWithoutChrome(t *testing.T) {
	isolate(t)
	ctx := context.Background()
	e := start(t, Config{Home: t.TempDir(), Headless: true})

	raw, err := e.Do(ctx, "", "ping", nil)
	if err != nil || !strings.Contains(string(raw), `"version"`) {
		t.Fatalf("ping: %s %v", raw, err)
	}
	names, err := e.Profiles(ctx)
	if err != nil || !slices.Contains(names, "default") {
		t.Fatalf("profiles: %v %v", names, err)
	}
	if got := e.Sessions(); len(got) != 0 {
		t.Fatalf("sessions before any call: %+v", got)
	}
	if err := e.CloseSession(ctx, "nope"); err == nil {
		t.Fatal("closing an unknown session succeeded")
	}

	ct, st := mcp.NewInMemoryTransports()
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go e.MCPServer("unit").Run(sctx, st)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(sctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	tools, err := cs.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) < 21 {
		t.Fatalf("tools: %v", err)
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "profile", Arguments: map[string]any{"action": "add", "name": "second"}})
	if err != nil || res.IsError {
		t.Fatalf("profile add: %v %+v", err, res)
	}
	if names, _ := e.Profiles(ctx); !slices.Contains(names, "second") {
		t.Fatalf("profile added over MCP is missing: %v", names)
	}
	var list []map[string]any
	raw, _ = e.Do(ctx, "", "profile", json.RawMessage(`{}`))
	if err := json.Unmarshal(raw, &list); err != nil || len(list) < 2 {
		t.Fatalf("profile list: %s %v", raw, err)
	}
}

// TestProfileHeadlessFromConfig: config.json in Home sets headless per
// profile over Config.Headless, as in the package doc example.
func TestProfileHeadlessFromConfig(t *testing.T) {
	isolate(t)
	home := t.TempDir()
	cfg := `{
  "active": "default",
  "profiles": {
    "default": {"headless": false},
    "ig-ai":   {"dir": "` + filepath.Join(home, "profiles", "ig-ai") + `", "headless": true},
    "zidni":   {"dir": "` + filepath.Join(home, "chrome-zidni") + `", "attach": true, "headless": true},
    "work":    {"dir": "` + filepath.Join(home, "profiles", "work") + `"}
  }
}`
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	e := start(t, Config{Home: home, Headless: true})
	raw, err := e.Do(context.Background(), "", "profile", json.RawMessage(`{"action":"list"}`))
	if err != nil {
		t.Fatal(err)
	}
	var list []struct {
		Name           string `json:"name"`
		LaunchHeadless *bool  `json:"launchHeadless"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, p := range list {
		got[p.Name] = "attach"
		if p.LaunchHeadless != nil {
			got[p.Name] = map[bool]string{true: "headless", false: "headed"}[*p.LaunchHeadless]
		}
	}
	want := map[string]string{"default": "headed", "ig-ai": "headless", "zidni": "attach", "work": "headless", "chrome": "attach"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %s, want %s (all: %v)", k, got[k], v, got)
		}
	}
}

// TestProfileShowCursorFromConfig: "show_cursor" in config.json is read per
// profile, and Config.ShowCursor is accepted as the engine default.
func TestProfileShowCursorFromConfig(t *testing.T) {
	isolate(t)
	home := t.TempDir()
	cfg := `{"profiles": {
  "default": {"show_cursor": true},
  "quiet":   {"dir": "` + filepath.Join(home, "profiles", "quiet") + `", "show_cursor": false}
}}`
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	e := start(t, Config{Home: home, ShowCursor: true})
	raw, err := e.Do(context.Background(), "", "profile", json.RawMessage(`{"action":"list"}`))
	if err != nil {
		t.Fatal(err)
	}
	var list []struct {
		Name       string `json:"name"`
		ShowCursor *bool  `json:"show_cursor"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	got := map[string]*bool{}
	for _, p := range list {
		got[p.Name] = p.ShowCursor
	}
	if got["default"] == nil || !*got["default"] || got["quiet"] == nil || *got["quiet"] || got["chrome"] != nil {
		t.Fatalf("show_cursor by profile: %v %v %v", got["default"], got["quiet"], got["chrome"])
	}
}
