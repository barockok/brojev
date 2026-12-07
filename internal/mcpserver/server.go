// Package mcpserver exposes brojev over MCP. It is a thin layer: every tool
// goes through a Caller to the engine that owns the browser. New (stdio, the
// brojev-mcp process) uses brojevd over its unix socket; NewWithCaller lets
// package embed run the same tools against an in-process engine.
package mcpserver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/barockok/brojev/internal/version"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/barockok/brojev/internal/recaptcha"
	"github.com/barockok/brojev/internal/turnstile"
)

// Run serves MCP on stdin/stdout until the client disconnects.
func Run(ctx context.Context) error {
	return New().Run(ctx, &mcp.StdioTransport{})
}

// New builds the stdio server of a brojev-mcp process: every tool goes to
// brojevd over its unix socket (started on demand), under this process's
// session base, with the pin of its MCP config.
func New() *mcp.Server {
	return NewWithCaller(&socketCaller{}, Options{SessionBase: defaultSessionBase(), Pin: pinFromEnv()})
}

// Caller carries one tool call to the engine. session is the server's
// session base; params is the tool input (any JSON-marshallable value).
// The result is the engine's JSON reply.
type Caller interface {
	Call(ctx context.Context, session, method string, params any) (json.RawMessage, error)
}

// Options configure a server built with NewWithCaller.
type Options struct {
	// SessionBase names this server to the engine: its windows are
	// SessionBase and SessionBase#<name>. Empty picks a random one.
	SessionBase string
	// Pin keeps every call on one profile, like BROJEV_PIN_PROFILE does for
	// the stdio server. Empty lets the agent choose.
	Pin string
}

// server is one MCP server's state. It used to be package globals (pin,
// session id, lease, forwarded keys); as a struct, two servers can live in
// one process with different session bases and pins (package embed).
type server struct {
	caller Caller
	base   string
	pin    string
}

// NewWithCaller builds brojev's MCP server with every tool going through c.
func NewWithCaller(c Caller, opts Options) *mcp.Server {
	srv := &server{caller: c, base: opts.SessionBase, pin: strings.TrimSpace(opts.Pin)}
	if srv.base == "" {
		srv.base = randomSessionBase()
	}
	text := instructions
	if srv.pin != "" {
		text += "\nThis server is pinned to the profile \"" + srv.pin + "\": every session runs there and no other profile can be chosen."
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "brojev", Version: version.Version}, &mcp.ServerOptions{Instructions: text})
	srv.register(s)
	return s
}

const instructions = `brojev drives Chrome profiles (logins persist in each profile; the default is a dedicated one).
Fast path: call run with a concrete goal (and values you already know); it executes the whole sub-task in a few seconds and returns the final page.
Use the primitive tools (snapshot, click, type, ...) when run returns needs_claude/blocked, for canvas or unusual widgets, or for exact control.
A blocked or needs_claude result is a hand-off, not the end: do that step yourself, then resume run, and keep going until the task is verifiably done or stops making progress.
Refs like e12 / f2e5 come from the latest snapshot; take a new one if a ref is stale.
Other Claude sessions may use the browser at the same time; you only see and touch your own tabs.
A session is one browser window on one profile. Pass a short "session" name on every call to get a window of your own (parallel subagents must do this); the same name always comes back to the same window.
Pass "profile" to work on another profile (list them with the profile tool): a new session name with a profile opens a window there, and several sessions can run on different profiles side by side. A session never changes profile.`

type empty struct{}

// Sess is embedded in every tool input. Claude Code subagents share this
// process, so without it they would share one browser tab.
type Sess struct {
	Session string `json:"session,omitempty" jsonschema:"a short name you pick (e.g. 'research-1') for a browser window of your own with its own tabs; reuse the same name on every call to come back to it. Needed for parallel subagents and for working on several profiles at once. Omit to use your default window."`
	Profile string `json:"profile,omitempty" jsonschema:"Chrome profile for this session's window (names: profile tool, action=list). Only matters when the session starts: a session stays on its profile, so use another session name for another profile. Omit for the default profile. The real Chrome profile ('chrome') only with the user's consent."`
}

