package page

// A visual demo of the pointer overlay, for the owner to watch before it
// ships. It is not a regression test: it only runs with BROJEV_CURSOR_DEMO=1.
//
//	BROJEV_E2E=1 BROJEV_HEADED=1 BROJEV_CURSOR_DEMO=1 \
//	BROJEV_CURSOR_DEMO_DIR=/some/dir go test ./internal/page -run TestCursorDemo -v
//
// It opens a login-like page in a HEADED Chrome window, slows the pointer
// down, hovers, clicks into fields, types, drags and scrolls, and records
// frames WITH the overlay visible. The capture is CDP Page.captureScreenshot
// called directly, which (unlike Page.Screenshot) does not hide the overlay.
// The frames are 960x600 CSS px captured at 2x (1920x1200). With ffmpeg on
// PATH it assembles demo.mp4 (15 fps) and sheet.png (key frames).

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	cdproto "github.com/chromedp/cdproto/cdp"
	cdppage "github.com/chromedp/cdproto/page"
)

func init() {
	fixtures["/demo-login"] = `<title>Sign in</title>
<style>
 body{margin:0;font:15px/1.4 -apple-system,system-ui,sans-serif;background:#f3f4f6;color:#111827}
 .card{width:360px;margin:34px auto 0;background:#fff;border-radius:14px;padding:26px 28px 28px;box-shadow:0 6px 24px rgba(0,0,0,.10)}
 h1{margin:0 0 4px;font-size:22px} p.sub{margin:0 0 18px;color:#6b7280}
 label{display:block;font-weight:600;font-size:13px;margin:12px 0 5px}
 input{box-sizing:border-box;width:100%;height:38px;padding:0 11px;border:1px solid #d1d5db;border-radius:8px;font:inherit}
 a.f{display:inline-block;margin-top:8px;color:#2563eb;text-decoration:none;font-size:13px} a.f:hover{text-decoration:underline;color:#1d4ed8}
 .row{display:flex;gap:12px;margin-top:18px;align-items:center}
 #chip{padding:7px 12px;background:#e0e7ff;border-radius:999px;font-size:13px;cursor:grab;user-select:none}
 #zone{flex:1;height:36px;border:2px dashed #9ca3af;border-radius:8px;display:flex;align-items:center;justify-content:center;color:#6b7280;font-size:13px}
 #zone.ok{border-color:#16a34a;color:#16a34a;background:#f0fdf4}
 button{margin-top:18px;width:100%;height:42px;border:0;border-radius:8px;background:#2563eb;color:#fff;font:600 15px system-ui;cursor:pointer}
 .dark{margin-top:60px;background:#0f172a;color:#e5e7eb;padding:50px 0 1100px;text-align:center}
 .dark button{width:220px;background:#1e293b;border:1px solid #475569}
</style>
<div class=card>
 <h1>Welcome back</h1><p class=sub>Sign in to continue</p>
 <label for=email>Email</label><input id=email type=email aria-label="Email" placeholder="you@example.com">
 <label for=pw>Password</label><input id=pw type=password aria-label="Password" placeholder="Password">
 <a class=f href="#reset" aria-label="Forgot password">Forgot password?</a>
 <div class=row><div id=chip draggable=true aria-label="Trusted device">Trusted device</div><div id=zone aria-label="Remember zone">Drop here</div></div>
 <button id=go onclick="this.textContent='Signing in...'">Sign in</button>
</div>
<div class=dark><h2>Need a hand?</h2><p>Our team answers within a day.</p><button id=help aria-label="Contact support" onclick="this.textContent='Opening chat...'">Contact support</button></div>
<script>
chip.ondragstart = e => e.dataTransfer.setData('text/plain', 'chip');
zone.ondragover = e => e.preventDefault();
zone.ondrop = e => { e.preventDefault(); zone.className = 'ok'; zone.textContent = 'Device remembered'; };
</script>`
}

type demoFrame struct {
	at   time.Duration
	path string
}

