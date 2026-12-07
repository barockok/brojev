package mcpserver

import (
	"context"
	"strings"
	"testing"
)

func TestStepMethod(t *testing.T) {
	cases := []struct {
		step   BatchStep
		method string
		plain  bool
		bad    bool
	}{
		{BatchStep{Tool: "click"}, "click", false, false},
		{BatchStep{Tool: "key", Args: map[string]any{"combo": "Enter"}}, "key", false, false},
		{BatchStep{Tool: "key", Args: map[string]any{"text": "hi"}}, "keytype", false, false},
		{BatchStep{Tool: "key"}, "", false, true},
		{BatchStep{Tool: "dialog"}, "dialog", true, false},
		{BatchStep{Tool: "dialog", Args: map[string]any{"accept": true}}, "dialog", false, false},
		{BatchStep{Tool: "history", Args: map[string]any{"action": "back"}}, "back", false, false},
		{BatchStep{Tool: "history", Args: map[string]any{"action": "up"}}, "", false, true},
		{BatchStep{Tool: "tabs", Args: map[string]any{"action": "new"}}, "tab_new", true, false},
		{BatchStep{Tool: "wait"}, "wait", true, false},
		{BatchStep{Tool: "fetch", Args: map[string]any{"url": "https://x.test/"}}, "fetch", true, false},
		{BatchStep{Tool: "run"}, "", false, true},
		{BatchStep{Tool: "screenshot"}, "", false, true},
	}
	for _, c := range cases {
		m, p, err := stepMethod(c.step)
		if (err != nil) != c.bad || m != c.method || p != c.plain {
			t.Errorf("%+v: got %q %v %v", c.step, m, p, err)
		}
	}
}

// Field report: {"tool":"eval","args":{"expression":"..."}} used to run
// with an empty js and return a null value. Step args are now decoded
// strictly against the input struct of the step's tool.
func TestCheckStep(t *testing.T) {
	cases := []struct {
		name string
		step BatchStep
		want string // error substring; empty means valid
		args map[string]any
	}{
		{"eval js", BatchStep{Tool: "eval", Args: map[string]any{"js": "1"}}, "", map[string]any{"js": "1"}},
		{"eval expression alias", BatchStep{Tool: "eval", Args: map[string]any{"expression": "1"}}, "", map[string]any{"js": "1"}},
		{"eval script alias", BatchStep{Tool: "eval", Args: map[string]any{"script": "2"}}, "", map[string]any{"js": "2"}},
		{"eval code alias", BatchStep{Tool: "eval", Args: map[string]any{"code": "3"}}, "", map[string]any{"js": "3"}},
		{"eval two aliases", BatchStep{Tool: "eval", Args: map[string]any{"js": "1", "code": "2"}}, `batch step 1 (eval): give the JavaScript in one argument, not both "code" and "js"`, nil},
		{"eval function", BatchStep{Tool: "eval", Args: map[string]any{"function": "()=>1"}}, `batch step 1 (eval): unknown argument "function"; expected: js`, nil},
		{"eval missing", BatchStep{Tool: "eval"}, `batch step 1 (eval): missing required argument "js"`, nil},
		{"eval empty", BatchStep{Tool: "eval", Args: map[string]any{"js": "  "}}, `batch step 1 (eval): js is empty`, nil},
		{"unknown arg", BatchStep{Tool: "type", Args: map[string]any{"ref": "e1", "text": "x", "value": "y"}}, `batch step 1 (type): unknown argument "value"; expected: ref, text, append, submit`, nil},
		{"missing required", BatchStep{Tool: "type", Args: map[string]any{"ref": "e1"}}, `batch step 1 (type): missing required argument "text"`, nil},
		{"null required", BatchStep{Tool: "navigate", Args: map[string]any{"url": nil}}, `batch step 1 (navigate): missing required argument "url"`, nil},
		{"wrong type", BatchStep{Tool: "click", Args: map[string]any{"x": "10", "y": 5}}, `batch step 1 (click): argument "x"`, nil},
		{"session on a step", BatchStep{Tool: "click", Args: map[string]any{"ref": "e1", "session": "a"}}, `unknown argument "session"`, nil},
		{"drag xy", BatchStep{Tool: "drag", Args: map[string]any{"x": 1, "y": 2, "x2": 3, "y2": 4}}, "", nil},
		{"unknown tool", BatchStep{Tool: "teleport"}, `batch step 1 (teleport): unknown tool; batch takes navigate, click`, nil},
		{"key needs one", BatchStep{Tool: "key"}, `batch step 1 (key): combo or text required`, nil},
		// Field report: {"tool":"wait","args":{"time":4000}} returned at once.
		{"wait ms", BatchStep{Tool: "wait", Args: map[string]any{"ms": 4000}}, "", map[string]any{"ms": 4000}},
		{"wait time alias", BatchStep{Tool: "wait", Args: map[string]any{"time": 4000}}, "", map[string]any{"ms": 4000}},
		{"wait text", BatchStep{Tool: "wait", Args: map[string]any{"text": "Done", "gone": true, "timeoutMs": 500}}, "", nil},
		{"wait neither", BatchStep{Tool: "wait"}, `batch step 1 (wait): give text (wait for text) or ms (pause that many milliseconds)`, nil},
		{"wait both", BatchStep{Tool: "wait", Args: map[string]any{"text": "x", "ms": 10}}, `batch step 1 (wait): give text or ms, not both`, nil},
		{"wait ms and time", BatchStep{Tool: "wait", Args: map[string]any{"ms": 1, "time": 2}}, `batch step 1 (wait): give the delay in one argument, not both "ms" and "time"`, nil},
		{"wait ms zero", BatchStep{Tool: "wait", Args: map[string]any{"ms": 0}}, `batch step 1 (wait): ms must be between 1 and 300000, not 0`, nil},
		{"wait ms too long", BatchStep{Tool: "wait", Args: map[string]any{"ms": 300001}}, `ms must be between 1 and 300000`, nil},
		{"wait ms fraction", BatchStep{Tool: "wait", Args: map[string]any{"ms": 1.5}}, `argument "ms" must be a number`, nil},
		{"fetch url", BatchStep{Tool: "fetch", Args: map[string]any{"url": "https://x.test/a.pdf"}}, "", nil},
		{"fetch missing url", BatchStep{Tool: "fetch"}, `batch step 1 (fetch): missing required argument "url"`, nil},
		{"wait ms with gone", BatchStep{Tool: "wait", Args: map[string]any{"ms": 5, "gone": true}}, `gone and timeoutMs only apply to text`, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			args, _, _, err := checkStep(0, c.step)
			if c.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if c.args != nil {
					for k, v := range c.args {
						if args[k] != v {
							t.Fatalf("args %v, want %v", args, c.args)
						}
					}
					if len(args) != len(c.args) {
						t.Fatalf("args %v, want %v", args, c.args)
					}
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %v, want %q", err, c.want)
			}
		})
	}
}