// PinEnv names the one profile this MCP server may drive. Set it in the MCP
// server's env to keep an agent on that profile: it cannot pick another one
// or change the profile list. Unset, the agent chooses freely.
const PinEnv = "BROJEV_PIN_PROFILE"

// pinFromEnv reads the pin: the plugin setting (which arrives as an
// unexpanded "${...}" placeholder when unset) wins over the variable.
func pinFromEnv() string {
	for _, k := range []string{"BROJEV_SETTING_PIN_PROFILE", PinEnv} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" && !strings.HasPrefix(v, "${") {
			return v
		}
	}
	return ""
}

// applyPin makes a daemon call obey the pin: browser calls run on the pinned
// profile and the profile tool is read-only.
func applyPin(pin, method string, params any) (any, error) {
	switch {
	case pin == "", method == "keys":
		return params, nil
	}
	m, err := toParams(params)
	if err != nil {
		return nil, err
	}
	denied := func(what string) error {
		return fmt.Errorf("%s: this brojev server is pinned to the profile %q (%s in its MCP config), so no other profile can be used", what, pin, PinEnv)
	}
	if method == "profile" {
		switch action, _ := m["action"].(string); action {
		case "current":
			m["name"] = pin
		case "", "list", "chrome-profiles":
		default:
			return nil, denied("profile " + action)
		}
		return m, nil
	}
	if p, _ := m["profile"].(string); p != "" && p != pin {
		return nil, denied("profile " + p)
	}
	m["profile"] = pin
	return m, nil
}

// defaultSessionBase names a brojev-mcp process to the daemon. A Claude Code
// session keeps one id across an /mcp reconnect, so it finds its window again.
func defaultSessionBase() string {
	if v := os.Getenv("BROJEV_SESSION"); v != "" {
		return v
	}
	if v := os.Getenv("CLAUDE_CODE_SESSION_ID"); v != "" {
		return v
	}
	return randomSessionBase()
}

func randomSessionBase() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "mcp-" + hex.EncodeToString(b[:])
}

// call runs one tool call under this server's session base and pin.
func (s *server) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Minute)
	defer cancel()
	params, err := applyPin(s.pin, method, params)
	if err != nil {
		return nil, err
	}
	return s.caller.Call(ctx, s.base, method, params)
}

func text(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func fail(err error) *mcp.CallToolResult {
	r := text("error: " + err.Error())
	r.IsError = true
	return r
}

// action forwards an input-producing tool and renders its reply.
func action[In any](s *server, method string) mcp.ToolHandlerFor[In, any] {
	return func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		params, err := toParams(in)
		if err != nil {
			return fail(err), nil, nil
		}
		if _, set := params["snapshot"]; !set {
			params["snapshot"] = true
		}
		raw, err := s.call(ctx, method, params)
		if err != nil {
			return fail(err), nil, nil
		}
		return text(renderAction(method, raw)), nil, nil
	}
}

// plain forwards a tool and returns its JSON reply as text.
func plain[In any](s *server, method string) mcp.ToolHandlerFor[In, any] {
	return func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		params, err := toParams(in)
		if err != nil {
			return fail(err), nil, nil
		}
		raw, err := s.call(ctx, method, params)
		if err != nil {
			return fail(err), nil, nil
		}
		return text(string(raw)), nil, nil
	}
}

func toParams(in any) (map[string]any, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	m := map[string]any{}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	if m == nil { // in was nil
		m = map[string]any{}
	}
	return m, nil
}

