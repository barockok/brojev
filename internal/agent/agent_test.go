package agent

// Loop tests: real headless Chrome on local fixtures, fake Jev server that
// answers like the real API. No paid calls. Run: BROJEV_E2E=1 go test ./internal/agent/

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/target"

	"github.com/barockok/brojev/internal/browser"
	"github.com/barockok/brojev/internal/chrome"
	"github.com/barockok/brojev/internal/jev"
	"github.com/barockok/brojev/internal/page"
	"github.com/barockok/brojev/internal/turnstile"
)

const formHTML = `<!doctype html><title>signup</title>
<form onsubmit="event.preventDefault(); document.title='welcome'; out.textContent='Welcome, '+document.querySelector('[name=n]').value">
<label>Name <input name=n></label> <label>Plan <select name=plan><option>Free</option><option>Pro</option></select></label>
<button>Create account</button></form><p id=out></p>
<button onclick="window.open('/popup')">Open help</button>`

var (
	base string
	brw  *browser.Browser
)

func TestMain(m *testing.M) {
	if os.Getenv("BROJEV_E2E") != "1" {
		// Unit tests still run; browser tests skip in newEnv.
		fmt.Println("skipping browser tests; set BROJEV_E2E=1")
		os.Exit(m.Run())
	}
	dir, _ := os.MkdirTemp("", "brojev-agent-")
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/popup":
			fmt.Fprint(w, `<!doctype html><title>help</title><p>help center</p>`)
			return
		case "/fake-widget":
			fmt.Fprint(w, `<!doctype html><title>fake widget</title><label><input type=checkbox id=cb> Verify you are human</label>
<script>cb.addEventListener('click', () => parent.postMessage('agent-token', '*'));</script>`)
			return
		case "/turnstile":
			fmt.Fprint(w, `<!doctype html><title>turnstile</title>
<div class="cf-turnstile" data-sitekey="1x0000000000000000000000FA"><iframe id=w style="width:300px;height:65px;border:1px solid"></iframe></div><p id=out></p>
<script>
w.src = location.href.replace('127.0.0.1', 'localhost').replace('/turnstile', '/fake-widget');
addEventListener('message', (e) => {
  let i = document.querySelector('[name="cf-turnstile-response"]');
  if (!i) { i = document.createElement('input'); i.type = 'hidden'; i.name = 'cf-turnstile-response'; document.querySelector('.cf-turnstile').appendChild(i); }
  i.value = e.data;
  out.textContent = 'solved';
});
</script>`)
			return
		}
		fmt.Fprint(w, formHTML)
	}))
	base = "http://" + ln.Addr().String()
	ctx := context.Background()
	ep, _, err := chrome.Ensure(ctx, chrome.Options{Profile: filepath.Join(dir, "p"), Headless: true})
	if err != nil {
		panic(err)
	}
	brw, err = browser.Connect(ctx, ep)
	if err != nil {
		panic(err)
	}
	code := m.Run()
	brw.Conn().Browser().Call(ctx, "Browser.close", nil, nil)
	time.Sleep(200 * time.Millisecond)
	os.RemoveAll(dir)
	os.Exit(code)
}

// env is a minimal agent.Env over the shared browser.
type env struct {
	mu  sync.Mutex
	cur *page.Page
	all map[string]*page.Page
}

func (e *env) Current(ctx context.Context) (*page.Page, error) { return e.cur, nil }
func (e *env) TabIDs(ctx context.Context) ([]string, error) {
	ps, err := brw.Pages(ctx)
	var ids []string
	for _, p := range ps {
		ids = append(ids, string(p.TargetID))
	}
	return ids, err
}
func (e *env) Switch(ctx context.Context, id string) (*page.Page, error) {
	tab, err := brw.Attach(ctx, target.ID(id))
	if err != nil {
		return nil, err
	}
	p, err := page.New(ctx, tab.ID, tab.Session)
	if err != nil {
		return nil, err
	}
	e.cur = p
	return p, nil
}

func newEnv(t *testing.T) *env {
	if brw == nil {
		t.Skip("set BROJEV_E2E=1")
	}
	ctx := context.Background()
	info, err := brw.Open(ctx, "about:blank")
	if err != nil {
		t.Fatal(err)
	}
	e := &env{}
	if _, err := e.Switch(ctx, info.TargetID); err != nil {
		t.Fatal(err)
	}
	return e
}

type req struct {
	State struct {
		Page struct {
			Title string `json:"title"`
			Text  string `json:"text"`
		} `json:"page"`
		Elements []map[string]any `json:"elements"`
	} `json:"state"`
	Questions map[string]struct {
		Criteria map[string]any `json:"criteria"`
	} `json:"questions"`
}

