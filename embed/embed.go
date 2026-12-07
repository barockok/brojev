// Package embed runs brojev's full engine inside another Go program: every
// MCP tool (run with Jev, the primitives, batch, Turnstile and reCAPTCHA
// handling), without the brojevd unix socket and without a child process.
//
//	eng, err := embed.Start(ctx, embed.Config{
//		Home:     "/var/lib/myapp/brojev",
//		Headless: true,
//		Env:      map[string]string{"OPENROUTER_API_KEY": key},
//	})
//	defer eng.Close(ctx)
//	srv := eng.MCPServer("agent-42") // serve it on any MCP transport
//
// # One engine per process
//
// brojev reads its configuration from the process environment wherever it
// runs (BROJEV_HOME, the API keys, BROJEV_CHROME, BROJEV_CHROME_ARGS,
// TURNSTILE_*, RECAPTCHA_*, JEV_*, TEXT_MODEL_*, CAPSOLVER_API_KEY, ...).
// So there is one engine per process, and Start configures it by writing to
// the process environment:
//
//   - BROJEV_HOME is set to Config.Home.
//   - Every Config.Env entry is set (an empty value unsets the variable).
//   - BROJEV_CDP_URL, BROJEV_NO_SPAWN, BROJEV_PIN_PROFILE,
//     BROJEV_SETTING_PIN_PROFILE, BROJEV_PROFILE, BROJEV_CHROME_PROFILE and
//     BROJEV_ATTACH are unset unless Config.Env names them, so a variable
//     inherited from the embedder's shell cannot point the engine at another
//     Chrome or profile.
//   - $BROJEV_HOME/env (the CLI's key file) is never read: an embedder
//     passes its keys in Config.Env. Other variables already in the process
//     environment (for example an OPENROUTER_API_KEY the embedder exported)
//     are left alone and still apply.
//
// A second Start while an engine is running returns an error. After Close a
// new Start is allowed; the environment Start wrote stays as it was.
//
// # Sessions
//
// A session is one browser window on one profile. MCPServer(base) and
// Do(ctx, base, ...) act for a session base; a call that passes the param
// "session":"name" uses the window base#name, and a call without it uses
// the base's own window on that profile (key base@profile). Keys are what
// Sessions reports and CloseSession takes. Unlike the socket daemon, which
// closes a brojev-mcp process's windows when it exits, the embedded engine
// never closes sessions on its own: use Sessions (LastUsed) and CloseSession
// to retire idle ones. At most 8 named sessions run at a time.
//
// With Config.KeepSessions, sessions also survive a restart: Close then
// Start on the same Home, and a call with the same session base and
// "session" name finds its tabs again (the same target ids). Restored
// sessions show up in Sessions once their profile's Chrome is used.
//
// # Chrome
//
// Chrome is launched on the first call that needs it, one per profile data
// dir under Home, and it outlives Close, as it outlives the daemon: the next
// Start (or a brojev daemon on the same Home) reattaches to it, so logins and
// windows survive a restart of the embedding program. Engine log lines go
// to the standard library logger; Chrome's own output to Home/chrome.log.
//
// # Files the engine writes
//
// Under Home: downloads/ (browser downloads under their real names),
// shots/ (screenshots), and fetched/ (the fetch tool). fetch downloads a URL
// with the current page's cookies, referrer and origin and saves the body
// as Home/fetched/<random id>.<ext> (dir 0700, file 0600); its result is
//
//	{"path":"<Home>/fetched/1f0c...e2.pdf","size":3146505,"sha256":"<hex>","mime":"application/pdf","status":200,"url":"<url>","via":"network","credentials":"include"}
//
// via is "network" when Chrome loaded it for the frame
// (Network.loadNetworkResource) and "page" when the page's own fetch() did
// (the fallback when Chrome refuses or blocks it). credentials is "include"
// when the page's cookies were sent, and "omit" or "same-origin" when a
// cross-site server (a CDN answering "Access-Control-Allow-Origin: *" or
// with Cross-Origin-Resource-Policy) only allowed the request without
// them. When every attempt fails the error names each one and its reason.
// An HTTP error is a result with its status, not an error. Bodies over 500 MB fail and leave no file; set
// BROJEV_FETCH_MAX_BYTES (in Config.Env, or the process environment) for
// another limit. Nothing cleans these dirs up: the embedder owns them.
//
// // # Profiles and headless
//
// Home/config.json lists the profiles (the same file `brojev profile`
// writes). Config.Headless is the engine-wide default; a profile's own
// "headless" overrides it for the Chrome launched on that profile, and the
// built-in "default" profile takes one too:
//
//	{
//	  "active": "default",
//	  "profiles": {
//	    "default": {"headless": false},
//	    "ig-ai":   {"dir": "/var/lib/myapp/brojev/profiles/ig-ai", "headless": true},
//	    "zidni":   {"dir": "/var/lib/myapp/chrome-zidni", "attach": true}
//	  }
//	}
//
// The setting is read when Chrome is launched; a Chrome already running on
// that profile's dir keeps its mode until it is quit. An attach-mode
// profile joins a Chrome that is already running, so "headless" is ignored
// there.
//
// # Visible pointer
//
// A profile may also set "show_cursor": true (or false) to draw an artificial
// pointer in the page while the agent acts: the pointer glides to each target
// and waits to arrive before the real input is sent, a ripple marks clicks, a
// "typing" badge and a field outline show text entry, and a small arrow hints
// at a scroll. It is for a person watching a headed window (transmid sets it
// per profile), drawn over CDP by brojev with nothing installed in Chrome.
// Config.ShowCursor is the default for profiles that do not say; the setting
// is read on every call, so editing config.json needs no restart. It does
// nothing in a headless Chrome. The overlay is never in screenshots or
// snapshots that agents receive, takes no clicks, and has no layout effect;
// agents need not do anything. BROJEV_CURSOR_MS sets the pointer's travel time.
//
//	"default": {"show_cursor": true}
//
// # Secrets
//
// Config.Secrets lets an agent type a password it never sees. The agent
// calls type with the text {{secret:instagram/password}} (a reference: the
// whole text matches ^\{\{secret:[^{}\s]+\}\}$). The engine finds and
// focuses the field, reads the frame URLs from the CDP frame tree, calls the
// resolver with a SecretRequest (the reference, profile, session key,
// top-level and frame URLs, the element's tag and input type), and inserts
// the value it returns. A resolver should check the URLs, so a reference
// only ever types into the site it belongs to.
//
//	Secrets: func(ctx context.Context, r embed.SecretRequest) (string, error) {
//		if r.Ref != "{{secret:instagram/password}}" || !strings.HasPrefix(r.FrameURL, "https://www.instagram.com/") {
//			return "", errors.New("that secret is not for this page")
//		}
//		return vault.Get(ctx, "instagram/password")
//	}
//
// The value reaches the field and nothing else: not the tool result, the
// batch step text, logs, the cursor overlay or the run agent's models, where
// the reference is shown instead. The field is marked inside brojev's
// isolated world, where the page cannot see or clear the mark: snapshots
// mask its value whatever its type attribute becomes (a "show password"
// toggle), type with append and key typing text (or copying or cutting) are
// refused on it, and a normal type replaces the value and clears the mark.
// A reference, or any text containing "{{secret:", is refused with no side
// effect in every other place text is accepted (key, dialog, run goal and
// values, eval, navigate, tabs, fetch, select), and a near-miss is refused in
// type. With Secrets nil a reference is refused too, and plain text behaves
// as before. Limits: the page itself can read what is typed into it, and so
// can eval (main world) and a screenshot of a field showing plain text.
package embed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/barockok/brojev/internal/daemon"
	"github.com/barockok/brojev/internal/mcpserver"
	"github.com/barockok/brojev/internal/secret"
)