func renderAction(method string, raw json.RawMessage) string {
	var r struct {
		Navigated bool   `json:"navigated"`
		URL       string `json:"url"`
		Title     string `json:"title"`
		Note      string `json:"note"`
		MS        int64  `json:"ms"`
		Dialog    *struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"dialog"`
		NewTabs []struct {
			TargetID string `json:"targetId"`
			URL      string `json:"url"`
			Title    string `json:"title"`
		} `json:"newTabs"`
		Snapshot  string            `json:"snapshot"`
		Turnstile *turnstile.Status `json:"turnstile"`
		Recaptcha *recaptcha.Status `json:"recaptcha"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return string(raw)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "ok: %s (%d ms)", method, r.MS)
	if r.Navigated {
		fmt.Fprintf(&b, ", navigated to %s", r.URL)
	}
	b.WriteByte('\n')
	if r.Dialog != nil {
		fmt.Fprintf(&b, "DIALOG OPEN (%s): %q. Call dialog with accept=true or false next.\n", r.Dialog.Type, r.Dialog.Message)
	}
	for _, t := range r.NewTabs {
		fmt.Fprintf(&b, "new tab opened: %s %q %s (tabs action=switch targetId=%s to drive it)\n", t.TargetID, t.Title, t.URL, t.TargetID)
	}
	if r.Note != "" {
		fmt.Fprintf(&b, "note: %s\n", r.Note)
	}
	if l := r.Turnstile.Line(); l != "" {
		b.WriteString(l + "\n")
	}
	if l := r.Recaptcha.Line(); l != "" {
		b.WriteString(l + "\n")
	}
	if r.Snapshot != "" {
		b.WriteString(r.Snapshot)
	}
	return b.String()
}

// ---- inputs ----

type RunIn struct {
	Sess
	Goal          string            `json:"goal" jsonschema:"one concrete sub-task in natural language, e.g. 'Search flights Zurich to London one-way on 20 November 2026 and stop when results show'"`
	URL           string            `json:"url,omitempty" jsonschema:"start URL; omit to continue on the current page"`
	Values        map[string]string `json:"values,omitempty" jsonschema:"field values you already know, e.g. {\"origin\":\"Zurich\",\"date\":\"2026-11-20\"}; makes typing exact and faster"`
	Files         []string          `json:"files,omitempty" jsonschema:"absolute paths of files to upload if the goal needs it"`
	Expect        string            `json:"expect,omitempty" jsonschema:"text that must be visible when done; DONE without it is reported as needs_claude"`
	MaxSteps      int               `json:"maxSteps,omitempty" jsonschema:"max executed actions (default 40)"`
	MinConfidence float64           `json:"minConfidence,omitempty" jsonschema:"stop and hand back when decision confidence stays below this (default 0.2)"`
	Answer        bool              `json:"answer,omitempty" jsonschema:"also extract the requested information as text (slower; the final snapshot is always returned)"`
}

type SnapshotIn struct {
	Sess
	MaxElements  int `json:"maxElements,omitempty" jsonschema:"cap on listed elements (default 600)"`
	MaxOffscreen int `json:"maxOffscreen,omitempty" jsonschema:"cap on offscreen elements (default 150)"`
	MaxText      int `json:"maxText,omitempty" jsonschema:"cap on visible text characters (default 6000, -1 for none)"`
}

type NavigateIn struct {
	Sess
	URL string `json:"url" jsonschema:"URL to load in the current tab"`
}

type ClickIn struct {
	Sess
	Ref       string   `json:"ref,omitempty" jsonschema:"element ref from the snapshot, e.g. e12 or f2e5"`
	X         *float64 `json:"x,omitempty" jsonschema:"viewport x (CSS px) when there is no ref, e.g. canvas"`
	Y         *float64 `json:"y,omitempty" jsonschema:"viewport y (CSS px)"`
	Button    string   `json:"button,omitempty" jsonschema:"left (default), right or middle"`
	Count     int      `json:"count,omitempty" jsonschema:"2 for double click"`
	Modifiers []string `json:"modifiers,omitempty" jsonschema:"keys held during the click: Shift, Alt, Control, Meta, ControlOrMeta"`
	Snapshot  *bool    `json:"snapshot,omitempty" jsonschema:"return a fresh snapshot (default true)"`
}

type TypeIn struct {
	Sess
	Ref      string `json:"ref" jsonschema:"text field ref"`
	Text     string `json:"text" jsonschema:"text to enter; replaces the field content unless append is set. Date/time/color inputs take their native format, e.g. 2026-11-20"`
	Append   bool   `json:"append,omitempty" jsonschema:"keep existing content"`
	Submit   bool   `json:"submit,omitempty" jsonschema:"press Enter afterwards"`
	Snapshot *bool  `json:"snapshot,omitempty" jsonschema:"return a fresh snapshot (default true)"`
}

