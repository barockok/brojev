package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/barockok/brojev/internal/secret"
)

const maxBatchSteps = 50

type BatchStep struct {
	Tool string         `json:"tool" jsonschema:"navigate, click, type, select, hover, key, scroll, drag, upload, dialog, history, wait, eval, tabs or fetch"`
	Args map[string]any `json:"args,omitempty" jsonschema:"the arguments of the tool of that name, e.g. {\"ref\":\"e3\",\"text\":\"Zurich\"}"`
}

type BatchIn struct {
	Sess
	Steps           []BatchStep `json:"steps" jsonschema:"actions to run in order (max 50)"`
	ContinueOnError bool        `json:"continueOnError,omitempty" jsonschema:"keep going after a failed step (default: stop at the first failure)"`
	Snapshot        *bool       `json:"snapshot,omitempty" jsonschema:"return a fresh snapshot after the last step (default true)"`
}

// stepOrder lists the tools a batch step may name, each with the input
// struct of the single tool of that name. Validation and the batch tool
// description are both generated from these structs, so a step accepts
// exactly what the single tool accepts and the description cannot drift.
var stepOrder = []string{"navigate", "click", "type", "select", "hover", "key", "scroll", "drag", "upload", "dialog", "history", "wait", "eval", "tabs", "fetch"}

var stepInputs = map[string]reflect.Type{
	"navigate": reflect.TypeFor[NavigateIn](), "click": reflect.TypeFor[ClickIn](), "type": reflect.TypeFor[TypeIn](),
	"select": reflect.TypeFor[SelectIn](), "hover": reflect.TypeFor[RefIn](), "key": reflect.TypeFor[KeyIn](),
	"scroll": reflect.TypeFor[ScrollIn](), "drag": reflect.TypeFor[DragIn](), "upload": reflect.TypeFor[UploadIn](),
	"dialog": reflect.TypeFor[DialogIn](), "history": reflect.TypeFor[HistoryIn](), "wait": reflect.TypeFor[WaitIn](),
	"eval": reflect.TypeFor[EvalIn](), "tabs": reflect.TypeFor[TabsIn](), "fetch": reflect.TypeFor[FetchIn](),
}

// batchLevel are input fields the batch sets for every step: session and
// profile come from the batch itself, and snapshot is off between steps
// (one snapshot at the end). A step that sets them would be silently
// overridden, so they are not step arguments.
var batchLevel = map[string]bool{"session": true, "profile": true, "snapshot": true}

// evalAliases are names agents commonly use for eval's code. The field
// report had {"expression": ...} run nothing and return null; accepting the
// usual spellings is friendlier than an error, as long as only one is given.
var evalAliases = []string{"expression", "script", "code"}

// argAlias folds other names for one argument into it.
type argAlias struct {
	field string   // the canonical argument
	what  string   // what it holds, for the "not both" error
	names []string // accepted aliases
}

// stepAliases are the aliases each tool accepts. wait's time came from a
// field report too: {"time":4000} was ignored and the wait returned at once.
var stepAliases = map[string]argAlias{
	"eval": {"js", "the JavaScript", evalAliases},
	"wait": {"ms", "the delay", []string{"time"}},
}

// isAlias reports whether name is an alias (not the canonical argument) of
// tool, so the description lists it next to its argument, not on its own.
func isAlias(tool, name string) bool {
	for _, n := range stepAliases[tool].names {
		if n == name {
			return true
		}
	}
	return false
}

// foldAliases renames an alias in args to its canonical argument, refusing
// more than one spelling of the same argument.
func foldAliases(tool string, args map[string]any) error {
	al, ok := stepAliases[tool]
	if !ok {
		return nil
	}
	given := []string{}
	for _, k := range append([]string{al.field}, al.names...) {
		if _, ok := args[k]; ok {
			given = append(given, k)
		}
	}
	if len(given) > 1 {
		sort.Strings(given)
		return fmt.Errorf("give %s in one argument, not both %q and %q", al.what, given[0], given[1])
	}
	if len(given) == 1 && given[0] != al.field {
		args[al.field] = args[given[0]]
		delete(args, given[0])
	}
	return nil
}

// maxWaitMS mirrors the engine's cap (daemon.MaxWaitMS).
const maxWaitMS = 300000

// checkWait enforces exactly one wait mode on folded args: text (with gone
// and timeoutMs) or ms. The engine checks the same; checking here keeps a
// bad step from rejecting a batch halfway through.
func checkWait(args map[string]any) error {
	txt, _ := args["text"].(string)
	ms, hasMS := args["ms"]
	switch {
	case !hasMS && txt == "":
		return errors.New("give text (wait for text) or ms (pause that many milliseconds)")
	case hasMS && txt != "":
		return errors.New("give text or ms, not both")
	case !hasMS:
		return nil
	}
	if g, _ := args["gone"].(bool); g || args["timeoutMs"] != nil {
		return errors.New("gone and timeoutMs only apply to text; ms is a plain pause")
	}
	var n float64
	switch v := ms.(type) {
	case float64:
		n = v
	case int:
		n = float64(v)
	}
	if n < 1 || n > maxWaitMS {
		return fmt.Errorf("ms must be between 1 and %d, not %v", maxWaitMS, ms)
	}
	return nil
}