// Config configures the engine. See the package doc for how it reaches the
// process environment.
type Config struct {
	// Home is the engine's state dir: config.json (profiles), the built-in
	// "default" profile dir, downloads, screenshots, files saved by the
	// fetch tool (Home/fetched), saved state, chrome.log.
	// Required; made absolute and created if missing.
	Home string
	// Headless launches Chrome without a window. It is the default for every
	// profile; a profile's "headless" in Home/config.json overrides it (see
	// the package doc).
	Headless bool
	// ShowCursor draws a visible pointer, click ripple and typing badge in
	// the page while an agent acts, so a person watching a headed window can
	// follow along. It is the default for every profile; a profile's
	// "show_cursor" in Home/config.json overrides it (see the package doc).
	// Off by default, and never drawn in a headless Chrome. The travel time
	// is BROJEV_CURSOR_MS (milliseconds, default 250, 0 to jump), set in Env.
	ShowCursor bool
	// Env is set into the process environment at Start, e.g.
	// TYPESAFE_API_KEY, JEV_API_KEY, OPENROUTER_API_KEY, TEXT_MODEL_API_KEY,
	// CAPSOLVER_API_KEY, JEV_PROVIDER, TURNSTILE_*, RECAPTCHA_*,
	// BROJEV_CHROME, BROJEV_CHROME_ARGS. An empty value unsets the variable.
	Env map[string]string
	// KeepSessions makes sessions survive a restart of the embedding
	// program. Chrome keeps running across Close and Start, but a new
	// engine knows no sessions, so an agent's old tabs would belong to
	// nobody. With KeepSessions the engine saves each named session (key,
	// profile, the tabs it owns, its current tab) to Home/sessions.json
	// whenever that changes, and the next Start on the same Home gives each
	// session back the tabs that still exist, when its profile's Chrome is
	// first used. Close never closes tabs, so they are there to restore.
	KeepSessions bool
	// Secrets lets agents type a secret they never see. An agent passes the
	// reference {{secret:name}} as the whole text of the type tool, and
	// the engine calls Secrets with it after the field is found and focused,
	// immediately before the text is inserted, and types the value it
	// returns. Nil (the default) turns the feature off: such a type call
	// fails and types nothing. See "Secrets" in the package doc.
	Secrets SecretResolver
}