type SelectIn struct {
	Sess
	Ref      string   `json:"ref" jsonschema:"native <select> ref"`
	Values   []string `json:"values" jsonschema:"option values or labels"`
	Snapshot *bool    `json:"snapshot,omitempty"`
}

type RefIn struct {
	Sess
	Ref      string `json:"ref" jsonschema:"element ref"`
	Snapshot *bool  `json:"snapshot,omitempty"`
}

type KeyIn struct {
	Sess
	Combo    string `json:"combo,omitempty" jsonschema:"key or combo for the focused element, e.g. Enter, Escape, Tab, ArrowDown, Shift+Tab, ControlOrMeta+A"`
	Text     string `json:"text,omitempty" jsonschema:"instead of combo: type this text key by key into the focused element"`
	Snapshot *bool  `json:"snapshot,omitempty"`
}

type ScrollIn struct {
	Sess
	Ref      string   `json:"ref,omitempty" jsonschema:"scroll inside this element (nested scroller); omit for the page"`
	X        *float64 `json:"x,omitempty"`
	Y        *float64 `json:"y,omitempty"`
	DX       float64  `json:"dx,omitempty" jsonschema:"horizontal pixels"`
	DY       float64  `json:"dy,omitempty" jsonschema:"vertical pixels, negative scrolls up (default 600)"`
	Snapshot *bool    `json:"snapshot,omitempty"`
}

type DragIn struct {
	Sess
	From     string   `json:"from,omitempty" jsonschema:"ref to drag"`
	To       string   `json:"to,omitempty" jsonschema:"ref to drop onto"`
	X        *float64 `json:"x,omitempty" jsonschema:"start x when not using refs"`
	Y        *float64 `json:"y,omitempty"`
	X2       *float64 `json:"x2,omitempty" jsonschema:"end x"`
	Y2       *float64 `json:"y2,omitempty"`
	Snapshot *bool    `json:"snapshot,omitempty"`
}

type UploadIn struct {
	Sess
	Ref      string   `json:"ref" jsonschema:"file input, or a button that opens a file chooser"`
	Files    []string `json:"files" jsonschema:"absolute file paths"`
	Snapshot *bool    `json:"snapshot,omitempty"`
}

type DialogIn struct {
	Sess
	Accept *bool  `json:"accept,omitempty" jsonschema:"true = OK, false = Cancel; omit to just read the open dialog"`
	Text   string `json:"text,omitempty" jsonschema:"answer for a prompt() dialog"`
}

type WaitIn struct {
	Sess
	Text      string `json:"text,omitempty" jsonschema:"text to wait for (any frame)"`
	Gone      bool   `json:"gone,omitempty" jsonschema:"wait for the text to disappear instead"`
	TimeoutMS int    `json:"timeoutMs,omitempty" jsonschema:"how long to wait for the text (default 10000)"`
	MS        *int   `json:"ms,omitempty" jsonschema:"instead of text: pause this many milliseconds (1 to 300000)"`
	// Time is in the schema (not only in batch steps) because the single
	// tool's input is strict: an agent's {"time":4000} must not be refused
	// here when the batch step takes it.
	Time *int `json:"time,omitempty" jsonschema:"alias of ms"`
}

type EvalIn struct {
	Sess
	JS string `json:"js" jsonschema:"JavaScript expression evaluated in the page (promises are awaited); returns JSON"`
}

type FetchIn struct {
	Sess
	URL string `json:"url" jsonschema:"http or https URL to download with the current page's cookies, referrer and origin"`
}

type TabsIn struct {
	Sess
	Action   string `json:"action,omitempty" jsonschema:"list (default), new, switch, close"`
	TargetID string `json:"targetId,omitempty" jsonschema:"tab id for switch/close (close defaults to the current tab)"`
	URL      string `json:"url,omitempty" jsonschema:"URL for new"`
	Shared   bool   `json:"shared,omitempty" jsonschema:"switch/close: allow a tab that belongs to another session (default: you only see and touch your own tabs)"`
}

type HistoryIn struct {
	Sess
	Action   string `json:"action" jsonschema:"back, forward or reload"`
	Snapshot *bool  `json:"snapshot,omitempty"`
}

