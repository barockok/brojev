# Changelog

## Unreleased

### Added

- Per-profile launch settings: a profile in `config.json` may set `chrome` (the browser binary, any Chromium-based browser such as Brave) and `chrome_args` (extra flags, such as `--proxy-server=...`). They override `$BROJEV_CHROME` and add to `$BROJEV_CHROME_ARGS` for that profile only, so each profile can use its own browser and network. Only the owner or an embedding program sets them: the `profile` tool's `add` cannot, and adding a profile again keeps them. They are dropped on an attach-mode profile, which joins a running Chrome.
- Before launching, brojev refuses a `chrome` that is not an absolute path to an executable file, and `chrome_args` that set flags brojev sets itself (`--user-data-dir`, `--profile-directory`, `--remote-debugging-*`, `--remote-allow-origins`, `--headless`).

## v0.16.0

### Added

- embed: `Config.Secrets` (a `SecretResolver`, with `SecretRequest`) lets agents type a password they never see. An agent passes `{{secret:name}}` as the text of `type`; the embedder's resolver returns the value after the field is focused and just before insertion, with the profile, session, top-level and frame URLs (read from the CDP frame tree at that moment), and the element's tag and input type. Nil (the default) turns it off and refuses references.
- A field a secret was typed into is marked in brojev's isolated world. Snapshots mask its value whatever its `type` attribute becomes, and `type` with `append`, `key` text, and copy or cut key combos are refused on it. A normal `type` replaces the value and clears the mark.
- The reference stands in for the typed text everywhere it would be shown, and replies are scrubbed of an exact echo of the value (as typed, URL-encoded, HTML-escaped or JSON-escaped).

### Changed

- Text containing `{{secret:` is refused, with no side effect, in every place that is not the text of `type`: `key`, `dialog`, `run` goal and values, `eval`, `navigate`, `tabs`, `fetch`, `select`, and their batch steps (a batch is rejected before any step runs). A near-miss (text that contains `{{secret:` but is not exactly one reference) is also refused in `type`. Page-level helpers refuse the same text as a second check.
