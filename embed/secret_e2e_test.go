package embed

// Secret references end to end: MCP client -> embedded engine -> headless
// Chrome, with a resolver and pages on local httptest servers.
// Run: BROJEV_E2E=1 go test ./embed/ -run Secret

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const secretValue = "Zx9-Tr0ub4dor&3-value"

func TestSecretsEndToEnd(t *testing.T) {
	if os.Getenv("BROJEV_E2E") != "1" {
		t.Skip("set BROJEV_E2E=1")
	}
	isolate(t)
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	// Everything the engine logs while the secret is in play.
	var logs bytes.Buffer
	var logMu sync.Mutex
	log.SetOutput(lockedWriter{&logMu, &logs})
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	var mu sync.Mutex
	var reqs []SecretRequest
	e := start(t, Config{Home: home, Headless: true, Secrets: func(_ context.Context, r SecretRequest) (string, error) {
		mu.Lock()
		reqs = append(reqs, r)
		mu.Unlock()
		if strings.HasSuffix(r.Ref, ":fail}}") {
			return "", errors.New("vault says no: not for this page")
		}
		return secretValue, nil
	}})
	t.Cleanup(func() {
		e.Close(context.Background())
		exec.Command("pkill", "-f", "user-data-dir="+home).Run()
		for i := 0; i < 50 && exec.Command("pgrep", "-f", "user-data-dir="+home).Run() == nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
	})

	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		cross := strings.Replace(r.Host, "127.0.0.1", "localhost", 1)
		switch r.URL.Path {
		case "/login":
			fmt.Fprint(w, `<title>login</title><input id=u aria-label="User"><input id=pw type=password aria-label="Password">
<textarea id=ta aria-label="Notes"></textarea><div id=ce contenteditable=true aria-label="Rich"></div><input id=dt type=date aria-label="Day">
<button id=tog type=button onclick="pw.type = pw.type == 'password' ? 'text' : 'password'">Show</button>
<button id=other type=button>Other</button>`)
		case "/frames":
			fmt.Fprintf(w, `<title>frames</title><iframe src="/inner" width=400 height=100></iframe><iframe src="http://%s/inner" width=400 height=100></iframe>`, cross)
		case "/inner":
			fmt.Fprint(w, `<input type=password aria-label="Inner password">`)
		case "/getform":
			fmt.Fprint(w, `<title>get</title><form action=/landed><input name=pw type=password aria-label="GetPw"><button>Send</button></form>`)
		case "/landed":
			fmt.Fprint(w, `<title>landed</title><p>landed with `+r.URL.RawQuery+`</p>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer site.Close()

	ct, st := mcp.NewInMemoryTransports()
	go e.MCPServer("test").Run(ctx, st)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	// seen is everything an agent was told, for the final absence check.
	var seen strings.Builder
	call := func(name string, args map[string]any) (string, bool) {
		t.Helper()
		args["session"] = "w"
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
		// The test's own eval code names the value to check the field; the
		// agent never sees code it did not write, so record only the reply.
		shown := map[string]any{}
		for k, v := range args {
			if k != "js" {
				shown[k] = v
			}
		}
		fmt.Fprintf(&seen, "--- %s %v\n%s\n", name, shown, b.String())
		return b.String(), res.IsError
	}
	ok := func(name string, args map[string]any) string {
		t.Helper()
		out, isErr := call(name, args)
		if isErr {
			t.Fatalf("%s %v failed: %s", name, args, out)
		}
		return out
	}
	refused := func(what, name string, args map[string]any, want string) string {
		t.Helper()
		out, isErr := call(name, args)
		if !isErr || !strings.Contains(out, want) {
			t.Fatalf("%s: want an error containing %q, got error=%v: %s", what, want, isErr, out)
		}
		return out
	}
	refOf := func(snap, needle string) string {
		t.Helper()
		for _, l := range strings.Split(snap, "\n") {
			if strings.Contains(l, needle) && strings.HasPrefix(l, "[") {
				return strings.Trim(strings.Fields(l)[0], "[]")
			}
		}
		t.Fatalf("no %q in\n%s", needle, snap)
		return ""
	}
	evalBool := func(js string) bool {
		t.Helper()
		out := ok("eval", map[string]any{"js": js})
		return strings.Contains(out, "true")
	}
	lastReq := func() SecretRequest {
		mu.Lock()
		defer mu.Unlock()
		if len(reqs) == 0 {
			t.Fatal("the resolver was not called")
		}
		return reqs[len(reqs)-1]
	}
	nReqs := func() int { mu.Lock(); defer mu.Unlock(); return len(reqs) }

	const ref = "{{secret:site/password}}"

	// 1. Main frame: the resolver sees the page, the field takes the value.
	snap := ok("navigate", map[string]any{"url": site.URL + "/login"})
	pw := refOf(snap, `"Password"`)
	out := ok("type", map[string]any{"ref": pw, "text": ref})
	got := lastReq()
	if got.Ref != ref || got.Profile != "default" || got.Session != "test#w" ||
		got.TopURL != site.URL+"/login" || got.FrameURL != got.TopURL || got.Tag != "input" || got.InputType != "password" {
		t.Fatalf("main frame request: %+v", got)
	}
	if !evalBool(`document.getElementById('pw').value === ` + fmt.Sprintf("%q", secretValue)) {
		t.Fatal("the field did not receive the value")
	}
	if !strings.Contains(out, `"Password" value="•`) {
		t.Fatalf("the snapshot after typing does not mask the field:\n%s", out)
	}

	// 2. The page flips the field to plain text (a "show password" toggle):
	//    the snapshot still masks it.
	ok("eval", map[string]any{"js": `document.getElementById('tog').click(), document.getElementById('pw').type`})
	if !evalBool(`document.getElementById('pw').type === 'text'`) {
		t.Fatal("the toggle did not flip the type")
	}
	snap = ok("snapshot", map[string]any{})
	if !strings.Contains(snap, `"Password" value="•`) || !strings.Contains(snap, "textbox") {
		t.Fatalf("snapshot after the type flipped to text:\n%s", snap)
	}

	// 3. A marked field refuses append, key text and copy or cut. The field
	//    is still focused from the type call.
	refused("append", "type", map[string]any{"ref": pw, "text": "more", "append": true}, "holds a typed secret")
	refused("key text", "key", map[string]any{"text": "abc"}, "holds a typed secret")
	refused("key char", "key", map[string]any{"combo": "a"}, "typing, copying or cutting")
	refused("copy", "key", map[string]any{"combo": "ControlOrMeta+C"}, "typing, copying or cutting")
	ok("key", map[string]any{"combo": "Tab"}) // moving on is fine
	if !evalBool(`document.getElementById('pw').value === ` + fmt.Sprintf("%q", secretValue)) {
		t.Fatal("a refused call changed the field")
	}

	// 4. The page can read what it was given, and a copy of the value in a
	//    reply is scrubbed.
	out = ok("eval", map[string]any{"js": `document.getElementById('pw').value`})
	if strings.Contains(out, secretValue) || !strings.Contains(out, "[secret]") {
		t.Fatalf("eval echo not scrubbed: %s", out)
	}

	// 5. A normal type replaces the value and clears the mark; append is then
	//    allowed again.
	ok("type", map[string]any{"ref": pw, "text": "plain1"})
	snap = ok("snapshot", map[string]any{})
	if !strings.Contains(snap, `"Password" value="plain1"`) {
		t.Fatalf("a normal type did not replace and unmask:\n%s", snap)
	}
	ok("type", map[string]any{"ref": pw, "text": "2", "append": true})
	if !evalBool(`document.getElementById('pw').value === 'plain12'`) {
		t.Fatal("append after the mark was cleared did not work")
	}
	// ...and a reference re-marks it.
	ok("type", map[string]any{"ref": pw, "text": ref})
	refused("append after re-mark", "type", map[string]any{"ref": pw, "text": "x", "append": true}, "holds a typed secret")

	// 6. Resolver error: the message is unchanged, nothing is typed.
	ok("type", map[string]any{"ref": refOf(snap, `"User"`), "text": "ada"})
	before := nReqs()
	refused("resolver error", "type", map[string]any{"ref": refOf(snap, `"User"`), "text": "{{secret:fail}}"}, "vault says no: not for this page")
	if nReqs() != before+1 {
		t.Fatal("the resolver was not asked")
	}
	if !evalBool(`document.getElementById('u').value === 'ada'`) {
		t.Fatal("the field changed after the resolver failed")
	}

	// 7. Fields a secret may not go into.
	for name, label := range map[string]string{"date": `"Day"`, "contenteditable": `"Rich"`} {
		n := nReqs()
		refused(name, "type", map[string]any{"ref": refOf(snap, label), "text": ref}, "only be typed into a text input or a textarea")
		if nReqs() != n {
			t.Fatalf("%s: the resolver was asked for a field it may not fill", name)
		}
	}
	ok("type", map[string]any{"ref": refOf(snap, `"Notes"`), "text": ref}) // a textarea is fine
	if lastReq().Tag != "textarea" || lastReq().InputType != "" {
		t.Fatalf("textarea request: %+v", lastReq())
	}

	// 8. Near-misses and references elsewhere: refused, nothing happens.
	n := nReqs()
	refused("near-miss", "type", map[string]any{"ref": pw, "text": "pw " + ref}, "not exactly one reference")
	refused("near-miss spaced", "type", map[string]any{"ref": pw, "text": "{{secret:a b}}"}, "not exactly one reference")
	refused("key text ref", "key", map[string]any{"text": ref}, "only accepted as the text of the type tool")
	refused("dialog", "dialog", map[string]any{"accept": true, "text": ref}, "only accepted as the text of the type tool")
	refused("run", "run", map[string]any{"goal": "log in with " + ref}, "only accepted as the text of the type tool")
	refused("run values", "run", map[string]any{"goal": "g", "values": map[string]any{"p": ref}}, "only accepted as the text of the type tool")
	refused("eval", "eval", map[string]any{"js": "'" + ref + "'"}, "only accepted as the text of the type tool")
	refused("navigate", "navigate", map[string]any{"url": site.URL + "/?p=" + ref}, "only accepted as the text of the type tool")
	refused("tabs", "tabs", map[string]any{"action": "new", "url": site.URL + "/" + ref}, "only accepted as the text of the type tool")
	refused("fetch", "fetch", map[string]any{"url": site.URL + "/" + ref}, "only accepted as the text of the type tool")
	refused("select", "select", map[string]any{"ref": pw, "values": []any{ref}}, "only accepted as the text of the type tool")
	refused("batch key", "batch", map[string]any{"steps": []any{
		map[string]any{"tool": "type", "args": map[string]any{"ref": pw, "text": "first"}},
		map[string]any{"tool": "key", "args": map[string]any{"text": ref}},
	}}, "nothing was executed")
	if nReqs() != n {
		t.Fatal("the resolver ran for a refused call")
	}
	if !evalBool(`document.getElementById('pw').value === 'plain1' || document.getElementById('pw').value === ` + fmt.Sprintf("%q", secretValue)) {
		t.Fatal("a refused batch typed its first step")
	}

	// 9. A reference works as a batch step, with submit.
	out = ok("batch", map[string]any{"steps": []any{
		map[string]any{"tool": "type", "args": map[string]any{"ref": pw, "text": ref}},
	}})
	if !strings.Contains(out, "1. type") {
		t.Fatalf("batch output:\n%s", out)
	}

	// 10. Frames: same-origin and cross-origin iframes. The resolver sees the
	//     top document and the frame that owns the field.
	var fsnap string
	for i := 0; i < 40; i++ { // a cross-site frame attaches asynchronously
		fsnap = ok("navigate", map[string]any{"url": site.URL + "/frames"})
		if strings.Count(fsnap, `"Inner password"`) >= 2 {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	var inner []string
	for _, l := range strings.Split(fsnap, "\n") {
		if strings.Contains(l, `"Inner password"`) && strings.HasPrefix(l, "[") {
			inner = append(inner, strings.Trim(strings.Fields(l)[0], "[]"))
		}
	}
	if len(inner) != 2 {
		t.Fatalf("want two inner fields, got %v in\n%s", inner, fsnap)
	}
	cross := strings.Replace(site.URL, "127.0.0.1", "localhost", 1)
	seenFrames := map[string]bool{}
	for _, r := range inner {
		ok("type", map[string]any{"ref": r, "text": ref})
		g := lastReq()
		if g.TopURL != site.URL+"/frames" || g.Tag != "input" || g.InputType != "password" {
			t.Fatalf("frame request for %s: %+v", r, g)
		}
		if g.FrameURL != site.URL+"/inner" && g.FrameURL != cross+"/inner" {
			t.Fatalf("frame URL for %s: %+v", r, g)
		}
		seenFrames[g.FrameURL] = true
	}
	if !seenFrames[site.URL+"/inner"] || !seenFrames[cross+"/inner"] || len(seenFrames) != 2 {
		t.Fatalf("the same-origin and the cross-origin frame were not both seen: %v", seenFrames)
	}
	fsnap = ok("snapshot", map[string]any{})
	if strings.Count(fsnap, `"Inner password" value="•`) != 2 {
		t.Fatalf("frame fields are not masked:\n%s", fsnap)
	}

	// 11. A page that puts the value in its URL (a GET form) does not tell
	//     the agent, and submit still works.
	snap = ok("navigate", map[string]any{"url": site.URL + "/getform"})
	out = ok("type", map[string]any{"ref": refOf(snap, `"GetPw"`), "text": ref, "submit": true})
	if !strings.Contains(out, "landed") {
		t.Fatalf("submit did not submit:\n%s", out)
	}
	ok("history", map[string]any{"action": "back"})
	ok("history", map[string]any{"action": "forward"})

	// The value is nowhere an agent or an operator could read it.
	logMu.Lock()
	logged := logs.String()
	logMu.Unlock()
	if strings.Contains(logged, secretValue) || strings.Contains(logged, "Tr0ub4dor") {
		t.Fatalf("the value is in the logs:\n%s", logged)
	}
	if s := seen.String(); strings.Contains(s, secretValue) || strings.Contains(s, "Tr0ub4dor") {
		i := strings.Index(s, "Tr0ub4dor")
		t.Fatalf("the value reached an agent-visible reply: ...%s...", s[max(0, i-300):min(len(s), i+100)])
	}
	if !strings.Contains(seen.String(), ref) {
		t.Fatal("the reference is not shown where the typed text would be")
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