type ScreenshotIn struct {
	Sess
	Full bool `json:"full,omitempty" jsonschema:"capture the full page instead of the viewport"`
}

type EmulateIn struct {
	Sess
	Device      string   `json:"device,omitempty" jsonschema:"preset: iphone-15, pixel-8, ipad, desktop, desktop-hd"`
	Reset       bool     `json:"reset,omitempty" jsonschema:"clear all overrides first"`
	Width       int      `json:"width,omitempty"`
	Height      int      `json:"height,omitempty"`
	Scale       float64  `json:"scale,omitempty" jsonschema:"device pixel ratio"`
	Mobile      bool     `json:"mobile,omitempty"`
	Touch       bool     `json:"touch,omitempty"`
	Latitude    *float64 `json:"latitude,omitempty"`
	Longitude   *float64 `json:"longitude,omitempty"`
	Timezone    string   `json:"timezone,omitempty" jsonschema:"IANA zone, e.g. Europe/Zurich"`
	Locale      string   `json:"locale,omitempty" jsonschema:"e.g. de-CH"`
	ColorScheme string   `json:"colorScheme,omitempty" jsonschema:"light or dark"`
	Offline     *bool    `json:"offline,omitempty"`
	Permissions []string `json:"permissions,omitempty" jsonschema:"pre-grant for the current origin: geolocation, notifications, clipboardReadWrite, camera, microphone"`
}

type ProfileIn struct {
	Action        string `json:"action,omitempty" jsonschema:"list (default), current, chrome-profiles, add, use (make it the default of sessions that name no profile), remove"`
	Name          string `json:"name,omitempty" jsonschema:"profile name; built-ins: default (dedicated ~/.brojev/profile), chrome (the user's real Chrome, attach mode)"`
	Dir           string `json:"dir,omitempty" jsonschema:"add: Chrome user data dir (default ~/.brojev/profiles/<name>); chrome-profiles: dir to inspect"`
	ChromeProfile string `json:"chromeProfile,omitempty" jsonschema:"add: person inside the data dir, e.g. Default or Profile 3 (list them with action=chrome-profiles)"`
	Attach        bool   `json:"attach,omitempty" jsonschema:"add: connect via chrome://inspect remote debugging (needed for the real Chrome dir; avoids navigator.webdriver)"`
	Headless      *bool  `json:"headless,omitempty" jsonschema:"add: launch this profile's Chrome headless (true) or with a window (false), overriding the engine default; omit to keep the default. Applies at the next launch of that Chrome; ignored in attach mode"`
	ShowCursor    *bool  `json:"show_cursor,omitempty" jsonschema:"add: draw a visible pointer, click ripple and typing badge in the page while agents act, so a person watching the window can follow along; omit to keep the default (off). Headed Chrome only; no action is needed from agents"`
	Quit          bool   `json:"quit,omitempty" jsonschema:"use: also close the previous default profile's Chrome"`
	Force         bool   `json:"force,omitempty" jsonschema:"use with quit: close that Chrome even though other sessions are working in it (they lose their tabs)"`
}

type StateIn struct {
	Sess
	Action string `json:"action" jsonschema:"save or load"`
	Path   string `json:"path,omitempty" jsonschema:"JSON file (default: one per session and profile under ~/.brojev, e.g. state.json)"`
}

