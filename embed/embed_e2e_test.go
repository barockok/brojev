package embed

// End-to-end in-process: MCP client -> embedded engine -> headless Chrome,
// with no daemon socket and no child brojev process.
// Run: BROJEV_E2E=1 go test ./embed/

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestEmbedEndToEnd(t *testing.T) {
	if os.Getenv("BROJEV_E2E") != "1" {
		t.Skip("set BROJEV_E2E=1")
	}
	isolate(t)
	home := t.TempDir()
	// A key file in Home must not be read by an embedded engine.
	if err := os.WriteFile(filepath.Join(home, "env"), []byte("OPENROUTER_API_KEY=from-the-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	e := start(t, Config{Home: home, Headless: true})
	t.Cleanup(func() {
		// Chrome outlives the engine by design; the test cleans it up.
		e.Close(context.Background())
		exec.Command("pkill", "-f", "user-data-dir="+home).Run()
		for i := 0; i < 50 && exec.Command("pgrep", "-f", "user-data-dir="+home).Run() == nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
	})

	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<title>embedded</title><input aria-label="Query"><button onclick="out.textContent='got '+document.querySelector('input').value">Go</button><p id=out></p>`)
	}))
	defer site.Close()

	ct, st := mcp.NewInMemoryTransports()
	go e.MCPServer("test").Run(ctx, st)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	callText := func(name string, args map[string]any) string {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				b.WriteString(tc.Text)
			}
		}
		if res.IsError {
			t.Fatalf("%s failed: %s", name, b.String())
		}
		return b.String()
	}
	ref := func(snap, needle string) string {
		for _, l := range strings.Split(snap, "\n") {
			if strings.Contains(l, needle) && strings.HasPrefix(l, "[") {
				return strings.Trim(strings.Fields(l)[0], "[]")
			}
		}
		t.Fatalf("no %q in\n%s", needle, snap)
		return ""
	}

	snap := callText("navigate", map[string]any{"session": "w", "url": site.URL})
	if !strings.Contains(snap, `textbox "Query"`) || !strings.Contains(snap, `button "Go"`) {
		t.Fatalf("navigate snapshot:\n%s", snap)
	}
	callText("type", map[string]any{"session": "w", "ref": ref(snap, `"Query"`), "text": "brojev", "snapshot": false})
	callText("click", map[string]any{"session": "w", "ref": ref(snap, `"Go"`), "snapshot": false})
	if snap = callText("snapshot", map[string]any{"session": "w"}); !strings.Contains(snap, "got brojev") {
		t.Fatalf("snapshot after click:\n%s", snap)
	}
	// The screenshot tool reads the file the engine wrote under Home.
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "screenshot", Arguments: map[string]any{"session": "w"}})
	if err != nil || res.IsError {
		t.Fatalf("screenshot: %v %+v", err, res)
	}
	if img, ok := res.Content[0].(*mcp.ImageContent); !ok || len(img.Data) < 1000 {
		t.Fatalf("screenshot content: %T", res.Content[0])
	}

	// Do gives the structured result of the same engine and session.
	raw, err := e.Do(ctx, "test", "eval", json.RawMessage(`{"session":"w","js":"out.textContent"}`))
	if err != nil || !strings.Contains(string(raw), "got brojev") {
		t.Fatalf("Do eval: %s %v", raw, err)
	}

	// run reaches the Jev step and reports the missing key: the env file in
	// Home was not loaded.
	if res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "run", Arguments: map[string]any{"session": "w", "goal": "click Go"}}); err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "no API key") {
		t.Fatalf("run without a key: %+v", res.Content[0])
	}
	if v := os.Getenv("OPENROUTER_API_KEY"); v != "" {
		t.Fatalf("the Home env file was loaded: OPENROUTER_API_KEY=%q", v)
	}

	var sess *Session
	for _, s := range e.Sessions() {
		if s.Key == "test#w" {
			sess = &s
		}
	}
	if sess == nil || sess.Base != "test" || sess.Name != "w" || sess.Profile != "default" || sess.Tabs != 1 || time.Since(sess.LastUsed) > time.Minute {
		t.Fatalf("sessions: %+v", e.Sessions())
	}

	tabsOpen := func() int {
		raw, err := e.Do(ctx, "", "status", nil)
		if err != nil {
			t.Fatal(err)
		}
		var st struct {
			Tabs int `json:"tabs"`
		}
		json.Unmarshal(raw, &st)
		return st.Tabs
	}
	before := tabsOpen()
	if err := e.CloseSession(ctx, "test#w"); err != nil {
		t.Fatal(err)
	}
	for _, s := range e.Sessions() {
		if s.Key == "test#w" {
			t.Fatalf("session still listed after CloseSession: %+v", s)
		}
	}
	if after := tabsOpen(); after != before-1 {
		t.Fatalf("tabs %d -> %d, want the session's tab closed", before, after)
	}
}

// An embedder restarts (Close, then Start on the same home) while Chrome
// keeps running: with KeepSessions the named session gets its tab back,
// the same target, and can act on it.
func TestEmbedKeepSessionsAcrossRestart(t *testing.T) {
	if os.Getenv("BROJEV_E2E") != "1" {
		t.Skip("set BROJEV_E2E=1")
	}
	isolate(t)
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	t.Cleanup(func() {
		exec.Command("pkill", "-f", "user-data-dir="+home).Run()
		for i := 0; i < 50 && exec.Command("pgrep", "-f", "user-data-dir="+home).Run() == nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
	})
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<title>kept</title><button onclick="out.textContent='clicked'">Go</button><p id=out></p>`)
	}))
	defer site.Close()

	type tab struct {
		TargetID string `json:"targetId"`
		URL      string `json:"url"`
		Current  bool   `json:"current"`
	}
	tabs := func(e *Engine) []tab {
		t.Helper()
		raw, err := e.Do(ctx, "agent", "tabs", json.RawMessage(`{"session":"w"}`))
		if err != nil {
			t.Fatal(err)
		}
		var out []tab
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	e1, err := Start(ctx, Config{Home: home, Headless: true, KeepSessions: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e1.Do(ctx, "agent", "navigate", json.RawMessage(`{"session":"w","url":"`+site.URL+`"}`)); err != nil {
		t.Fatal(err)
	}
	before := tabs(e1)
	if len(before) != 1 {
		t.Fatalf("tabs before restart: %+v", before)
	}
	if err := e1.Close(ctx); err != nil {
		t.Fatal(err)
	}

	e2 := start(t, Config{Home: home, Headless: true, KeepSessions: true})
	after := tabs(e2)
	if len(after) != 1 || after[0].TargetID != before[0].TargetID || !after[0].Current {
		t.Fatalf("tabs after restart: %+v, want %+v", after, before)
	}
	raw, err := e2.Do(ctx, "agent", "snapshot", json.RawMessage(`{"session":"w"}`))
	if err != nil || !strings.Contains(string(raw), `button \"Go\"`) {
		t.Fatalf("snapshot after restart: %s %v", raw, err)
	}
	var snap struct {
		Text string `json:"text"`
	}
	json.Unmarshal(raw, &snap)
	ref := ""
	for _, l := range strings.Split(snap.Text, "\n") {
		if strings.Contains(l, `button "Go"`) {
			ref = strings.Trim(strings.Fields(l)[0], "[]")
		}
	}
	if _, err := e2.Do(ctx, "agent", "click", json.RawMessage(`{"session":"w","ref":"`+ref+`"}`)); err != nil {
		t.Fatal(err)
	}
	raw, err = e2.Do(ctx, "agent", "eval", json.RawMessage(`{"session":"w","js":"out.textContent"}`))
	if err != nil || !strings.Contains(string(raw), "clicked") {
		t.Fatalf("eval after restart: %s %v", raw, err)
	}
	// The tab is the session's: the shared default window does not see it.
	raw, _ = e2.Do(ctx, "agent", "tabs", nil)
	if strings.Contains(string(raw), before[0].TargetID) {
		t.Fatalf("the restored tab is visible outside its session: %s", raw)
	}
	var found bool
	for _, s := range e2.Sessions() {
		found = found || (s.Key == "agent#w" && s.Tabs == 1)
	}
	if !found {
		t.Fatalf("sessions: %+v", e2.Sessions())
	}
}
