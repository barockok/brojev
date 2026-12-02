# Spike: Jev solves the reCAPTCHA v2 image grid

Date: 2026-12-02
Branch: `spike/recaptcha-grid`, off `main` at 0.10.0
Status: complete. Works in headed Chrome (9/10), not in headless (3/10).

## Question

After a real click on "I'm not a robot", can Jev read the image grid well
enough that real clicks on its picks get a token from Google? No solver
service, no token injection.

## Setup

- Google's own demo page, `https://www.google.com/recaptcha/api2/demo`. Nothing else.
- Chrome on a throwaway profile, driven through `internal/page`. The harness is
  an opt-in test, `internal/page/recaptcha_spike_test.go`:

      set -a; . ~/.brojev/env; set +a
      BROJEV_E2E=1 BROJEV_RECAPTCHA_SPIKE=1 RC_OUT=/tmp/rc \
        go test ./internal/page/ -run TestRecaptchaSpikeSolve -count=1 -v
      # BROJEV_HEADED=1 for a visible window; RC_RUNS, RC_N, RC_TH tune it.

- The challenge frame (`/recaptcha/api2/bframe`) is cross-origin but readable
  through its own CDP session. Its DOM gives everything but the answer: the
  instruction and target (`.rc-imageselect-instructions strong`), the grid
  (`table.rc-imageselect-table-33` or `-44`), every tile rect, the
  Verify/Skip/Next button, and the error lines.
- Jev gets two views of each grid, as separate requests in parallel:
  - whole grid, about 780 px, one `noul` per cell named by row and column;
  - one cropped image per cell, 320 px, one `noul` each, four images per request.
  A cell is picked when the mean of the two is at least 0.5.
- Clicks are real input at a random point in the middle third of the tile,
  280 to 700 ms apart.
- Loop: refreshing 3x3 grids ("click verify once there are none left") are
  re-read after each batch of picks until nothing is left, then Verify. Static
  3x3 and 4x4 grids get one pass, then Verify (or Skip with no picks).
  Budget per page: 10 Verify clicks, 30 Jev asks, 3 minutes.

## Jev limits found

- One request has a pixel budget: a 1164 px grid plus 16 tiles is rejected
  with `max_tokens_exceeded`. Hence the split into requests.
- A 262 px image is rejected with "Invalid image dimensions"; 300 px passes.
- The `box` question is no use here: confidence 0.1 when several objects match.

## Result 1: reading the grid (no answers submitted)

14 challenges collected with the reload button, labeled by eye by the
assistant, 128 unambiguous tiles (4 ambiguous ones left out). One was 4x4.

| signal | tile accuracy | wrong picks | misses | grids fully right |
| --- | --- | --- | --- | --- |
| whole grid | 98.4% | 0 | 2 | 12/14 |
| one image per tile | 97.7% | 2 | 1 | 12/14 |
| mean of both | 98.4% | 1 | 1 | 12/14 |

Thresholds from 0.4 to 0.7 barely move it. About 0.8 s and 27k input tokens
($0.0011) per grid. Misses: a hydrant under Google's noise filter, a partial
motorcycle cell in the 4x4, two noisy "car" tiles.

## Result 2: solving for a token

| browser | solved | notes |
| --- | --- | --- |
| headless, fresh profile | 3/10 | failures all ran out of budget after 10 Verify clicks |
| headed, fresh profile | 9/10 | 5 on the first Verify; median 19 s, 4 asks, mean $0.005 |

- Headless: Google answered "please try again" on 15 of 18 refreshing-grid
  rounds, including rounds whose picks look right by eye, and the rate got
  worse as attempts piled up. The reading accuracy above does not explain
  that; the browser's low trust does. Jev mistakes were also seen there (a
  red fire truck taken for a bus, partial cells in 4x4 grids).
- Headed: the one failure was a harness bug, not a rejection. Google said
  "please also check the new images", the unsure tile sat at 0.30, and the
  loop pressed Verify ten times without lowering its bar.
- No "try again later" block was hit in about 20 attempts from one address.

## Limits of this spike

- Small samples: 14 labeled grids, 10 attempts per browser mode, one day,
  one network address. The labels are one reader's.
- Fresh profiles only. A profile with a Google login was not tried.
- Only the checkbox widget on Google's demo. Invisible v2, Enterprise and v3
  were not tried.
- Cost is higher than a solver service: $0.003 to $0.009 per headed solve
  against $0.0008 at CapSolver (reCAPTCHA v2, "$0.8 / 1k" on its product page,
  read 2026-12-02; its pricing page returned 404).

## Recommendation

Go, for headed Chrome, which is how brojev normally runs. Do not promise it
for headless.

For the real harness:

1. Detect the widget and its state from the anchor and bframe DOM, as here.
2. Click the checkbox; a token with no grid is the common easy case.
3. Grid loop as in this spike, plus:
   - on "also check the new images" or "select all matching", pick the best
     remaining tile above a lower bar (about 0.25) instead of repeating Verify;
   - on a refreshing grid, re-ask only the replaced tiles, which cuts cost;
   - stop on the "try again later" block and after a small round budget, and
     report it like an unresolved Turnstile.
4. Send grid screenshots to Jev only as an opt-in, like `TURNSTILE_VISUAL=jev`.
