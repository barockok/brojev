package embed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

// fetch downloads in the page's context: the site sets a cookie on its page
// and serves /file only with it, so a saved file proves the page's cookies
// went along. Covered through Do, the MCP tool and a batch step.
func TestEmbedFetch(t *testing.T) {
	if os.Getenv("BROJEV_E2E") != "1" {
		t.Skip("set BROJEV_E2E=1")
	}
	isolate(t)
	t.Setenv("BROJEV_FETCH_MAX_BYTES", "")
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	e := start(t, Config{Home: home, Headless: true})
	t.Cleanup(func() {
		e.Close(context.Background())
		exec.Command("pkill", "-f", "user-data-dir="+home).Run()
		for i := 0; i < 50 && exec.Command("pgrep", "-f", "user-data-dir="+home).Run() == nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
	})

	body := make([]byte, 3<<20+777)
	for i := range body {
		body[i] = byte(i * 31)
	}
	sum := sha256.Sum256(body)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			http.SetCookie(w, &http.Cookie{Name: "tok", Value: "s3cret", Path: "/"})
			w.Write([]byte("<title>home</title><p>logged in</p>"))
		case "/report":
			if c, err := r.Cookie("tok"); err != nil || c.Value != "s3cret" {
				http.Error(w, "no cookie", http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/pdf")
			w.Write(body)
		default:
			http.NotFound(w, r)
		}
	}))
	defer site.Close()

	do := func(method string, params map[string]any) (json.RawMessage, error) {
		params["session"] = "f"
		b, _ := json.Marshal(params)
		return e.Do(ctx, "fx", method, b)
	}
	if _, err := do("navigate", map[string]any{"url": site.URL + "/"}); err != nil {
		t.Fatal(err)
	}

	var r struct {
		Path, SHA256, MIME, URL, Via, Credentials string
		Size                                      int64
		Status                                    int
	}
	raw, err := do("fetch", map[string]any{"url": site.URL + "/report"})
	if err != nil {
		t.Fatal(err)
	}
	json.Unmarshal(raw, &r)
	if r.Status != 200 || r.Size != int64(len(body)) || r.SHA256 != hex.EncodeToString(sum[:]) || r.MIME != "application/pdf" || r.Via != "network" || r.Credentials != "include" || r.URL != site.URL+"/report" {
		t.Fatalf("fetch: %s", raw)
	}
	if filepath.Dir(r.Path) != filepath.Join(home, "fetched") || filepath.Ext(r.Path) != ".pdf" {
		t.Fatalf("saved at %s", r.Path)
	}
	if got, _ := os.ReadFile(r.Path); len(got) != len(body) {
		t.Fatalf("file has %d bytes", len(got))
	}
	for _, k := range []string{"path", "size", "sha256", "mime", "status", "url", "via", "credentials"} {
		if !strings.Contains(string(raw), `"`+k+`":`) {
			t.Fatalf("result lacks %s: %s", k, raw)
		}
	}

	raw, err = do("fetch", map[string]any{"url": site.URL + "/missing"})
	if err != nil || !strings.Contains(string(raw), `"status":404`) {
		t.Fatalf("404: %s %v", raw, err)
	}
	for _, bad := range []string{"file:///etc/passwd", "javascript:1", "", "ftp://x/y"} {
		if _, err := do("fetch", map[string]any{"url": bad}); err == nil || !strings.Contains(err.Error(), "http") {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	t.Setenv("BROJEV_FETCH_MAX_BYTES", "100000")
	if _, err := do("fetch", map[string]any{"url": site.URL + "/report"}); err == nil || !strings.Contains(err.Error(), "larger than 100000 bytes") {
		t.Fatalf("cap: %v", err)
	}
	os.Unsetenv("BROJEV_FETCH_MAX_BYTES")
	ents, _ := os.ReadDir(filepath.Join(home, "fetched"))
	if len(ents) != 2 { // the report and the 404 body, nothing from the capped one
		t.Fatalf("fetched dir: %v", ents)
	}

	// The MCP tool and a batch step (with a wait delay given as time).
	ct, st := mcp.NewInMemoryTransports()
	go e.MCPServer("fx").Run(ctx, st)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	call := func(name string, args map[string]any) (string, bool) {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return res.Content[0].(*mcp.TextContent).Text, res.IsError
	}
	if out, isErr := call("fetch", map[string]any{"session": "f", "url": site.URL + "/report"}); isErr || !strings.Contains(out, hex.EncodeToString(sum[:])) {
		t.Fatalf("fetch tool: %s", out)
	}
	start := time.Now()
	out, isErr := call("batch", map[string]any{"session": "f", "snapshot": false, "steps": []any{
		map[string]any{"tool": "wait", "args": map[string]any{"time": 300}},
		map[string]any{"tool": "fetch", "args": map[string]any{"url": site.URL + "/report"}},
	}})
	if isErr || !strings.Contains(out, "2. fetch: {") || !strings.Contains(out, hex.EncodeToString(sum[:])) || time.Since(start) < 300*time.Millisecond {
		t.Fatalf("batch: %s", out)
	}
	if out, isErr := call("fetch", map[string]any{"session": "f", "url": "file:///etc/passwd"}); !isErr || !strings.Contains(out, "http") {
		t.Fatalf("fetch tool with a file URL: %s", out)
	}
}
