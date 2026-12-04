package page

import "strings"

// Local stand-ins for Google's reCAPTCHA v2 frames. The parent page, the
// anchor frame and the challenge frame use the real URL paths, ids and class
// names, so the production detection code runs unchanged. The frames are
// served from localhost while the page is on 127.0.0.1, which makes them
// cross-site (out-of-process) as Google's are. The scenario name travels in
// the query (s=...); each scenario scripts what Google would do.

const rcFixtureKey = "6LfixtureSitekey0000000000000000000000"

const rcParentHTML = `<title>recaptcha @S@</title>
<form id=f><div class="g-recaptcha" data-sitekey="@KEY@" data-callback="onTok" style="width:304px;height:78px"><iframe id=a title="reCAPTCHA" style="width:304px;height:78px;border:0"></iframe></div>
<textarea id="g-recaptcha-response" name="g-recaptcha-response" style="display:none"></textarea></form>
<div id=pop style="position:absolute;left:20px;top:-10000px;width:400px;height:480px;background:#fff;border:1px solid #ccc;z-index:9999"><iframe id=b title="recaptcha challenge" style="width:400px;height:480px;border:0"></iframe></div>
<p id=out></p>
<script>
const base = location.origin.replace('127.0.0.1', 'localhost');
a.src = base + '/recaptcha/api2/anchor?ar=1&k=@KEY@&size=@SIZE@&s=@S@';
b.src = base + '/recaptcha/api2/bframe?hl=en&k=@KEY@&s=@S@';
window.cbCalls = 0;
window.onTok = (t) => { window.cbCalls++; window.cbToken = t; out.textContent = 'callback:' + t; };
addEventListener('message', (e) => {
  const m = e.data || {};
  if (m.t === 'open') { pop.style.top = '10px'; b.contentWindow.postMessage({t: 'show'}, '*'); }
  if (m.t === 'token') {
    document.getElementById('g-recaptcha-response').value = m.v;
    pop.style.top = '-10000px';
    a.contentWindow.postMessage({t: 'done'}, '*');
    onTok(m.v);
  }
});
</script>`

const rcAnchorHTML = `<title>anchor</title>
<style>body{margin:0;font:14px sans-serif}#recaptcha-anchor{position:absolute;left:12px;top:24px;width:24px;height:24px;border:2px solid #c1c1c1;background:#fff}</style>
<div class="rc-anchor rc-anchor-normal"><div id="recaptcha-anchor" role="checkbox" aria-checked="false" tabindex=0></div><span style="position:absolute;left:60px;top:28px">I'm not a robot</span></div>
<script>
const s = new URLSearchParams(location.search).get('s');
const cb = document.getElementById('recaptcha-anchor');
let clicks = 0;
cb.addEventListener('click', () => {
  clicks++;
  if (s === 'stuck') return;
  if (s === 'lost') { if (clicks > 1) parent.postMessage({t: 'token', v: 'fixture-token'}, '*'); return; }
  if (s === 'pass') { parent.postMessage({t: 'token', v: 'fixture-token'}, '*'); return; }
  parent.postMessage({t: 'open'}, '*');
});
addEventListener('message', (e) => { if (e.data && e.data.t === 'done') cb.setAttribute('aria-checked', 'true'); });
</script>`