// SecretRequest is what the engine tells a SecretResolver about one typing
// of a secret reference. URLs come from the CDP frame tree at that moment.
type SecretRequest = secret.Request

// SecretResolver returns the value for r.Ref, or an error. The error text
// reaches the agent unchanged, so it must not contain the value. It runs
// inside the type call and should return quickly; ctx ends with the call.
type SecretResolver = secret.Resolver

// strayEnv are variables that redirect the engine to another Chrome, profile
// or daemon. Inherited values are dropped unless Config.Env sets them.
var strayEnv = []string{
	"BROJEV_CDP_URL", "BROJEV_NO_SPAWN", mcpserver.PinEnv, "BROJEV_SETTING_PIN_PROFILE",
	"BROJEV_PROFILE", "BROJEV_CHROME_PROFILE", "BROJEV_ATTACH",
}

var (
	startMu sync.Mutex
	running *Engine
)

// Engine is the embedded brojev engine.
type Engine struct {
	srv *daemon.Server

	mu     sync.Mutex
	closed bool
}

// Start configures the process environment from cfg and starts the engine.
// It does not launch Chrome; the first call that needs a browser does.
func Start(ctx context.Context, cfg Config) (*Engine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cfg.Home == "" {
		return nil, errors.New("embed: Config.Home is required")
	}
	home, err := filepath.Abs(cfg.Home)
	if err != nil {
		return nil, fmt.Errorf("embed: home: %w", err)
	}
	if v, ok := cfg.Env["BROJEV_HOME"]; ok && v != "" && filepath.Clean(v) != home {
		return nil, errors.New("embed: set the home with Config.Home, not Config.Env[\"BROJEV_HOME\"]")
	}
	startMu.Lock()
	defer startMu.Unlock()
	if running != nil {
		return nil, errors.New("embed: an engine is already running in this process (brojev reads its configuration from the process environment, so there is one engine per process)")
	}
	for _, k := range strayEnv {
		if _, given := cfg.Env[k]; !given {
			os.Unsetenv(k)
		}
	}
	for k, v := range cfg.Env {
		if k == "BROJEV_HOME" {
			continue
		}
		if v == "" {
			os.Unsetenv(k)
		} else if err := os.Setenv(k, v); err != nil {
			return nil, fmt.Errorf("embed: env %s: %w", k, err)
		}
	}
	if err := os.Setenv("BROJEV_HOME", home); err != nil {
		return nil, err
	}
	srv := &daemon.Server{Headless: cfg.Headless, ShowCursor: cfg.ShowCursor, NoEnvFile: true, KeepSessions: cfg.KeepSessions, Secrets: cfg.Secrets}
	if err := srv.Init(); err != nil {
		return nil, fmt.Errorf("embed: %w", err)
	}
	running = &Engine{srv: srv}
	return running, nil
}