func (srv *server) register(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "run", Description: "Fast path: complete one browser sub-task autonomously (Jev decides each step in ~200 ms). " +
		"Returns status (done, blocked, stuck, needs_claude, budget, error), the steps taken, and the final page snapshot. " +
		"Give a concrete goal and any values you already know. On needs_claude, blocked or stuck, continue with the primitive tools.",
	}, srv.runTool)
	mcp.AddTool(s, &mcp.Tool{Name: "batch", Description: "Run several primitive actions in one call when you already know the steps, e.g. fill a form and submit: " +
		"[{tool:'type',args:{ref:'e3',text:'Zurich'}},{tool:'click',args:{ref:'e7'}},{tool:'wait',args:{text:'Results'}}]. " +
		"Args are those of the tool of the same name and are checked before anything runs (an unknown or missing argument rejects the whole batch). " +
		"No snapshot between steps (refs from the last snapshot stay valid while their elements exist); " +
		"stops at the first failure and returns one line per step plus a final snapshot. " +
		"Step args: " + batchArgsHelp() + "."}, srv.batchTool)
	mcp.AddTool(s, &mcp.Tool{Name: "snapshot", Description: "List the current page's actionable elements (refs like e12, f2e5 for iframes) and visible text. In-view elements first, then offscreen ones (they can still be used directly)."}, srv.snapshotTool)
	mcp.AddTool(s, &mcp.Tool{Name: "navigate", Description: "Load a URL in the current tab and return the new snapshot."}, action[NavigateIn](srv, "navigate"))
	mcp.AddTool(s, &mcp.Tool{Name: "click", Description: "Click an element by ref (scrolls into view, waits until stable, refuses if covered) or at viewport coordinates. Supports right/double/modifier clicks."}, action[ClickIn](srv, "click"))
	mcp.AddTool(s, &mcp.Tool{Name: "type", Description: "Focus a text field and enter text (replaces content by default). Works for inputs, textareas, contenteditable editors and native date/time inputs."}, action[TypeIn](srv, "type"))
	mcp.AddTool(s, &mcp.Tool{Name: "select", Description: "Choose options of a native <select> by value or label. For custom dropdowns, click instead."}, action[SelectIn](srv, "select"))
	mcp.AddTool(s, &mcp.Tool{Name: "hover", Description: "Move the mouse over an element (reveals hover menus and tooltips)."}, action[RefIn](srv, "hover"))
	mcp.AddTool(s, &mcp.Tool{Name: "key", Description: "Press a key combo on the focused element (Enter, Escape, Tab, arrows, ControlOrMeta+A...), or type text key by key."}, srv.keyTool)
	mcp.AddTool(s, &mcp.Tool{Name: "scroll", Description: "Wheel-scroll the page or a nested scroll container."}, action[ScrollIn](srv, "scroll"))
	mcp.AddTool(s, &mcp.Tool{Name: "drag", Description: "Drag from one element to another (HTML5 drag-and-drop and pointer-based), or between coordinates."}, action[DragIn](srv, "drag"))
	mcp.AddTool(s, &mcp.Tool{Name: "upload", Description: "Attach files to a file input, or to a button that opens a file chooser (the OS dialog is never shown)."}, action[UploadIn](srv, "upload"))
	mcp.AddTool(s, &mcp.Tool{Name: "dialog", Description: "Read or handle an open alert/confirm/prompt/beforeunload dialog. While one is open, other page actions fail."}, srv.dialogTool)
	mcp.AddTool(s, &mcp.Tool{Name: "history", Description: "Go back, forward, or reload the current tab."}, srv.historyTool)
	mcp.AddTool(s, &mcp.Tool{Name: "wait", Description: "Wait until text appears (or disappears with gone) in the page, including iframes, for up to timeoutMs; " +
		"or pause for ms milliseconds (time is an alias). Give exactly one of text and ms. Returns {\"ok\":true,\"ms\":<elapsed>}."}, srv.waitTool)
	mcp.AddTool(s, &mcp.Tool{Name: "screenshot", Description: "Capture the viewport (or full page) as an image, for canvas, maps, charts or visual checks."}, srv.screenshotTool)
	mcp.AddTool(s, &mcp.Tool{Name: "eval", Description: "Evaluate JavaScript in the page's main world and return the JSON result. Use sparingly; prefer the other tools."}, plain[EvalIn](srv, "eval"))
	mcp.AddTool(s, &mcp.Tool{Name: "fetch", Description: "Download a URL as the current page would (its cookies, referrer and origin) and save the body to a file under ~/.brojev/fetched, " +
		"for files behind a login or links that need the page's session. Never use eval for this: its output is truncated. " +
		"Returns {path, size, sha256, mime, status, url, via, credentials}; an HTTP error is reported in status, not as a failure. " +
		"Cross-site CDN URLs (signed video or image links) are retried without cookies when the CDN refuses credentialed requests; credentials says which worked. Limit 500 MB (BROJEV_FETCH_MAX_BYTES)."}, plain[FetchIn](srv, "fetch"))
	mcp.AddTool(s, &mcp.Tool{Name: "tabs", Description: "List, open, switch to, or close tabs. New tabs opened by the page are reported after actions."}, srv.tabsTool)
	mcp.AddTool(s, &mcp.Tool{Name: "downloads", Description: "List downloads (saved to ~/.brojev/downloads under their real names) with state and path; [] when there are none. " +
		"Chrome ignores the download attribute of a link to another origin (a CDN video or PDF): clicking it navigates or plays instead, and nothing is listed. For such a URL use fetch."}, plain[empty](srv, "downloads"))
	mcp.AddTool(s, &mcp.Tool{Name: "emulate", Description: "Emulate a device or environment: viewport/mobile/touch, geolocation, timezone, locale, color scheme, offline, and pre-granted permissions."}, srv.emulateTool)
	mcp.AddTool(s, &mcp.Tool{Name: "profile", Description: "List, inspect or add the Chrome profiles brojev can drive, or set the default one. Each profile keeps its own logins and runs its own Chrome; " +
		"to work on one, pass profile=<name> on the calls of a session. " +
		"The real Chrome profile only with the user's consent: it exposes their personal sessions and sends page text to the Jev API."}, plain[ProfileIn](srv, "profile"))
	mcp.AddTool(s, &mcp.Tool{Name: "state", Description: "Save or load login state (all cookies plus localStorage of the current origin) to a JSON file."}, srv.stateTool)
}