const rcBframeHTML = `<title>bframe</title>
<style>
body{margin:0;font:14px sans-serif;background:#fff}
.rc-imageselect-instructions{height:80px;padding:8px;box-sizing:border-box;background:#4a90e2;color:#fff}
table{border-collapse:separate;border-spacing:2px;margin:8px}
td{padding:0;position:relative;cursor:pointer}
.rc-imageselect-table-33 td{width:90px;height:90px}
.rc-imageselect-table-44 td{width:68px;height:68px}
td img{width:100%;height:100%;display:block}
td.rc-imageselect-tileselected img{transform:scale(.8)}
.e{display:none;color:#c00;padding:2px 8px}
#bar{padding:4px 8px}
</style>
<div id=wrap style="display:none">
<div class="rc-imageselect-instructions"><div id=ins></div></div>
<table id=grid></table>
<div class="e rc-imageselect-incorrect-response">Please try again.</div>
<div class="e rc-imageselect-error-select-more">Please select all matching images.</div>
<div class="e rc-imageselect-error-dynamic-more">Please also check the new images.</div>
<div class="e rc-imageselect-error-select-something">Please select around the object, or reload if there are none.</div>
<div id=bar><button id="recaptcha-reload-button" type=button style="width:40px;height:30px">R</button> <button id="recaptcha-verify-button" type=button style="width:90px;height:34px">Verify</button></div>
</div>
<div id=dos style="display:none"><div class="rc-doscaptcha-header">Try again later</div><div class="rc-doscaptcha-body">Your computer or network may be sending automated queries. To protect our users, we can't process your request right now.</div></div>
<script>
const S = new URLSearchParams(location.search).get('s');
const STATIC = {rows: 3, ins: 'Select all images with <strong>traffic lights</strong><br>If there are none, click skip', rounds: [[1, 4, 7]]};
const DYN = {rows: 3, dyn: true, ins: 'Select all images with <strong>traffic lights</strong><br>Click verify once there are none left.', rounds: [[0, 4]], repl: {0: [true], 4: [false]}};
const CFG = {
  static: STATIC, solver: STATIC, something: STATIC, more: Object.assign({}, STATIC, {rounds: [[2, 5, 8]]}),
  wrong: Object.assign({}, STATIC, {rounds: [[1, 4, 7], [0, 3, 6]]}),
  dynamic: DYN, dynmore: DYN,
  squares: {rows: 4, ins: 'Select all squares with <strong>a bus</strong><br>If there are none, click skip', rounds: [[5, 6, 9, 10]]},
  skip: {rows: 4, ins: 'Select all squares with <strong>a bus</strong><br>If there are none, click skip', rounds: [[]]},
};
const cfg = CFG[S] || STATIC;
let round = 0, answers = new Set(), sel = new Set(), repl = {};
const $ = (q) => document.querySelector(q);
const errs = ['incorrect-response', 'select-more', 'dynamic-more', 'select-something'];
function showErr(n) { for (const e of errs) $('.rc-imageselect-' + (e === 'incorrect-response' ? e : 'error-' + e)).style.display = e === n ? 'block' : 'none'; }
function img(i, n) {
  const c = ['#d33', '#3a3', '#33d', '#d93', '#93d', '#3cc'][(i + n) % 6];
  return 'data:image/svg+xml,' + encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" width="300" height="300"><rect width="300" height="300" fill="' + c + '"/><text x="60" y="190" font-size="120" fill="#fff">' + i + '</text></svg>');
}
function button() { $('#recaptcha-verify-button').textContent = (!cfg.dyn && sel.size === 0) ? 'Skip' : 'Verify'; }
function build() {
  const rs = cfg.rounds[Math.min(round, cfg.rounds.length - 1)];
  answers = new Set(rs); sel = new Set(); repl = {};
  for (const k in (cfg.repl || {})) repl[k] = cfg.repl[k].slice();
  $('#ins').innerHTML = cfg.ins;
  const g = $('#grid'); g.className = 'rc-imageselect-table-' + cfg.rows + cfg.rows; g.innerHTML = '';
  for (let r = 0; r < cfg.rows; r++) {
    const tr = g.insertRow();
    for (let c = 0; c < cfg.rows; c++) {
      const i = r * cfg.rows + c, td = tr.insertCell();
      td.className = 'rc-imageselect-tile'; td.innerHTML = '<img>'; td.firstChild.src = img(i, round);
      td.addEventListener('click', () => tap(i, td));
    }
  }
  showErr(''); button();
}
function tap(i, td) {
  showErr('');
  if (cfg.dyn && answers.has(i)) {
    // A right pick is replaced by a new image; the new one may match too.
    answers.delete(i);
    if ((repl[i] || []).length && repl[i].shift()) answers.add(i);
    td.classList.add('rc-imageselect-tileselected', 'rc-imageselect-dynamic-selected');
    setTimeout(() => { td.firstChild.src = img(i, round + 7); td.classList.remove('rc-imageselect-tileselected', 'rc-imageselect-dynamic-selected'); }, 350);
    return;
  }
  if (sel.has(i)) { sel.delete(i); td.classList.remove('rc-imageselect-tileselected'); }
  else { sel.add(i); td.classList.add('rc-imageselect-tileselected'); }
  button();
}
$('#recaptcha-reload-button').addEventListener('click', () => { round++; build(); });
$('#recaptcha-verify-button').addEventListener('click', () => {
  const wrong = [...sel].some((i) => !answers.has(i));
  const missing = [...answers].some((i) => !sel.has(i));
  if (wrong) { round++; build(); showErr('incorrect-response'); return; }
  if (!missing) { parent.postMessage({t: 'token', v: 'fixture-token'}, '*'); return; }
  if (cfg.dyn) showErr('dynamic-more');
  else if (sel.size === 0) showErr('select-something');
  else showErr('select-more');
});
addEventListener('message', (e) => {
  if (!e.data || e.data.t !== 'show') return;
  if (S === 'block') { $('#dos').style.display = 'block'; return; }
  $('#wrap').style.display = 'block'; round = 0; build();
});
</script>`

func init() {
	for _, s := range []string{"pass", "lost", "stuck", "static", "solver", "something", "more", "wrong", "dynamic", "dynmore", "squares", "skip", "block"} {
		fixtures["/recaptcha-"+s] = rcParent(s, "normal")
	}
	fixtures["/recaptcha-invisible"] = rcParent("stuck", "invisible")
	fixtures["/recaptcha/api2/anchor"] = rcAnchorHTML
	fixtures["/recaptcha/api2/bframe"] = rcBframeHTML
}

func rcParent(scenario, size string) string {
	return strings.NewReplacer("@S@", scenario, "@SIZE@", size, "@KEY@", rcFixtureKey).Replace(rcParentHTML)
}