// One invalid step anywhere rejects the whole batch before any call.
func TestBatchRejectsBeforeRunning(t *testing.T) {
	f := &fakeCaller{answers: map[string]string{"click": `{"ms":1}`, "eval": `{"value":1}`, "snapshot": `{"text":"s"}`}}
	cs := connect(t, f, Options{SessionBase: "b"})
	res, out := callTool(t, cs, "batch", map[string]any{"steps": []any{
		map[string]any{"tool": "click", "args": map[string]any{"ref": "e1"}},
		map[string]any{"tool": "eval", "args": map[string]any{"expression": "1", "script": "2"}},
	}})
	if !res.IsError || !strings.Contains(out, "batch step 2 (eval)") || !strings.Contains(out, "nothing was executed") {
		t.Fatalf("batch: %v %q", res.IsError, out)
	}
	if len(f.calls) != 0 {
		t.Fatalf("calls made: %+v", f.calls)
	}
	res, out = callTool(t, cs, "batch", map[string]any{"steps": []any{
		map[string]any{"tool": "eval", "args": map[string]any{"expression": "6*7"}},
	}})
	if res.IsError {
		t.Fatalf("alias batch: %s", out)
	}
	if c := f.calls[0]; c.method != "eval" || c.params["js"] != "6*7" || c.params["expression"] != nil {
		t.Fatalf("eval call: %+v", c)
	}
}

// The go-sdk validates top-level tool input against the generated schema
// (additionalProperties false, required fields): an unknown argument never
// reaches the engine. Pinned here so a go-sdk upgrade cannot loosen it.
func TestSingleToolsAreStrict(t *testing.T) {
	f := &fakeCaller{answers: map[string]string{"eval": `{"value":1}`}}
	cs := connect(t, f, Options{SessionBase: "b"})
	if res, out := callTool(t, cs, "eval", map[string]any{"expression": "1"}); !res.IsError || !strings.Contains(out, "expression") {
		t.Fatalf("unknown arg: %v %q", res.IsError, out)
	}
	if res, _ := callTool(t, cs, "eval", map[string]any{}); !res.IsError {
		t.Fatal("missing js accepted")
	}
	if len(f.calls) != 0 {
		t.Fatalf("calls made: %+v", f.calls)
	}
	if res, out := callTool(t, cs, "eval", map[string]any{"js": "1"}); res.IsError {
		t.Fatalf("valid eval: %q", out)
	}
}

