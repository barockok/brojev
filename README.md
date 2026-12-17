# brojev

A fast browser agent for Claude Code. One Go binary, its own Chrome DevTools Protocol engine, no Playwright, no browser extension.

- **`run`**: hand over a whole browser sub-task. [TypeSafe's Jev](https://docs.typesafe.ai) (through OpenRouter) picks each action (operation and target in one request, about 300 to 550 ms through OpenRouter), brojev executes it with real input events, and the task usually finishes in 1 to 10 seconds for a fraction of a cent.
- **`batch`**: several primitive steps you already know (fill a form, set filters, submit) in one call: no snapshot between steps, stops at the first failure, one snapshot at the end. Fewer agent turns than one primitive per call.
- **Primitives**: snapshot, click, type, select, key, hover, scroll, drag, upload, dialog, tabs, history, wait, screenshot, eval, fetch, emulate, state, downloads. Use them when `run` hands back, or for exact control. They cover what Playwright covers: iframes (including cross-site, out-of-process ones), open shadow DOM, JS dialogs, file choosers, downloads, popups, HTML5 and pointer drag, nested scrolling, macOS editing shortcuts, device emulation, cookies and storage.

## Install

Requirements: Google Chrome (or Chromium) on macOS or Linux, and your own [OpenRouter API key](https://openrouter.ai/settings/keys) for `run`, billed to your OpenRouter account. The primitives work without a key.

```sh
claude plugin marketplace add barockok/brojev
claude plugin install brojev@brojev
```

Then start Claude Code and run `/brojev:setup`: it checks Chrome and the daemon, walks you through the API key and the Chrome profile choice, and runs a smoke test.

At session start the plugin's hook downloads the release binary for your platform (macOS or Linux, arm64 or amd64) into the plugin data directory (`~/.claude/plugins/data/<plugin id>/bin/<version>/`), verifies its checksum, removes older versions, and links it to `~/.brojev/bin/brojev`. Without a matching release it builds from source if Go 1.25+ is installed, and swaps in the release binary once one is available. Uninstalling the plugin removes the data directory.

### API keys

`run` needs one key: `openrouter_api_key`. It pays for Jev (OpenRouter serves TypeSafe's System One API at TypeSafe's own token price, $0.042 per million input tokens, output free) and for the helper model that writes form text you did not pass in `values`. Claude Code asks for it on install, marks it sensitive, keeps it in your OS keychain and hands it to the brojev MCP server. To set it from the shell instead:

```sh
claude plugin install brojev@brojev --config openrouter_api_key=...
```

Optional: a `typesafe_api_key` ([console.typesafe.ai/keys](https://console.typesafe.ai/keys)) lets brojev call Jev at TypeSafe directly, which saves about 200 ms per step; the helper still uses OpenRouter. The `jev_provider` setting (`JEV_PROVIDER` outside Claude Code) picks the route:

| `jev_provider` | Jev is called at | Needs |
|---|---|---|
| `auto` (default) | TypeSafe when a TypeSafe key is set, otherwise OpenRouter | either key |
| `openrouter` | OpenRouter, even if a TypeSafe key is set | `openrouter_api_key` |
| `typesafe` | TypeSafe | `typesafe_api_key` |

Change it in the plugin settings (`/plugin`), or set it at install with `--config jev_provider=typesafe`; the next `run` uses it, and `brojev doctor` shows the active route.

Outside Claude Code (the CLI, or if you prefer a file), keys can also come from the environment or `~/.brojev/env`; plugin settings win when both are set:

```sh
mkdir -p ~/.brojev && printf 'OPENROUTER_API_KEY=...\n' > ~/.brojev/env && chmod 600 ~/.brojev/env
export PATH="$HOME/.brojev/bin:$PATH"   # optional: the brojev CLI
brojev doctor                           # checks Chrome, daemon, connection, keys
```

### Updating

Claude Code turns auto-update off by default for third-party marketplaces, so new brojev releases arrive only when you ask:

```sh
claude plugin marketplace update brojev
claude plugin update brojev@brojev
```

Or turn on auto-update for the `brojev` marketplace in `/plugin` (Marketplaces). Each release is a new plugin version pinned to its git tag; the next session start installs the matching binary, removes the old one, and replaces a running brojev daemon from the previous version (Chrome keeps running; an attached personal Chrome asks for "Allow" once more).

In Claude Code the tools appear as `mcp__plugin_brojev_brojev__run`, `..._snapshot`, and so on, and the `brojev` skill explains when to use which.

On Linux, brojev adds `--no-sandbox` when it runs as root (containers), since Chrome refuses to start sandboxed as root. On a machine without a display, set `BROJEV_HEADLESS=1` (in the environment or `~/.brojev/env`) so the daemon starts Chrome headless.

### From source

```sh
git clone https://github.com/barockok/brojev && cd brojev
claude --plugin-dir .        # rebuilds build/brojev whenever the source changes
go test ./...                # unit tests
BROJEV_E2E=1 go test ./internal/page/ ./internal/mcpserver/   # against real headless Chrome
```

Releases:

1. Set the new version in `.claude-plugin/plugin.json` and the matching `ref` (`v<version>`) in `.claude-plugin/marketplace.json`; `scripts/check-version.sh` verifies they agree (CI runs it too).
2. Commit, tag `v<version>`, and push the commit and the tag together.
3. The release workflow checks the tag against both files, runs the tests, and publishes the binaries with `checksums.txt` through GoReleaser. Users get the update via the marketplace (see Updating).

## Data and privacy

brojev runs locally. What leaves your machine:

| Call | Sent | When |
|---|---|---|
| Jev, through OpenRouter (`openrouter.ai`) to TypeSafe, or `api.typesafe.ai` directly with a TypeSafe key | the goal, the `values` you pass, the page URL, title and snapshot (element roles, names, field values, visible text; password values are masked) | each `run` step |
| Helper model on OpenRouter | the goal, the target field and the snapshot | only when `run` must write field text you did not provide, or with `answer` |
| Jev with an image (`TURNSTILE_VISUAL=jev`) | a clipped PNG around the Turnstile widget | only when the in-page click fails and the visual phase is enabled |
| Jev with images (reCAPTCHA grid) | one PNG of the challenge grid (Google's images only, never the rest of the page) plus one PNG per tile, with the target name from the challenge text | only when a reCAPTCHA v2 image challenge opens and the grid solve is on (`RECAPTCHA_VISUAL=off` turns it off) |
| CapSolver (`api.capsolver.com`) | page URL, Turnstile sitekey, `data-action`, `data-cdata`; for reCAPTCHA v2 the page URL and sitekey | only when an in-page attempt (Turnstile) or the click and grid solve (reCAPTCHA) fail and `CAPSOLVER_API_KEY` is set |
| Claude | tool results (snapshots, screenshots, eval output) | every MCP call, as part of your Claude Code conversation |

The primitives (`snapshot`, `click`, ...) call no third-party service unless the Turnstile or reCAPTCHA resolver runs its visual or CapSolver fallback. With a personal Chrome profile (attach mode) the snapshot can contain whatever that page shows, including logged-in content: use a dedicated profile for anything you would not paste into a chat.

Local state lives in `~/.brojev` (profiles, downloads, saved cookie/storage state, keys in `env`, daemon log). The daemon listens only on a unix socket readable by your user; launched Chrome exposes its debug port on 127.0.0.1, so other local programs running as you could connect to it while it is open.

## Cloudflare Turnstile

brojev detects Turnstile widgets and resolves them itself, on every page call: after navigation and each action, before snapshots, and inside every `run` step. The calling agent does not get a captcha step.

1. In-page attempt: brojev clicks the widget's checkbox inside its iframe, or the widget's left-center when it draws in a closed shadow root without a frame, and waits up to 8 seconds for the `cf-turnstile-response` token. Widgets that pass without interaction are picked up by the same poll.
2. Visual click (opt-in): when `TURNSTILE_VISUAL=jev` is set and the in-page attempt fails, brojev captures a clipped PNG around the widget, asks Jev for the checkbox box, `noul` presence and widget state, then clicks the returned box. Cost is about $0.00005 to $0.00025 per attempt and latency is a few hundred milliseconds. This is useful when a theme, language or layout moves the checkbox away from the blind left-center point. It needs a Jev key.
3. CapSolver fallback: if the earlier steps fail and `CAPSOLVER_API_KEY` is set, brojev sends the page URL, sitekey, `data-action` and `data-cdata` to CapSolver (`AntiTurnstileTaskProxyLess`), then injects the returned token into the response input. CapSolver lists Turnstile at $1.20 per 1,000 solves, so about $0.0012 per task. Without a key, brojev stays in-page and visual only.

Full-page challenges ("Just a moment...", "Performing security verification") are handled too. Their checkbox sits in a `challenges.cloudflare.com` frame, usually inside a closed shadow root, and they pass by leaving the challenge page rather than by a token. brojev waits up to 8 seconds for that frame through the CDP frame tree (many challenges pass on their own meanwhile), clicks the checkbox inside it, or the frame's left-center when the checkbox is out of reach, and then, with `TURNSTILE_VISUAL=jev`, runs the visual click on a clip around the frame (the middle of the viewport when no frame renders). Success is the challenge page going away. CapSolver is not used here: a form token does not clear a full-page challenge.

The whole attempt is bounded by `TURNSTILE_TIMEOUT_MS` (default 60000), `RECAPTCHA_VISUAL` (`off` disables the Jev image-grid solve, which is otherwise on when a Jev key is set), `RECAPTCHA_TIMEOUT_MS` (default 90000), with at most two attempts per widget (or per challenged host) on a page. When a widget is present, replies and snapshots carry one line:

```
TURNSTILE: solved
TURNSTILE: unresolved (in-page attempt failed; CapSolver not configured)
TURNSTILE: interstitial (full-page Cloudflare challenge; in-page click did not pass; visual: checkbox not located (present=false conf=0.00))
```

Limits: a full-page challenge that never renders its frame, or that rejects the browser or its IP whatever is clicked, stays unresolved and is reported; `run` then returns `blocked` with the reason. Token injection covers standard form posts; callback-only widgets that never read the response input may stay unresolved. The visual phase was validated against Cloudflare's `3x` key and local widgets through TypeSafe; image routing through OpenRouter is untested. Set `CAPSOLVER_API_KEY` in `~/.brojev/env` or the plugin settings, and `TURNSTILE_VISUAL=jev` in `~/.brojev/env` or the environment, to enable the fallbacks for every session; `brojev doctor` shows what is configured.

## Google reCAPTCHA

brojev detects reCAPTCHA v2 widgets (checkbox, compact and invisible, plain and Enterprise) and resolves them itself, at the same points as Turnstile. The calling agent does not get a captcha step. reCAPTCHA v3 has no interface and nothing to solve in the page, so it is not handled; audio challenges and hCaptcha are not handled either.

1. Checkbox click: brojev clicks "I'm not a robot" with real input through the frame offsets and waits up to 6 seconds for a token (the `g-recaptcha-response` textarea), an open image challenge, or a block notice. Many sessions pass here.
2. Image grid (on by default when a Jev key is set): when the image challenge opens, brojev sends only the challenge grid, never the page, to Jev: the whole grid and one image per tile, in separate requests. It clicks the tiles Jev picks with real input at jittered points, then presses Verify (or Skip when nothing matches). Refreshing grids ("click verify once there are none left") are re-read after each batch of picks, asking only about the replaced tiles. When Google asks for more ("please select all matching images", "please also check the new images") brojev lowers its bar once and takes the best tile left, or reloads the challenge when there is none. It stops after 6 Verify clicks, 20 Jev asks or the timeout. `RECAPTCHA_VISUAL=off` turns this step off. Cost is about $0.001 per grid read, so $0.003 to $0.009 per headed solve in the spike. brojev prints the reason when Jev cannot take images (no key, or the setting is off).
3. CapSolver fallback: if the earlier steps fail and `CAPSOLVER_API_KEY` is set, brojev sends the page URL and sitekey to CapSolver (`ReCaptchaV2TaskProxyLess`, or `ReCaptchaV2EnterpriseTaskProxyLess`), fills every `g-recaptcha-response` textarea with the returned token, hides an image challenge that is still open (its backdrop would catch every click on the page), and calls the widget callback (`data-callback`, else the callback registered in `___grecaptcha_cfg`). CapSolver lists reCAPTCHA v2 at about $0.0008 per solve ($0.0010 Enterprise). An invisible widget is handled only once its image challenge is open.

The whole attempt is bounded by `RECAPTCHA_TIMEOUT_MS` (default 90000), with at most two attempts per page and sitekey. Replies and snapshots carry one line only when a widget was handled or could not be (an invisible widget with nothing open, and pages without a widget, show nothing):

```
RECAPTCHA: solved
RECAPTCHA: unresolved (grid solve gave up after 6 verifies; CapSolver not configured)
RECAPTCHA: unresolved (Google blocked this browser: Try again later ...)
```

Limits: the grid solve works in headed Chrome (9 of 10 attempts in the spike, median 19 seconds) and poorly in headless Chrome (3 of 10: Google trusts a headless browser less and keeps asking again). The spike used fresh profiles, one network address and Google's demo page, so treat the numbers as a guide. If Google shows its "try again later" notice, brojev stops and reports it; repeated attempts from one address make that more likely. Image routing through OpenRouter is untested. Without a Jev key only the checkbox click and CapSolver apply; `brojev doctor` shows whether the grid solve is on.

## How it works

```
Claude Code --stdio--> brojev mcp --unix socket--> brojevd --one CDP WebSocket per profile--> Chrome (~/.brojev/profile, ...)
                                                      |
                                                      +-- run: snapshot -> 1 Jev request -> validate -> execute -> repeat
```

- **brojevd** is a background daemon that owns the browser connections (one per Chrome profile in use), so tabs, refs and logins persist across tool calls and Claude sessions. It is started automatically.
- **Dedicated profile**: Chrome runs on `~/.brojev/profile`, separate from your normal browsing. Log in to sites there once.
- **Sessions and profiles**: a session is one browser window on one profile. An agent names a session to get a window of its own and passes `profile` to open it on another profile, so one agent can work on several profiles side by side, each in its own Chrome. A session never changes profile. To keep an agent on a single profile, set the plugin's "Pin to one Chrome profile" setting (or `BROJEV_PIN_PROFILE` in the MCP server's env): it then cannot pick another profile or change the profile list.
- **Snapshot**: one isolated-world script per frame, all frames in parallel. Elements get stable refs (`e12`, `f2e5` for frame 2). Names follow the accessibility name rules, so a calendar cell reads "Friday, November 20, 2026".
- **Actionability**: before input, the target is scrolled into view, checked for a stable box, and hit-tested at up to five points. Clicks on covered elements are refused instead of landing on an overlay.
- **Jev loop**: per step, one request carries an operation question plus one target question per operation (CLICK, TYPE_TEXT, SELECT, HOVER, DRAG, UPLOAD, PRESS_KEY, SCROLL, BACK, WAIT, dialog accept/dismiss, DONE, BLOCKED). Options are restricted by construction to elements the operation can act on. Answers are validated before anything executes. Values Claude provides become field/value pairs, so typing needs no text model. Low confidence, stalls, or repeated failures hand control back to Claude with the current page.

## CLI

```sh
brojev run --url https://en.wikipedia.org --value "search=Gödel's incompleteness theorems" "Open the article about Gödel's incompleteness theorems"
brojev snapshot | brojev click e12 | brojev type e4 "Zurich" | brojev key Enter | brojev screenshot
brojev bench eval/tasks.json           # Jev loop on the live task suite
brojev stop                            # stop the daemon (Chrome keeps running)
```

Profiles (each with its own logins and its own Chrome; `*` marks the default one, used by sessions that name no profile):

```sh
brojev profile                                   # list
brojev profile add work                          # new dedicated profile in ~/.brojev/profiles/work
brojev profile chrome-profiles                   # people inside your real Chrome
brojev profile add me --dir "~/Library/Application Support/Google/Chrome" --chrome-profile "Profile 3"   # attach mode is forced for the real dir
brojev profile use work [--quit]                 # make it the default; --quit closes the previous default's Chrome
brojev navigate '{"url":"https://example.com","profile":"work"}'   # one call on another profile
brojev profile add bot --headless                # this profile's Chrome always runs headless
brojev profile add default --headless=false      # the built-in default runs with a window even under BROJEV_HEADLESS=1
brojev profile add watched --show-cursor         # draw a visible pointer while agents act (headed Chrome only)
```

Profiles live in `~/.brojev/config.json` (`$BROJEV_HOME/config.json`), which you can also write yourself. A profile's optional `"headless": true|false` overrides the engine-wide default (`brojev daemon --headless`, `BROJEV_HEADLESS=1`, `embed.Config.Headless`) for the Chrome brojev launches on it; leave it out to use the default. The built-in `default` profile takes it too (its `dir` stays `~/.brojev/profile`). The setting is read when brojev launches that profile's Chrome: a Chrome already running on the profile's data dir is reattached in whatever mode it runs, so quit it (for example `brojev profile use other --quit`) for a change to apply. An attach-mode profile joins a Chrome that is already running, so `headless` is ignored there (and dropped by `profile add`). `brojev profile` lists headless profiles with a `headless` tag, and the profile tool's `list` and `current` report `headless` (the profile's own setting) and `launchHeadless` (what the next launch uses).

```json
{
  "active": "default",
  "profiles": {
    "default": {"headless": false},
    "ig-ai":   {"dir": "/Users/me/.brojev/profiles/ig-ai", "headless": true},
    "zidni":   {"dir": "/Users/me/Library/Application Support/Google/Chrome", "chromeProfile": "Profile 3", "attach": true}
  }
}
```

### Visible pointer

A person watching a headed window sees nothing to follow when an agent acts, because brojev's input is CDP events that move no on-screen cursor. A profile may set `"show_cursor": true` (default false; `brojev profile add NAME --show-cursor`, the profile tool's `show_cursor`, or `embed.Config.ShowCursor` as the engine default) and brojev draws one over CDP, with nothing installed in Chrome:

- a pointer that glides (ease in and out) to each target before the real input is sent, so you see it arrive and then the click; the action waits for the trip, 250 ms by default, `BROJEV_CURSOR_MS` to change it (0 jumps);
- a ripple at each click (another colour for a right or middle click, two rings for a double click), the pointer carrying a drag from press to release, a small arrow for a scroll, and for typing a soft outline around the field plus a "typing" badge beside the pointer; select and upload count as a click on the element;
- it fades out after 3 s idle, and is removed when the setting is turned off or the tab closes.

It is a fixed-position host element on the page with a closed shadow root, `pointer-events: none`, the largest z-index and no layout effect (so `document.elementFromPoint` never returns it), injected for every new document of the tab so it survives navigation, in the top frame only (coordinates are viewport coordinates, which covers iframes). It hides itself (display none) while a screenshot is taken and comes back afterwards, so agents never see it in pixels; it is never in snapshot elements or text (closed shadow root). If it cannot be drawn on a page (a closed target, a `chrome://` page) it is skipped silently; an action never fails because of it. It does nothing in a headless Chrome, and costs nothing there. The setting is read on every call, so editing config.json needs no restart. Agents need not do anything.

To see it, run the demo (headed Chrome, a login-like page, slowed down; needs ffmpeg for the video): `BROJEV_E2E=1 BROJEV_HEADED=1 BROJEV_CURSOR_DEMO=1 BROJEV_CURSOR_DEMO_DIR=/some/dir go test ./internal/page -run TestCursorDemo -v` writes `demo.mp4` and `sheet.png` there.

Environment: `BROJEV_HOME` (default `~/.brojev`), `BROJEV_PROFILE` (ad hoc Chrome data dir for the daemon, which then drives only that one and refuses a profile chosen per session; `BROJEV_CHROME_PROFILE` picks a person in it), `BROJEV_PIN_PROFILE` (in the MCP server's env: the only profile that server's agents may use), `BROJEV_HEADLESS=1`, `BROJEV_CURSOR_MS` (pointer travel time in milliseconds when `show_cursor` is on, default 250, 0 to jump), `BROJEV_ATTACH=1` (connect through `chrome://inspect/#remote-debugging` instead of launching with a debug port), `BROJEV_CHROME` (binary path), `BROJEV_CHROME_ARGS` (extra Chrome flags, space separated; a profile's own `chrome` and `chrome_args` in `config.json` override the binary and add flags after these, for that profile only), `BROJEV_CDP_URL` (DevTools HTTP base of a Chrome you run, e.g. `http://127.0.0.1:9223`: the daemon attaches to it and never launches, quits or relaunches it; choosing or switching profiles is refused; the daemon keeps one idle `about:blank#brojev-guard` tab open, hidden from `tabs`, so the window never closes), `BROJEV_NO_SPAWN=1` (clients never start or replace the daemon and `brojev stop` is refused; they fail if it is not running or runs another version. The daemon itself still accepts `shutdown` from any socket client), `CAPSOLVER_API_KEY` (optional Turnstile and reCAPTCHA v2 fallback), `TURNSTILE_VISUAL` (`jev` adds the image click before CapSolver), `TURNSTILE_TIMEOUT_MS` (default 60000), `TYPESAFE_MODEL`, `JEV_PROVIDER` (`auto`, `openrouter` or `typesafe`), `JEV_ENDPOINT` (Jev URL override), `TEXT_MODEL`, `TEXT_MODEL_BASE_URL`.

## Shared host daemon

One daemon on a host can serve several clients, for example agents in containers, so they share one browser and its logins:

- **Daemon**: runs on the host as one uid, with `BROJEV_CDP_URL` pointing at a Chrome the operator starts and manages (e.g. `--remote-debugging-port=9223 --remote-debugging-address=127.0.0.1`). brojev never launches or quits that Chrome; its guard tab keeps the window open when every other tab closes, and profile switching is refused.
- **Clients**: run `brojev mcp` as the same uid, with `BROJEV_HOME` pointing at the bind-mounted directory that holds the host's `brojevd.sock`, and `BROJEV_NO_SPAWN=1` so they never start a daemon of their own. Keep that path short (100 bytes or less including `/brojevd.sock`) on both sides, or the socket falls back to a per-home path in `/tmp`.
- **Permissions**: the socket is mode 0600, so the client uid must match the daemon uid.
- **Versions**: the host daemon and the client binary must be the same version. Under `BROJEV_NO_SPAWN` a mismatch is a hard error instead of a daemon replacement, so upgrade both together.
- **Limit**: the daemon still accepts `shutdown` from any socket client (`brojev stop` is refused only client side). Daemon-side policy is future work.

```sh
# host
BROJEV_HOME=/srv/brojev BROJEV_CDP_URL=http://127.0.0.1:9223 brojev daemon
# container, same uid, /srv/brojev bind-mounted
BROJEV_HOME=/srv/brojev BROJEV_NO_SPAWN=1 brojev mcp
```

## Embedding brojev

Another Go program can run brojev's whole engine in its own process (every MCP tool, including `run` with Jev, Turnstile and reCAPTCHA handling), without the daemon socket and without a child process:

```go
import "github.com/barockok/brojev/embed"

eng, err := embed.Start(ctx, embed.Config{
	Home:     "/var/lib/myapp/brojev", // profiles, downloads, chrome.log
	Headless: true,                    // default; a profile's "headless" in Home/config.json overrides it
	ShowCursor: false,                 // default; a profile's "show_cursor" overrides it (headed Chrome only)
	Secrets:  resolveSecret,           // optional, see "Secrets for agents" below; nil = off
	Env:      map[string]string{"OPENROUTER_API_KEY": key, "CAPSOLVER_API_KEY": cs},
})
if err != nil { ... }
defer eng.Close(ctx)

srv := eng.MCPServer("agent-42")    // *mcp.Server: serve it on any go-sdk transport
raw, err := eng.Do(ctx, "agent-42", "snapshot", json.RawMessage(`{"session":"w"}`)) // or call methods directly
for _, s := range eng.Sessions() { ... }                     // key, base, name, profile, lastUsed, tabs
_ = eng.CloseSession(ctx, "agent-42#w")
```

- **One engine per process.** brojev reads its configuration from the process environment, so `Start` writes it there: `BROJEV_HOME` = `Config.Home`, every `Config.Env` entry (an empty value unsets), and it unsets `BROJEV_CDP_URL`, `BROJEV_NO_SPAWN`, `BROJEV_PIN_PROFILE`, `BROJEV_PROFILE`, `BROJEV_CHROME_PROFILE` and `BROJEV_ATTACH` unless `Config.Env` names them. A second `Start` fails until the first engine is closed.
- **Keys** come from `Config.Env` (or variables the program already exported). `Home/env` is never read.
- **Profiles**: `Config.Home/config.json` lists the profiles, in the format above. Write it before `Start` (or add profiles with the `profile` tool) to give each its own `"headless"` over `Config.Headless`, e.g. `default` headed, `ig-ai` headless, an attach-mode profile for a running Chrome. The same file takes `"show_cursor": true` per profile (or `Config.ShowCursor` for all) to draw a visible pointer for a person watching a headed window, as described under "Visible pointer" above; `BROJEV_CURSOR_MS` goes in `Config.Env`.
- **Sessions**: `MCPServer(base)` acts for a session base; a call with `"session":"w"` uses the window `base#w`, one without it the base's own window (`base@<profile>`). Nothing closes sessions on its own in-process (there are no leases): retire idle ones with `Sessions` and `CloseSession`. At most 8 named sessions run at once.
- **Chrome** starts on the first call that needs it and keeps running after `Close`, as it does after the daemon stops; the next `Start` on the same Home reattaches to it.

### Secrets for agents

`embed.Config.Secrets` lets a remote agent type a password it never sees. The agent passes a reference as the whole text of `type` (or of a `type` batch step), for example `{{secret:instagram/password}}`, and your resolver supplies the value at the moment of typing:

```go
Secrets: func(ctx context.Context, r embed.SecretRequest) (string, error) {
	// r.Ref, r.Profile, r.Session (the key Sessions reports), r.TopURL, r.FrameURL, r.Tag, r.InputType
	if r.Ref != "{{secret:instagram/password}}" || !strings.HasPrefix(r.FrameURL, "https://www.instagram.com/") {
		return "", errors.New("that secret is not for this page") // shown to the agent unchanged
	}
	return vault.Get(ctx, "instagram/password")
},
```

- A reference is text that matches `^\{\{secret:[^{}\s]+\}\}$` exactly. Text that contains `{{secret:` but is not exactly a reference is a near-miss.
- The resolver runs after the field is found and focused, immediately before the text is inserted. `TopURL` and `FrameURL` come from the CDP frame tree at that moment (equal in the main frame), so a resolver can bind a secret to one site, including when the field sits in an iframe. A resolver error types nothing and reaches the agent unchanged, so it must not contain the value.
- The value goes to the field and nowhere else. Where the typed text would be shown (tool result, batch step line, the cursor overlay's typing badge), the reference stands in, and brojev logs nothing from the type path. Replies are also scrubbed of an exact echo of the value (it as typed, URL-encoded, HTML-escaped or JSON-escaped, when it is at least 4 characters), for example a GET form that puts it in the URL.
- The field is marked inside brojev's isolated world, where the page cannot see or clear the mark. While marked, snapshots mask its value whatever its `type` attribute is (a "show password" toggle turns `password` into `text`), `type` with `append` and `key` text are refused, and so are copy and cut key combos. A normal `type` on it replaces the value and clears the mark (a reference marks it again). Only text inputs and textareas take a reference; date and other native pickers, checkboxes and contenteditable editors refuse it.
- A reference is refused, with a clear error and no side effect, everywhere else text is accepted: `key` text, `dialog` text, the `run` goal and values (the run agent sends them to external LLMs), `eval`, `navigate`, `tabs` and `fetch` URLs, `select` values, and the same as batch steps (the batch is rejected before any step runs). A near-miss is also refused in `type`, and `append: true` with a reference is refused.
- With `Secrets` nil a reference is refused too and nothing is typed (never the literal text); text without `{{secret:` behaves as before.

Not covered, because the page and the browser can show a secret once it is typed: page scripts (and `eval`, which runs in the page's own world) can read the field, and a screenshot shows a field that the page displays as plain text. Treat the sites you let agents type secrets into as trusted with the value, and bind each secret to its site in the resolver.

## Tests

```sh
go test ./...                                     # unit tests
BROJEV_E2E=1 go test ./internal/page/             # 15 browser tests on local fixtures, headless
BROJEV_E2E=1 go test ./internal/agent/            # Jev loop against a fake Jev server
BROJEV_E2E=1 go test ./internal/mcpserver/        # MCP client -> server -> daemon -> Chrome
BROJEV_E2E=1 go test ./internal/daemon/           # BROJEV_CDP_URL against a Chrome the test runs
BROJEV_E2E=1 go test ./embed/                     # MCP client -> in-process engine -> Chrome
brojev bench eval/tasks.json                      # live sites, real Jev (costs fractions of a cent)
python3 eval/claude_bench.py --config brojev=a.json --config playwright=b.json   # inside Claude Code
```

## Known limits

- **`navigator.webdriver` is true** when Chrome is launched with a debug port (Chrome 154 behavior). Some sites may treat the browser as automated. `BROJEV_ATTACH=1` avoids the flag at the cost of one "Allow" click per daemon start.
- Supported on macOS and Linux (arm64, amd64). Windows is not supported yet.
- **Downloads of cross-origin links**: Chrome ignores the `download` attribute on a link to another origin (typical for CDN media), so clicking it navigates or plays the file and `downloads` lists nothing. `fetch` the URL instead: it tries the page's cookies first and, when a cross-site CDN refuses credentialed requests (`Access-Control-Allow-Origin: *`, `Cross-Origin-Resource-Policy`), retries without them; the result's `credentials` says which worked.
- When Chrome's last used profile is not loaded, Chrome rejects `Browser.setDownloadBehavior` ("Browser context management is not supported"). brojev then sets the download folder per tab it drives; downloads started in tabs it never touched are not listed.
- Closed shadow roots, canvas apps and OS-level UI need the coordinate and screenshot tools.
- Jev is weak at numbers and comparisons ("cheapest", counting, date arithmetic): Claude should do those from snapshots and pass exact values.
- **Cloudflare Turnstile** is detected and resolved automatically (in-page click, the opt-in visual click, then CapSolver when a key is set), and so are full-page Cloudflare challenges (in-page and visual click). **Google reCAPTCHA v2** is detected and resolved automatically too (checkbox click, then the Jev image-grid solve, then CapSolver when a key is set); the grid solve is reliable in headed Chrome and poor in headless. A challenge that still does not pass, and other captcha types (reCAPTCHA v3 has none to solve, hCaptcha is not handled), go to the user; brojev does not patch fingerprints or spoof browser signals.

## Credits

Design and several agent rules are adapted from [browser-use/jev-ultrafast](https://github.com/browser-use/jev-ultrafast) (MIT, Copyright (c) 2026 Browser Use); brojev is an independent implementation and does not wrap it. The keyboard layout and macOS editing-command tables are ported from [Playwright](https://github.com/microsoft/playwright) (Apache-2.0).