// fakeJev answers each request with decide(state) -> (op, target).
func fakeJev(t *testing.T, decide func(r *req) (string, string, float64)) (*jev.Client, *[]req) {
	var mu sync.Mutex
	var seen []req
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, hr *http.Request) {
		if hr.Header.Get("Authorization") != "Bearer test" {
			http.Error(w, "auth", 401)
			return
		}
		b, _ := io.ReadAll(hr.Body)
		var r req
		if err := json.Unmarshal(b, &r); err != nil {
			t.Errorf("bad request: %v", err)
		}
		mu.Lock()
		seen = append(seen, r)
		mu.Unlock()
		op, tgt, p := decide(&r)
		answers := map[string]any{}
		for qid, q := range r.Questions {
			choice := ""
			for k := range q.Criteria {
				if choice == "" {
					choice = k
				}
			}
			if qid == "operation" {
				choice = op
			} else if tgt != "" {
				if _, ok := q.Criteria[tgt]; ok {
					choice = tgt
				}
			}
			probs := map[string]float64{}
			rest := (1 - p) / float64(max(len(q.Criteria)-1, 1))
			for k := range q.Criteria {
				probs[k] = rest
			}
			if len(q.Criteria) == 1 {
				probs[choice] = 1
			} else {
				probs[choice] = p
			}
			answers[qid] = map[string]any{"type": "choice", "choice": choice, "probabilities": probs, "confidence": p}
		}
		json.NewEncoder(w).Encode(map[string]any{"model": "fake", "answers": answers, "usage": map[string]int{"input_tokens": 1000}})
	}))
	t.Cleanup(srv.Close)
	return &jev.Client{Key: "test", Model: "fake", Endpoint: srv.URL, HTTP: srv.Client()}, &seen
}

// index finds the element index whose label contains s.
func index(r *req, s string) string {
	for _, e := range r.State.Elements {
		if strings.Contains(e["label"].(string), s) {
			return e["index"].(string)
		}
	}
	return ""
}