// The batch description lists every step tool with its arguments, from the
// same table that validates steps.
func TestBatchDescription(t *testing.T) {
	cs := connect(t, &fakeCaller{}, Options{SessionBase: "b"})
	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var desc string
	for _, tl := range tools.Tools {
		if tl.Name == "batch" {
			desc = tl.Description
		}
	}
	for _, want := range []string{
		"navigate: url (required)",
		"type: ref (required), text (required), append, submit",
		"eval: js (required; or expression, script, code)",
		"drag: from, to, x, y, x2, y2",
		"history: action (required)",
		"wait: text, gone, timeoutMs, ms (or time)",
		"fetch: url (required)",
	} {
		if !strings.Contains(desc, want) {
			t.Errorf("description lacks %q:\n%s", want, desc)
		}
	}
	for _, tool := range stepOrder {
		if !strings.Contains(desc, tool+":") {
			t.Errorf("description lacks tool %s", tool)
		}
	}
}

// The single wait tool takes the same arguments as a wait step: time is an
// alias of ms, and exactly one of text and ms is given.
func TestWaitTool(t *testing.T) {
	f := &fakeCaller{answers: map[string]string{"wait": `{"ok":true,"ms":5}`}}
	cs := connect(t, f, Options{SessionBase: "b"})
	if res, out := callTool(t, cs, "wait", map[string]any{"time": 4000}); res.IsError {
		t.Fatalf("time alias: %q", out)
	}
	if c := f.last(t); c.method != "wait" || c.params["ms"] != float64(4000) || c.params["time"] != nil {
		t.Fatalf("wait call: %+v", c)
	}
	for _, bad := range []map[string]any{{}, {"text": "a", "ms": 3}, {"ms": 1, "time": 1}, {"ms": -1}} {
		f.calls = nil
		if res, out := callTool(t, cs, "wait", bad); !res.IsError || !strings.Contains(out, "wait:") {
			t.Errorf("%v: %v %q", bad, res.IsError, out)
		}
		if len(f.calls) != 0 {
			t.Errorf("%v reached the engine", bad)
		}
	}
	if res, out := callTool(t, cs, "wait", map[string]any{"text": "ok"}); res.IsError {
		t.Fatalf("text: %q", out)
	}
}

// A secret reference is only a step's text for type. In any other step, or
// with append, or inside a near-miss, the whole batch is rejected before
// any step runs, so a refused step cannot leave a half-done form.
func TestBatchSecretRefs(t *testing.T) {
	ref := "{{secret:site/pw}}"
	f := &fakeCaller{answers: map[string]string{"type": `{"ms":1}`, "keytype": `{"ms":1}`, "snapshot": `{"text":"s"}`}}
	cs := connect(t, f, Options{SessionBase: "b"})
	typeStep := func(args map[string]any) map[string]any {
		return map[string]any{"tool": "type", "args": args}
	}
	bad := map[string]map[string]any{
		"key text":    {"tool": "key", "args": map[string]any{"text": ref}},
		"eval":        {"tool": "eval", "args": map[string]any{"js": "'" + ref + "'"}},
		"navigate":    {"tool": "navigate", "args": map[string]any{"url": "https://e.test/" + ref}},
		"select":      {"tool": "select", "args": map[string]any{"ref": "e1", "values": []any{ref}}},
		"dialog":      {"tool": "dialog", "args": map[string]any{"accept": true, "text": ref}},
		"tabs":        {"tool": "tabs", "args": map[string]any{"action": "new", "url": ref}},
		"fetch":       {"tool": "fetch", "args": map[string]any{"url": ref}},
		"append":      typeStep(map[string]any{"ref": "e1", "text": ref, "append": true}),
		"near-miss":   typeStep(map[string]any{"ref": "e1", "text": "x" + ref}),
		"type ref el": typeStep(map[string]any{"ref": ref, "text": "x"}),
	}
	for name, step := range bad {
		res, out := callTool(t, cs, "batch", map[string]any{"steps": []any{
			typeStep(map[string]any{"ref": "e1", "text": "ok"}), step,
		}})
		if !res.IsError || !strings.Contains(out, "batch step 2") || !strings.Contains(out, "nothing was executed") || strings.Contains(out, "site/pw") {
			t.Errorf("%s: %v %q", name, res.IsError, out)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("calls made: %+v", f.calls)
	}
	res, out := callTool(t, cs, "batch", map[string]any{"steps": []any{typeStep(map[string]any{"ref": "e1", "text": ref, "submit": true})}})
	if res.IsError || len(f.calls) < 1 || f.calls[0].method != "type" || f.calls[0].params["text"] != ref {
		t.Fatalf("a reference in a type step: %v %q %+v", res.IsError, out, f.calls)
	}
	if strings.Contains(out, "site/pw") {
		t.Fatalf("the step output shows the reference text: %q", out)
	}
}