func TestCursorDemo(t *testing.T) {
	if os.Getenv("BROJEV_CURSOR_DEMO") != "1" {
		t.Skip("set BROJEV_CURSOR_DEMO=1 (and BROJEV_HEADED=1 to watch it)")
	}
	dir := os.Getenv("BROJEV_CURSOR_DEMO_DIR")
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "brojev-cursor-demo")
	}
	framesDir := filepath.Join(dir, "frames")
	os.RemoveAll(framesDir)
	if err := os.MkdirAll(framesDir, 0o755); err != nil {
		t.Fatal(err)
	}

	p, ctx := open(t, "/demo-login")
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	// The window is whatever size Chrome opened it at, so the frames are cropped
	// afterwards to a fixed 960x600 CSS px region centered on the card. (Not
	// with the capture's own clip: that is in page coordinates, not viewport.)
	vp := mainJSON[[2]int](t, p, ctx, "[innerWidth, innerHeight]")
	t.Logf("viewport %dx%d", vp[0], vp[1])
	if vp[0] < 960 || vp[1] < 600 {
		t.Fatalf("window too small for the demo: %dx%d", vp[0], vp[1])
	}
	cropX := (vp[0] - 960) / 2
	// Refs first, with the overlay still off, so no snapshot flickers it.
	s := snap(t, p, ctx)
	forgot := find(t, s, "link", "Forgot password")
	email, pw := find(t, s, "textbox", "Email"), find(t, s, "textbox", "Password")
	cx1, cy1 := center(t, p, ctx, "#chip")
	cx2, cy2 := center(t, p, ctx, "#zone")
	help := find(t, s, "button", "Contact support")

	const travel = 900 * time.Millisecond // slowed down from the 250 ms default
	cursorOn(p, ctx, travel)

	// Frame recorder: raw captures (overlay visible), as fast as they come.
	var mu sync.Mutex
	var frames []demoFrame
	begin := time.Now()
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		q := int64(88)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			at := time.Since(begin)
			// Clip is in page coordinates: follow the scroll position.
			var off [2]float64
			if v, err := p.Eval(ctx, "[visualViewport.pageLeft, visualViewport.pageTop]"); err == nil {
				json.Unmarshal(v, &off)
			}
			clip := &cdppage.Viewport{X: off[0] + float64(cropX), Y: off[1], Width: 960, Height: 600, Scale: 2}
			res, err := cdproto.Call(ctx, p.S, cdppage.CaptureScreenshot, cdppage.CaptureScreenshotParams{Format: cdppage.CaptureScreenshotFormatJpeg, Quality: &q, Clip: clip})
			if err != nil {
				continue
			}
			path := filepath.Join(framesDir, fmt.Sprintf("f%05d.jpg", i))
			data := res.Data
			if len(data) > 0 && data[0] != 0xFF { // defensive: base64 text
				if b, err := base64.StdEncoding.DecodeString(string(data)); err == nil {
					data = b
				}
			}
			if os.WriteFile(path, data, 0o644) == nil {
				mu.Lock()
				frames = append(frames, demoFrame{at, path})
				mu.Unlock()
			}
		}
	}()

	marks := map[string]time.Duration{}
	mark := func(name string, after time.Duration) {
		mu.Lock()
		marks[name] = time.Since(begin) + after
		mu.Unlock()
	}
	pause := func(d time.Duration) { time.Sleep(d) }
	// markRipple names the moment the next click's ripple appears (plus a
	// little, so it is clearly drawn), by watching the overlay itself.
	markRipple := func(name string) {
		go func() {
			for i := 0; i < 400; i++ {
				if st, err := p.CursorState(ctx); err == nil && st.Ripples > 0 {
					mark(name, 110*time.Millisecond)
					return
				}
				time.Sleep(15 * time.Millisecond)
			}
		}()
	}

	pause(600 * time.Millisecond)
	need[*Result](t)(p.Hover(ctx, forgot))
	mark("1-arrival", -150*time.Millisecond) // pointer just about to land
	pause(900 * time.Millisecond)

	markRipple("2-ripple")
	need[*Result](t)(p.Click(ctx, email, ClickOptions{}))
	need[*Result](t)(p.Type(ctx, email, "ada@example.com", TypeOptions{}))
	mark("3-typing", 0)
	pause(300 * time.Millisecond)
	need[*Result](t)(p.Type(ctx, pw, "correct horse", TypeOptions{}))
	mark("4-typing-2", 0)
	pause(1100 * time.Millisecond)

	go func() { // the drag blocks: mark its middle from outside
		time.Sleep(travel + cursorDwell + travel/2)
		mark("5-drag", 0)
	}()
	need[*Result](t)(p.DragXY(ctx, cx1, cy1, cx2, cy2))
	t.Logf("drop zone after the drag: %q", mainJSON[string](t, p, ctx, "document.querySelector('#zone').textContent"))
	pause(900 * time.Millisecond)

	need[*Result](t)(p.ScrollXY(ctx, float64(cropX)+480, 300, 0, 440))
	mark("6-scroll", 0)
	pause(1000 * time.Millisecond)

	markRipple("7-ripple-dark")
	need[*Result](t)(p.Click(ctx, help, ClickOptions{}))
	pause(1500 * time.Millisecond)

	close(stop)
	<-done

	mu.Lock()
	sort.Slice(frames, func(i, j int) bool { return frames[i].at < frames[j].at })
	fr := append([]demoFrame(nil), frames...)
	mk := map[string]time.Duration{}
	for k, v := range marks {
		mk[k] = v
	}
	mu.Unlock()
	t.Logf("%d frames in %v (%.1f fps)", len(fr), time.Since(begin), float64(len(fr))/time.Since(begin).Seconds())
	if len(fr) < 20 {
		t.Fatalf("only %d frames captured", len(fr))
	}

	// Pick the frame nearest each mark; copy them in order for the sheet.
	var names []string
	for k := range mk {
		names = append(names, k)
	}
	sort.Strings(names)
	var picks []string
	for _, k := range names {
		best := 0
		for i, f := range fr {
			if abs(f.at-mk[k]) < abs(fr[best].at-mk[k]) {
				best = i
			}
		}
		dst := filepath.Join(dir, "key-"+k+".jpg")
		b, _ := os.ReadFile(fr[best].path)
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			t.Fatal(err)
		}
		picks = append(picks, dst)
		t.Logf("%s -> frame at %v", k, fr[best].at)
	}

	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Log("ffmpeg not found: frames are in", framesDir)
		return
	}
	// Variable-rate capture -> constant 15 fps, each frame held until the next.
	var list strings.Builder
	for i, f := range fr {
		fmt.Fprintf(&list, "file '%s'\n", f.path)
		next := time.Duration(66 * time.Millisecond)
		if i+1 < len(fr) {
			next = fr[i+1].at - f.at
		}
		fmt.Fprintf(&list, "duration %.4f\n", next.Seconds())
	}
	fmt.Fprintf(&list, "file '%s'\n", fr[len(fr)-1].path)
	lf := filepath.Join(dir, "frames.txt")
	os.WriteFile(lf, []byte(list.String()), 0o644)
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("ffmpeg", append([]string{"-y", "-loglevel", "error"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %v\n%s", args, err, out)
		}
	}
	run("-f", "concat", "-safe", "0", "-i", lf, "-vf", "fps=15,format=yuv420p",
		"-c:v", "libx264", "-crf", "20", "-movflags", "+faststart", filepath.Join(dir, "demo.mp4"))
	args := []string{}
	for _, p := range picks {
		args = append(args, "-i", p)
	}
	const tileH = 400
	var in strings.Builder
	for i := range picks {
		fmt.Fprintf(&in, "[%d:v]scale=640:%d[s%d];", i, tileH, i)
	}
	for i := range picks {
		fmt.Fprintf(&in, "[s%d]", i)
	}
	fmt.Fprintf(&in, "xstack=inputs=%d:layout=%s[v]", len(picks), xstackLayout(len(picks), 640, tileH))
	run(append(args, "-filter_complex", in.String(), "-map", "[v]", "-frames:v", "1", filepath.Join(dir, "sheet.png"))...)
	t.Log("wrote", filepath.Join(dir, "demo.mp4"), "and", filepath.Join(dir, "sheet.png"))
}

func abs(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// xstackLayout lays n tiles of w x h out three to a row.
func xstackLayout(n, w, h int) string {
	var parts []string
	for i := 0; i < n; i++ {
		parts = append(parts, fmt.Sprintf("%d_%d", (i%3)*w, (i/3)*h))
	}
	return strings.Join(parts, "|")
}