func TestLoopFillsSelectsSubmits(t *testing.T) {
	e := newEnv(t)
	j, seen := fakeJev(t, func(r *req) (string, string, float64) {
		switch {
		case strings.Contains(r.State.Page.Text, "Welcome, Ada"):
			return "DONE", "", 0.9
		case !strings.Contains(fmt.Sprint(r.State.Elements), "value:Ada"):
			return "TYPE_TEXT", index(r, `"Name"`) + "|name", 0.9
		case !strings.Contains(fmt.Sprint(r.State.Elements), "value:Pro"):
			// options are "<index>:<n>"; Pro is the 2nd
			return "SELECT", index(r, "combobox") + ":2", 0.9
		default:
			return "CLICK", index(r, "Create account"), 0.9
		}
	})
	run := &Runner{Jev: j, Env: e}
	out, err := run.Run(context.Background(), Task{Goal: "Sign up as Ada on the Pro plan", URL: base, Values: map[string]string{"name": "Ada"}, Expect: "Welcome, Ada"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "done" || out.Verified == nil || !*out.Verified {
		t.Fatalf("outcome: %+v\nsteps: %+v", out, out.Steps)
	}
	if out.JevCalls != 4 || len(out.Steps) != 4 {
		t.Fatalf("want 4 decisions, got %d (%+v)", out.JevCalls, out.Steps)
	}
	if out.Steps[0].Text != "Ada" || out.Steps[1].Op != "SELECT" || !out.Steps[2].PageChanged {
		t.Fatalf("steps: %+v", out.Steps)
	}
	// Heads are restricted by construction.
	first := (*seen)[0]
	for k := range first.Questions["type_text_target"].Criteria {
		if !strings.HasSuffix(k, "|name") {
			t.Fatalf("type head offers %q without a value and no helper", k)
		}
	}
	if _, ok := first.Questions["select_target"].Criteria[index(&first, "combobox")+":1"]; ok {
		t.Fatal("already-selected option must not be offered")
	}
	if out.CostUSD <= 0 || out.TotalMS <= 0 {
		t.Fatalf("accounting: %+v", out)
	}
}

func TestLowConfidenceStopsForClaude(t *testing.T) {
	e := newEnv(t)
	j, _ := fakeJev(t, func(r *req) (string, string, float64) { return "CLICK", index(r, "Create account"), 0.42 }) // joint 0.18 < 0.2, still argmax
	out, err := (&Runner{Jev: j, Env: e}).Run(context.Background(), Task{Goal: "do something vague", URL: base})
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "needs_claude" || !strings.Contains(out.Reason, "low confidence") {
		t.Fatalf("outcome: %s %s", out.Status, out.Reason)
	}
	if out.Snapshot == "" {
		t.Fatal("needs_claude must hand back the page")
	}
}

func TestNoProgressIsBlocked(t *testing.T) {
	e := newEnv(t)
	j, _ := fakeJev(t, func(r *req) (string, string, float64) { return "HOVER", index(r, "Create account"), 0.9 })
	out, _ := (&Runner{Jev: j, Env: e}).Run(context.Background(), Task{Goal: "hover forever", URL: base})
	if out.Status != "blocked" || !strings.Contains(out.Reason, "no progress") || len(out.Steps) != 3 {
		t.Fatalf("outcome: %s %s steps=%d", out.Status, out.Reason, len(out.Steps))
	}
}

func TestFollowsNewTab(t *testing.T) {
	e := newEnv(t)
	j, _ := fakeJev(t, func(r *req) (string, string, float64) {
		if r.State.Page.Title == "help" {
			return "DONE", "", 0.9
		}
		return "CLICK", index(r, "Open help"), 0.9
	})
	out, _ := (&Runner{Jev: j, Env: e}).Run(context.Background(), Task{Goal: "open the help center", URL: base})
	if out.Status != "done" || out.Title != "help" || !strings.Contains(out.Steps[0].Note, "switched to new tab") {
		t.Fatalf("outcome: %s %s title=%q steps=%+v", out.Status, out.Reason, out.Title, out.Steps)
	}
}

func TestMissingValueAsksClaude(t *testing.T) {
	e := newEnv(t)
	// No values, no helper: TYPE_TEXT is not even offered, so Jev must block.
	j, seen := fakeJev(t, func(r *req) (string, string, float64) { return "BLOCKED", "", 0.9 })
	out, _ := (&Runner{Jev: j, Env: e}).Run(context.Background(), Task{Goal: "sign up", URL: base})
	if _, ok := (*seen)[0].Questions["type_text_target"]; ok {
		t.Fatal("TYPE_TEXT offered with no way to produce text")
	}
	if out.Status != "blocked" {
		t.Fatalf("outcome: %+v", out)
	}
}

func TestTurnstileSolvedBeforeJev(t *testing.T) {
	e := newEnv(t)
	j, _ := fakeJev(t, func(r *req) (string, string, float64) { return "DONE", "", 0.9 })
	out, err := (&Runner{Jev: j, Env: e}).Run(context.Background(), Task{Goal: "open the page", URL: base + "/turnstile"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "done" {
		t.Fatalf("outcome: %s %s", out.Status, out.Reason)
	}
	if out.Turnstile == nil || out.Turnstile.State != turnstile.StateSolved {
		t.Fatalf("turnstile: %+v", out.Turnstile)
	}
	if !strings.Contains(out.Snapshot, "TURNSTILE: solved") {
		t.Fatalf("snapshot:\n%s", out.Snapshot)
	}
}

const toggleHTML = `<!doctype html><title>draw</title>
<button aria-pressed=false onclick="pick(this)">Rectangle</button><button aria-pressed=false onclick="pick(this)">Diamond</button>
<script>function pick(b){document.querySelectorAll('button').forEach(x=>x.setAttribute('aria-pressed', x===b))}</script>`

// Field report: ~30 steps toggling Rectangle/Diamond in Excalidraw with
// nothing drawn. Each click changes the page (pressed state), so the
// "no progress" check never fired; the page only cycles between two states.
func TestRepeatingCycleIsStuck(t *testing.T) {
	e := newEnv(t)
	n := 0
	j, _ := fakeJev(t, func(r *req) (string, string, float64) {
		n++
		if n%2 == 1 {
			return "CLICK", index(r, "Rectangle"), 0.9
		}
		return "CLICK", index(r, "Diamond"), 0.9
	})
	out, err := (&Runner{Jev: j, Env: e}).Run(context.Background(), Task{Goal: "draw a rectangle", URL: "data:text/html," + toggleHTML})
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "stuck" || !strings.Contains(out.Reason, "Rectangle") || !strings.Contains(out.Reason, "Diamond") || len(out.Steps) != 6 {
		t.Fatalf("outcome: %s %q steps=%d", out.Status, out.Reason, len(out.Steps))
	}
	if !strings.Contains(out.Snapshot, "Rectangle") {
		t.Fatal("stuck must hand back the page")
	}
}
