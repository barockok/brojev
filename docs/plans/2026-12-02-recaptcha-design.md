# Google reCAPTCHA v2 detector and resolver (design and plan)

Date: 2026-12-02
Status: approved for implementation
Evidence: `spike/recaptcha-grid/SPIKE.md`

## Goal

brojev detects a reCAPTCHA v2 widget on any page it drives and resolves it in
its own harness, the way it does Cloudflare Turnstile. A calling agent never
needs a reCAPTCHA-specific action; tool replies carry a `RECAPTCHA:` line only
when a widget was handled or could not be.

Decisions:

- Order: real click on the checkbox, then the Jev image-grid solve, then
  CapSolver when `CAPSOLVER_API_KEY` is set.
- The grid solve is on by default when Jev can take images. `RECAPTCHA_VISUAL=off`
  turns it off. It sends only the challenge grid (Google's images), never the page.
- CapSolver task `ReCaptchaV2TaskProxyLess` (`ReCaptchaV2EnterpriseTaskProxyLess`
  for Enterprise), list price $0.0008 ($0.0010 Enterprise) per solve.
- Budget: `RECAPTCHA_TIMEOUT_MS`, default 90000, for the whole attempt. Grid
  loop: at most 6 Verify clicks and 20 Jev asks.
- Failure never fails the action. The reply carries the status with a reason.

Non-goals: reCAPTCHA v3 (no UI, nothing to solve in page), audio challenges,
hCaptcha, stealth patching. An invisible v2 widget is handled only once its
image challenge is open.

## Facts from the spike

- Anchor frame URL contains `/recaptcha/api2/anchor` (or `/recaptcha/enterprise/anchor`);
  its query has `k=<sitekey>` and `size=invisible|normal|compact`. Checkbox: `#recaptcha-anchor`.
- Challenge frame URL contains `/recaptcha/api2/bframe` (or `/enterprise/bframe`).
  Its owner is parked off-screen until a challenge opens. DOM: instruction
  `.rc-imageselect-instructions` (target in `strong`), grid
  `table[class*="rc-imageselect-table"]` with `td` tiles (`rc-imageselect-tileselected`
  when selected), `#recaptcha-verify-button`, `#recaptcha-reload-button`, error
  lines `.rc-imageselect-incorrect-response`, `.rc-imageselect-error-select-more`,
  `.rc-imageselect-error-dynamic-more`, `.rc-imageselect-error-select-something`,
  and the block notice `.rc-doscaptcha-header`.
- Token: `textarea[name="g-recaptcha-response"]` in the page.
- Grid kinds: 4 rows = "squares" (one photo, Skip when none); instruction
  containing "none left" = "dynamic" (picked tiles are replaced; look again);
  otherwise "static".
- Jev: whole grid at about 780 px with one `noul` per cell, plus one 320 px
  image per cell with one `noul` each, four tile images per request, requests in
  parallel. Pick when the mean is at least 0.5. Images under about 300 px and
  requests with too many pixels are rejected.
- The working harness is `internal/page/recaptcha_spike_test.go`. Reuse its
  JavaScript and geometry; it is the reference, not the final code.

## Architecture

- `internal/recaptcha/status.go`: `State` (absent, idle, solved, unresolved),
  `Status` and `Line()`. Lines: `RECAPTCHA: solved`, `RECAPTCHA: unresolved (<reason>)`.
  `idle` (invisible widget, nothing open) and `absent` render no line.
- `internal/recaptcha/solver.go`: `Target{URL, Sitekey, Enterprise, Invisible}`,
  `Solver` interface, `FromEnv()` (nil without `CAPSOLVER_API_KEY`), list prices.
- `internal/turnstile/capsolver.go`: split the create-and-poll into a reusable
  method that takes any task and returns the solution object, so Turnstile
  (`token`) and reCAPTCHA (`gRecaptchaResponse`) share one client. Turnstile
  behaviour and tests stay as they are.
- `internal/page/recaptcha.go`: detection, `DetectRecaptcha`, `EnsureRecaptcha`,
  checkbox click, token polling, token injection with the page callback.
- `internal/page/recaptcha_grid.go`: challenge reading, screenshots, the Jev
  asks behind an interface (`recaptchaVisual`), pick rules, the grid loop.
- `internal/recaptcha` must not import `page` or `cdp`.
- Per-`Page` state: its own mutex and attempt map, like `tsMu`/`tsTries`.

### Flow of `EnsureRecaptcha`

1. An open dialog: return nil. No anchor frame: `absent`. This path must cost
   one frame-tree read and no eval.
2. Read sitekey, size and enterprise from the anchor URL; read the token.
   Token present: `solved`.
3. Invisible widget with no open challenge: `idle`.
4. Attempt bookkeeping keyed by page URL plus sitekey: at most two cycles per
   page, one second apart; after that `unresolved (gave up after 2 attempts)`.
5. Checkbox widget with no open challenge: reveal and click `#recaptcha-anchor`
   with real input; wait up to 6 s for a token, an open challenge or a block.
6. Challenge open and the visual is available: run the grid loop.
7. Still no token and a solver is configured: solve, inject the token into
   every `g-recaptcha-response` textarea, call the widget callback
   (`data-callback`, else the callback found in `___grecaptcha_cfg.clients`),
   and count the injected token as solved.
8. Otherwise `unresolved` with a reason that names what was tried and what is
   not configured, in the style of the Turnstile reasons.

### Grid loop

- Wait until the challenge is visible, its images are loaded and the fade-in
  is over. Read it, screenshot the grid, ask Jev, click the picks with real
  input at a jittered point, 280 to 700 ms apart.
- Dynamic grids: after picks, wait for the replaced tiles and ask again only
  about those tiles. Verify once nothing is left.
- Static and squares grids: one pass, then Verify (Skip with no picks). Tiles
  already selected are not clicked again.
- After Verify: a token ends it. `error-dynamic-more` or `error-select-more`:
  pick the best unpicked tile at 0.25 or above; with none, reload the
  challenge. `incorrect-response` or a new challenge: next round.
  `error-select-something`: reload.
- Stop on the block notice (`unresolved (Google blocked this browser: ...)`),
  on the Verify or ask budget, or on the timeout.
- Record rounds, asks, Jev milliseconds and estimated cost in the status.

### Hooks

Everywhere `EnsureTurnstile` runs, `EnsureRecaptcha` runs after it:
`internal/daemon/tools.go` (snapshot, eval, after actions), `internal/agent/agent.go`,
`internal/page/snapshot.go` (status field and line), `internal/mcpserver/server.go`
(render the line). `brojev doctor` reports whether the grid solve is available.

## Tests

- Unit: `Status.Line`; anchor URL parsing; grid kind; pick rules (threshold,
  mean of two signals, one signal missing, already selected, the 0.25 escalation);
  CapSolver reCAPTCHA task against a fake HTTP server; Turnstile solver tests unchanged.
- End to end (`BROJEV_E2E=1`, local fixtures, no network, no Jev): the fixture
  server serves a page whose iframes use the real paths (`/recaptcha/api2/anchor?k=...`,
  `/recaptcha/api2/bframe`) and the real class names and ids, with a fake
  `recaptchaVisual` that knows the answers. Cases: absent page; pass on the
  click alone; static grid; dynamic grid with replaced tiles; squares grid with
  Skip; wrong answer then `error-dynamic-more` escalation; block notice;
  solver fallback with a fake solver, token injection and callback; the
  two-attempt bound; visual off and no solver gives a clear reason.
- Live, opt-in (`BROJEV_RECAPTCHA_LIVE=1`): Google's demo page, replaces the
  spike test.

## Docs

README (a "Google reCAPTCHA" section, the data table, the environment list),
`skills/brojev/SKILL.md`, the CapSolver setting text in `.claude-plugin/plugin.json`.
State plainly that the grid solve works in headed Chrome (9 of 10 in the spike)
and poorly in headless (3 of 10), and what it costs.