func (srv *server) runTool(ctx context.Context, _ *mcp.CallToolRequest, in RunIn) (*mcp.CallToolResult, any, error) {
	if strings.TrimSpace(in.Goal) == "" {
		return fail(fmt.Errorf("goal required")), nil, nil
	}
	raw, err := srv.call(ctx, "run", in)
	if err != nil {
		return fail(err), nil, nil
	}
	var o struct {
		Status   string  `json:"status"`
		Reason   string  `json:"reason"`
		Answer   string  `json:"answer"`
		Verified *bool   `json:"verified"`
		URL      string  `json:"url"`
		Title    string  `json:"title"`
		Snapshot string  `json:"snapshot"`
		TotalMS  int64   `json:"totalMs"`
		JevCalls int     `json:"jevCalls"`
		CostUSD  float64 `json:"costUsd"`
		Steps    []struct {
			Op     string  `json:"op"`
			Target string  `json:"target"`
			Text   string  `json:"text"`
			Conf   float64 `json:"confidence"`
			Error  string  `json:"error"`
			Note   string  `json:"note"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(raw, &o); err != nil {
		return text(string(raw)), nil, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "status: %s", o.Status)
	if o.Reason != "" {
		fmt.Fprintf(&b, " (%s)", o.Reason)
	}
	if o.Verified != nil {
		fmt.Fprintf(&b, ", expected text visible: %v", *o.Verified)
	}
	fmt.Fprintf(&b, "\n%d steps in %d ms, %d Jev calls, $%.5f\n", len(o.Steps), o.TotalMS, o.JevCalls, o.CostUSD)
	for i, s := range o.Steps {
		fmt.Fprintf(&b, "%d. %s %s", i+1, s.Op, s.Target)
		if s.Text != "" {
			fmt.Fprintf(&b, " <- %q", s.Text)
		}
		if s.Error != "" {
			fmt.Fprintf(&b, " FAILED: %s", s.Error)
		}
		if s.Note != "" {
			fmt.Fprintf(&b, " [%s]", s.Note)
		}
		b.WriteByte('\n')
	}
	if o.Answer != "" {
		fmt.Fprintf(&b, "answer: %s\n", o.Answer)
	}
	if o.Status == "done" {
		b.WriteString("Verify the outcome from the page below; DONE is Jev's judgment, not proof.\n")
	}
	b.WriteString("--- final page ---\n")
	b.WriteString(o.Snapshot)
	return text(b.String()), nil, nil
}

func (srv *server) snapshotTool(ctx context.Context, _ *mcp.CallToolRequest, in SnapshotIn) (*mcp.CallToolResult, any, error) {
	raw, err := srv.call(ctx, "snapshot", in)
	if err != nil {
		return fail(err), nil, nil
	}
	var s struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &s) != nil {
		return text(string(raw)), nil, nil
	}
	return text(s.Text), nil, nil
}

func (srv *server) keyTool(ctx context.Context, req *mcp.CallToolRequest, in KeyIn) (*mcp.CallToolResult, any, error) {
	if in.Combo == "" && in.Text == "" {
		return fail(fmt.Errorf("combo or text required")), nil, nil
	}
	if in.Combo != "" {
		return action[KeyIn](srv, "key")(ctx, req, in)
	}
	return action[KeyIn](srv, "keytype")(ctx, req, in)
}

// waitTool checks the wait mode here, as a batch step is checked, so a
// call with neither or both modes never reaches the engine.
func (srv *server) waitTool(ctx context.Context, req *mcp.CallToolRequest, in WaitIn) (*mcp.CallToolResult, any, error) {
	params, err := toParams(in)
	if err != nil {
		return fail(err), nil, nil
	}
	if err := foldAliases("wait", params); err != nil {
		return fail(fmt.Errorf("wait: %w", err)), nil, nil
	}
	if err := checkWait(params); err != nil {
		return fail(fmt.Errorf("wait: %w", err)), nil, nil
	}
	raw, err := srv.call(ctx, "wait", params)
	if err != nil {
		return fail(err), nil, nil
	}
	return text(string(raw)), nil, nil
}

func (srv *server) dialogTool(ctx context.Context, req *mcp.CallToolRequest, in DialogIn) (*mcp.CallToolResult, any, error) {
	if in.Accept == nil {
		return plain[DialogIn](srv, "dialog")(ctx, req, in)
	}
	return action[DialogIn](srv, "dialog")(ctx, req, in)
}

func (srv *server) historyTool(ctx context.Context, req *mcp.CallToolRequest, in HistoryIn) (*mcp.CallToolResult, any, error) {
	switch in.Action {
	case "back", "forward", "reload":
		return action[HistoryIn](srv, in.Action)(ctx, req, in)
	}
	return fail(fmt.Errorf("action must be back, forward or reload")), nil, nil
}

func (srv *server) tabsTool(ctx context.Context, req *mcp.CallToolRequest, in TabsIn) (*mcp.CallToolResult, any, error) {
	m := map[string]string{"": "tabs", "list": "tabs", "new": "tab_new", "switch": "tab_switch", "close": "tab_close"}
	method, ok := m[in.Action]
	if !ok {
		return fail(fmt.Errorf("action must be list, new, switch or close")), nil, nil
	}
	return plain[TabsIn](srv, method)(ctx, req, in)
}

func (srv *server) screenshotTool(ctx context.Context, _ *mcp.CallToolRequest, in ScreenshotIn) (*mcp.CallToolResult, any, error) {
	raw, err := srv.call(ctx, "screenshot", in)
	if err != nil {
		return fail(err), nil, nil
	}
	var s struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return fail(err), nil, nil
	}
	img, err := os.ReadFile(s.Path)
	if err != nil {
		return fail(err), nil, nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.ImageContent{Data: img, MIMEType: "image/jpeg"},
		&mcp.TextContent{Text: "saved: " + s.Path},
	}}, nil, nil
}

func (srv *server) emulateTool(ctx context.Context, req *mcp.CallToolRequest, in EmulateIn) (*mcp.CallToolResult, any, error) {
	if len(in.Permissions) > 0 {
		if _, err := srv.call(ctx, "grant", map[string]any{"permissions": in.Permissions, "session": in.Session, "profile": in.Profile}); err != nil {
			return fail(err), nil, nil
		}
	}
	return plain[EmulateIn](srv, "emulate")(ctx, req, in)
}

func (srv *server) stateTool(ctx context.Context, req *mcp.CallToolRequest, in StateIn) (*mcp.CallToolResult, any, error) {
	switch in.Action {
	case "save":
		return plain[StateIn](srv, "state_save")(ctx, req, in)
	case "load":
		return plain[StateIn](srv, "state_load")(ctx, req, in)
	}
	return fail(fmt.Errorf("action must be save or load")), nil, nil
}