type stepField struct {
	name     string
	required bool
}

var stepFields = func() map[string][]stepField {
	out := map[string][]stepField{}
	for tool, t := range stepInputs {
		// Required comes from the same schema the go-sdk generates for the
		// single tool (a field without omitempty), order from the struct.
		s, err := jsonschema.ForType(t, nil)
		if err != nil {
			panic(fmt.Sprintf("batch: schema of %s: %v", tool, err))
		}
		req := map[string]bool{}
		for _, r := range s.Required {
			req[r] = true
		}
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if f.Anonymous { // Sess: batch level
				continue
			}
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name == "" || name == "-" || batchLevel[name] {
				continue
			}
			out[tool] = append(out[tool], stepField{name, req[name]})
		}
	}
	return out
}()

// batchArgsHelp renders "navigate: url (required); click: ref, x, ..." for
// the batch tool description.
func batchArgsHelp() string {
	parts := make([]string, 0, len(stepOrder))
	for _, tool := range stepOrder {
		var fs []string
		for _, f := range stepFields[tool] {
			al, aliased := stepAliases[tool]
			switch {
			case isAlias(tool, f.name):
				continue // listed with its argument
			case aliased && f.name == al.field && f.required:
				fs = append(fs, f.name+" (required; or "+strings.Join(al.names, ", ")+")")
			case aliased && f.name == al.field:
				fs = append(fs, f.name+" (or "+strings.Join(al.names, ", ")+")")
			case f.required:
				fs = append(fs, f.name+" (required)")
			default:
				fs = append(fs, f.name)
			}
		}
		parts = append(parts, tool+": "+strings.Join(fs, ", "))
	}
	return strings.Join(parts, "; ")
}

func fieldNames(fs []stepField) string {
	names := make([]string, len(fs))
	for i, f := range fs {
		names[i] = f.name
	}
	return strings.Join(names, ", ")
}

// checkStep validates step i (0-based) strictly against its tool's input
// struct and returns the args to send (eval aliases folded into js), the
// daemon method, and whether the tool returns data rather than an action
// result. Errors name the step, its tool and the offending argument.
func checkStep(i int, s BatchStep) (args map[string]any, method string, plain bool, err error) {
	errf := func(format string, a ...any) error {
		return fmt.Errorf("batch step %d (%s): %s", i+1, s.Tool, fmt.Sprintf(format, a...))
	}
	t, ok := stepInputs[s.Tool]
	if !ok {
		return nil, "", false, errf("unknown tool; batch takes %s", strings.Join(stepOrder, ", "))
	}
	args = make(map[string]any, len(s.Args))
	for k, v := range s.Args {
		args[k] = v
	}
	if err := foldAliases(s.Tool, args); err != nil {
		return nil, "", false, errf("%v", err)
	}
	fields := stepFields[s.Tool]
	known := map[string]bool{}
	for _, f := range fields {
		known[f.name] = true
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !known[k] {
			hint := ""
			if batchLevel[k] {
				hint = " (session and profile are set on the batch itself, and steps take no snapshot)"
			}
			return nil, "", false, errf("unknown argument %q; expected: %s%s", k, fieldNames(fields), hint)
		}
	}
	for _, f := range fields {
		if v, ok := args[f.name]; f.required && (!ok || v == nil) {
			return nil, "", false, errf("missing required argument %q", f.name)
		}
	}
	// Types: decode into the tool's own input struct.
	b, err := json.Marshal(args)
	if err != nil {
		return nil, "", false, errf("%v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(reflect.New(t).Interface()); err != nil {
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) {
			return nil, "", false, errf("argument %q must be %s, not %s", te.Field, jsonKind(te.Type), te.Value)
		}
		return nil, "", false, errf("%v", err)
	}
	// Secret references: whole-batch validation, so a step the engine would
	// refuse cannot leave a half-done form. (Whether a resolver is configured
	// is the engine's to say; it refuses that step when it runs.)
	if s.Tool == "type" {
		if err := secret.ScanArgs(args, "text"); err != nil {
			return nil, "", false, errf("%v", err)
		}
		txt, _ := args["text"].(string)
		app, _ := args["append"].(bool)
		if err := secret.CheckType(txt, app, true); err != nil {
			return nil, "", false, errf("%v", err)
		}
	} else if err := secret.ScanArgs(args); err != nil {
		return nil, "", false, errf("%v", err)
	}
	if s.Tool == "eval" {
		if js, _ := args["js"].(string); strings.TrimSpace(js) == "" {
			return nil, "", false, errf("js is empty")
		}
	}
	if s.Tool == "wait" {
		if err := checkWait(args); err != nil {
			return nil, "", false, errf("%v", err)
		}
	}
	method, plain, err = stepMethod(BatchStep{Tool: s.Tool, Args: args})
	if err != nil {
		return nil, "", false, errf("%v", err)
	}
	return args, method, plain, nil
}

