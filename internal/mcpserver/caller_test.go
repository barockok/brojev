package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fakeCaller records every call and answers from a table, so the MCP layer
// can be tested without a daemon or Chrome.
type fakeCaller struct {
	mu      sync.Mutex
	calls   []fakeCall
	answers map[string]string // method -> JSON reply
}

type fakeCall struct {
	session, method string
	params          map[string]any
}

func (f *fakeCaller) Call(_ context.Context, session, method string, params any) (json.RawMessage, error) {
	b, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	m := map[string]any{}
	_ = json.Unmarshal(b, &m)
	f.mu.Lock()
	f.calls = append(f.calls, fakeCall{session, method, m})
	f.mu.Unlock()
	if a, ok := f.answers[method]; ok {
		return json.RawMessage(a), nil
	}
	return nil, errors.New("fake: no answer for " + method)
}

func (f *fakeCaller) last(t *testing.T) fakeCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		t.Fatal("no calls")
	}
	return f.calls[len(f.calls)-1]
}

func connect(t *testing.T, c Caller, opts Options) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ct, st := mcp.NewInMemoryTransports()
	go NewWithCaller(c, opts).Run(ctx, st)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func callTool(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (*mcp.CallToolResult, string) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return res, b.String()
}

func TestNewWithCallerTools(t *testing.T) {
	f := &fakeCaller{answers: map[string]string{
		"navigate": `{"navigated":true,"url":"http://x/","ms":3,"snapshot":"[e1] button \"Go\""}`,
		"snapshot": `{"text":"page text"}`,
		"eval":     `{"value":42}`,
		"run":      `{"status":"done","steps":[{"op":"CLICK","target":"Go"}],"snapshot":"final"}`,
	}}
	cs := connect(t, f, Options{SessionBase: "embed-1"})

	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) < 21 {
		t.Fatalf("only %d tools", len(tools.Tools))
	}

	_, out := callTool(t, cs, "navigate", map[string]any{"url": "http://x/", "session": "w1"})
	if !strings.Contains(out, "navigated to http://x/") || !strings.Contains(out, `button "Go"`) {
		t.Fatalf("navigate: %s", out)
	}
	c := f.last(t)
	if c.session != "embed-1" || c.method != "navigate" || c.params["session"] != "w1" || c.params["snapshot"] != true {
		t.Fatalf("navigate call: %+v", c)
	}
	if _, ok := c.params["profile"]; ok {
		t.Fatalf("unpinned call got a profile: %+v", c.params)
	}

	if _, out = callTool(t, cs, "snapshot", map[string]any{}); out != "page text" {
		t.Fatalf("snapshot: %q", out)
	}
	if _, out = callTool(t, cs, "eval", map[string]any{"js": "6*7"}); out != `{"value":42}` {
		t.Fatalf("eval: %q", out)
	}
	if _, out = callTool(t, cs, "run", map[string]any{"goal": "click go"}); !strings.Contains(out, "status: done") || !strings.Contains(out, "1. CLICK Go") {
		t.Fatalf("run: %q", out)
	}
	// Engine errors are tool errors, not protocol failures.
	res, out := callTool(t, cs, "click", map[string]any{"ref": "e1"})
	if !res.IsError || !strings.Contains(out, "no answer for click") {
		t.Fatalf("click error: %+v %q", res, out)
	}
}

func TestNewWithCallerPin(t *testing.T) {
	f := &fakeCaller{answers: map[string]string{"navigate": `{"ms":1}`, "profile": `[]`}}
	cs := connect(t, f, Options{SessionBase: "b", Pin: " work "})

	if res, out := callTool(t, cs, "navigate", map[string]any{"url": "x"}); res.IsError {
		t.Fatalf("navigate: %s", out)
	}
	if c := f.last(t); c.params["profile"] != "work" {
		t.Fatalf("pin not applied: %+v", c.params)
	}
	n := len(f.calls)
	res, out := callTool(t, cs, "navigate", map[string]any{"url": "x", "profile": "play"})
	if !res.IsError || !strings.Contains(out, "pinned") || len(f.calls) != n {
		t.Fatalf("pinned override reached the engine: %q (calls %d -> %d)", out, n, len(f.calls))
	}
	if res, out := callTool(t, cs, "profile", map[string]any{"action": "use", "name": "play"}); !res.IsError || !strings.Contains(out, "pinned") {
		t.Fatalf("profile use while pinned: %q", out)
	}
}

// Two servers in one process keep their own session base and pin.
func TestNewWithCallerIndependentServers(t *testing.T) {
	f := &fakeCaller{answers: map[string]string{"snapshot": `{"text":"x"}`}}
	a := connect(t, f, Options{SessionBase: "a", Pin: "work"})
	b := connect(t, f, Options{SessionBase: "b"})
	callTool(t, a, "snapshot", map[string]any{})
	if c := f.last(t); c.session != "a" || c.params["profile"] != "work" {
		t.Fatalf("server a: %+v", c)
	}
	callTool(t, b, "snapshot", map[string]any{})
	if c := f.last(t); c.session != "b" || c.params["profile"] != nil {
		t.Fatalf("server b: %+v", c)
	}
	// An empty base gets a random one, distinct per server.
	r1 := connect(t, f, Options{})
	r2 := connect(t, f, Options{})
	callTool(t, r1, "snapshot", map[string]any{})
	s1 := f.last(t).session
	callTool(t, r2, "snapshot", map[string]any{})
	s2 := f.last(t).session
	if !strings.HasPrefix(s1, "mcp-") || s1 == s2 {
		t.Fatalf("random bases: %q %q", s1, s2)
	}
}

// screenshot reads the file the engine names and returns it as an image.
func TestNewWithCallerScreenshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shot.jpg")
	img := []byte("\xff\xd8\xff fake jpeg")
	if err := os.WriteFile(path, img, 0o600); err != nil {
		t.Fatal(err)
	}
	pj, _ := json.Marshal(map[string]string{"path": path})
	f := &fakeCaller{answers: map[string]string{"screenshot": string(pj)}}
	cs := connect(t, f, Options{SessionBase: "s"})
	res, out := callTool(t, cs, "screenshot", map[string]any{"full": true})
	if res.IsError {
		t.Fatalf("screenshot: %s", out)
	}
	im, ok := res.Content[0].(*mcp.ImageContent)
	if !ok || string(im.Data) != string(img) || im.MIMEType != "image/jpeg" || !strings.Contains(out, path) {
		t.Fatalf("screenshot content: %+v %q", res.Content, out)
	}
	if c := f.last(t); c.params["full"] != true {
		t.Fatalf("screenshot params: %+v", c.params)
	}
	// A path that does not exist is a tool error.
	f.answers["screenshot"] = `{"path":"/nonexistent/shot.jpg"}`
	if res, _ := callTool(t, cs, "screenshot", map[string]any{}); !res.IsError {
		t.Fatal("missing screenshot file was not an error")
	}
}