var errClosed = errors.New("embed: engine closed")

func (e *Engine) live() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return errClosed
	}
	return nil
}

// MCPServer returns brojev's full MCP tool set (the same tools and
// instructions as `brojev mcp`) running against this engine, for any MCP
// transport. sessionBase names its windows (see the package doc); empty
// picks a random one. Several servers with different bases can share the
// engine. A BROJEV_PIN_PROFILE given in Config.Env pins every server to
// that profile.
func (e *Engine) MCPServer(sessionBase string) *mcp.Server {
	return mcpserver.NewWithCaller(caller{e}, mcpserver.Options{SessionBase: sessionBase, Pin: os.Getenv(mcpserver.PinEnv)})
}

// caller runs MCP tool calls in-process.
type caller struct{ e *Engine }

func (c caller) Call(ctx context.Context, session, method string, params any) (json.RawMessage, error) {
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		raw = b
	}
	return c.e.Do(ctx, session, method, raw)
}

// Do runs one engine request (a daemon method such as "navigate",
// "snapshot", "run" or "profile", with that method's JSON params) for the
// session base session, and returns its JSON result. It is the layer under
// MCPServer, for callers that want structured results instead of MCP text.
func (e *Engine) Do(ctx context.Context, session, method string, params json.RawMessage) (json.RawMessage, error) {
	if err := e.live(); err != nil {
		return nil, err
	}
	return e.srv.Do(ctx, session, method, params)
}

// Session describes one live session (one window on one profile).
type Session struct {
	Key      string    `json:"key"`            // what CloseSession takes
	Base     string    `json:"base"`           // the session base it belongs to
	Name     string    `json:"name,omitempty"` // the "session" param; empty for the base's own window
	Profile  string    `json:"profile"`
	LastUsed time.Time `json:"lastUsed"` // when a request last started on it
	Tabs     int       `json:"tabs"`     // tabs it owns
	Default  bool      `json:"default,omitempty"`
}

// Sessions lists the live sessions, most recently used first.
func (e *Engine) Sessions() []Session {
	in := e.srv.Sessions()
	out := make([]Session, len(in))
	for i, s := range in {
		out[i] = Session(s)
	}
	return out
}

// CloseSession closes the tabs of the session with this key and forgets it.
// It waits for a request of that session that is still running. The default
// session (calls with an empty session base) is shared and cannot be closed.
func (e *Engine) CloseSession(ctx context.Context, key string) error {
	if err := e.live(); err != nil {
		return err
	}
	return e.srv.CloseSession(ctx, key)
}

// Profiles lists the names of the Chrome profiles the engine can drive
// (the built-in "default" and "chrome", plus those added with the profile
// tool, stored in Home/config.json).
func (e *Engine) Profiles(ctx context.Context) ([]string, error) {
	raw, err := e.Do(ctx, "", "profile", json.RawMessage(`{"action":"list"}`))
	if err != nil {
		return nil, err
	}
	var list []daemon.ProfileInfo
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	names := make([]string, len(list))
	for i, p := range list {
		names[i] = p.Name
	}
	return names, nil
}

// Close drops every browser connection and session and frees the process's
// engine slot, so Start may be called again. Chrome keeps running (see the
// package doc), and so do the sessions' tabs: Close never closes them, so
// with KeepSessions the next Start gives them back to their sessions. Quit
// Chrome yourself if the program should leave nothing behind.
func (e *Engine) Close(ctx context.Context) error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	e.mu.Unlock()
	err := e.srv.Close(ctx)
	startMu.Lock()
	if running == e {
		running = nil
	}
	startMu.Unlock()
	return err
}