// jsonKind names a Go type the way an MCP client sees it in the schema.
func jsonKind(t reflect.Type) string {
	switch t.Kind() {
	case reflect.Float32, reflect.Float64, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return "a number"
	case reflect.Bool:
		return "a boolean"
	case reflect.String:
		return "a string"
	case reflect.Slice:
		return "an array"
	case reflect.Map, reflect.Struct:
		return "an object"
	}
	return t.String()
}

// stepMethod maps a batch step to its daemon method, as the single tools do.
// plain is true for tools that return data rather than an action result.
func stepMethod(s BatchStep) (method string, plain bool, err error) {
	str := func(k string) string { v, _ := s.Args[k].(string); return v }
	switch s.Tool {
	case "navigate", "click", "type", "select", "hover", "scroll", "drag", "upload":
		return s.Tool, false, nil
	case "key":
		if str("combo") != "" {
			return "key", false, nil
		}
		if str("text") != "" {
			return "keytype", false, nil
		}
		return "", false, fmt.Errorf("combo or text required")
	case "dialog":
		_, accept := s.Args["accept"]
		return "dialog", !accept, nil
	case "history":
		switch a := str("action"); a {
		case "back", "forward", "reload":
			return a, false, nil
		}
		return "", false, fmt.Errorf("action must be back, forward or reload")
	case "wait", "eval", "fetch":
		return s.Tool, true, nil
	case "tabs":
		m := map[string]string{"": "tabs", "list": "tabs", "new": "tab_new", "switch": "tab_switch", "close": "tab_close"}
		if method, ok := m[str("action")]; ok {
			return method, true, nil
		}
		return "", false, fmt.Errorf("action must be list, new, switch or close")
	}
	return "", false, fmt.Errorf("unknown tool %q (batch takes %s)", s.Tool, strings.Join(stepOrder, ", "))
}

// batchTool runs several actions in one call: no snapshot between steps
// (refs from the last snapshot stay valid while their elements exist), one
// line per step, and one snapshot at the end.
func (srv *server) batchTool(ctx context.Context, _ *mcp.CallToolRequest, in BatchIn) (*mcp.CallToolResult, any, error) {
	if len(in.Steps) == 0 {
		return fail(fmt.Errorf("steps required")), nil, nil
	}
	if len(in.Steps) > maxBatchSteps {
		return fail(fmt.Errorf("at most %d steps", maxBatchSteps)), nil, nil
	}
	// Validate everything before acting, so a typo cannot leave a half-done form.
	// Every step is checked before the first one runs.
	methods := make([]string, len(in.Steps))
	plains := make([]bool, len(in.Steps))
	stepArgs := make([]map[string]any, len(in.Steps))
	for i, s := range in.Steps {
		a, m, p, err := checkStep(i, s)
		if err != nil {
			return fail(fmt.Errorf("%w; nothing was executed", err)), nil, nil
		}
		stepArgs[i], methods[i], plains[i] = a, m, p
	}

	var b strings.Builder
	failed := 0
	for i, s := range in.Steps {
		params := map[string]any{}
		for k, v := range stepArgs[i] {
			params[k] = v
		}
		if in.Session != "" {
			params["session"] = in.Session
		}
		if in.Profile != "" {
			params["profile"] = in.Profile
		}
		if !plains[i] {
			params["snapshot"] = false
		}
		raw, err := srv.call(ctx, methods[i], params)
		label := fmt.Sprintf("%d. %s", i+1, s.Tool)
		if ref, _ := s.Args["ref"].(string); ref != "" {
			label += " " + ref
		}
		if err != nil {
			failed++
			fmt.Fprintf(&b, "%s: FAILED: %v\n", label, err)
			if !in.ContinueOnError {
				if rest := len(in.Steps) - i - 1; rest > 0 {
					fmt.Fprintf(&b, "stopped; %d remaining step(s) not run\n", rest)
				}
				break
			}
			continue
		}
		if plains[i] {
			fmt.Fprintf(&b, "%s: %s\n", label, truncateText(string(raw), 2000))
		} else {
			// "ok: click (12 ms)\nnote: ..." -> "2. click e5 (12 ms)\n   note: ..."
			out := strings.TrimPrefix(renderAction(methods[i], raw), "ok: "+methods[i])
			out = strings.ReplaceAll(strings.TrimSuffix(out, "\n"), "\n", "\n   ")
			fmt.Fprintf(&b, "%s%s\n", label, out)
		}
	}

	if in.Snapshot == nil || *in.Snapshot {
		raw, err := srv.call(ctx, "snapshot", map[string]any{"session": in.Session, "profile": in.Profile})
		if err != nil {
			fmt.Fprintf(&b, "snapshot failed: %v\n", err)
		} else {
			var s struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(raw, &s) == nil {
				b.WriteString(s.Text)
			}
		}
	}
	r := text(b.String())
	r.IsError = failed > 0 && !in.ContinueOnError
	return r, nil, nil
}

func truncateText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + fmt.Sprintf("... (%d more bytes)", len(s)-n)
}
