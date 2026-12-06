package cursor

import (
	"math"
	"testing"
	"time"
)

func TestEaseInOut(t *testing.T) {
	if EaseInOut(0) != 0 || EaseInOut(1) != 1 {
		t.Fatalf("endpoints: %v %v", EaseInOut(0), EaseInOut(1))
	}
	if math.Abs(EaseInOut(0.5)-0.5) > 1e-9 {
		t.Fatalf("midpoint: %v", EaseInOut(0.5))
	}
	prev := 0.0
	for i := 1; i <= 100; i++ {
		v := EaseInOut(float64(i) / 100)
		if v < prev {
			t.Fatalf("not monotonic at %d: %v < %v", i, v, prev)
		}
		prev = v
	}
	// Ease in and out: slower than linear at both ends.
	if EaseInOut(0.1) >= 0.1 || EaseInOut(0.9) <= 0.9 {
		t.Fatalf("not eased: %v %v", EaseInOut(0.1), EaseInOut(0.9))
	}
	// Out-of-range input is clamped, never extrapolated.
	if EaseInOut(-1) != 0 || EaseInOut(2) != 1 {
		t.Fatalf("clamp: %v %v", EaseInOut(-1), EaseInOut(2))
	}
}

func TestCursorPath(t *testing.T) {
	pts := Path(10, 20, 410, 320, 25)
	if len(pts) != 26 {
		t.Fatalf("len = %d, want 26", len(pts))
	}
	if pts[0].T != 0 || pts[0].X != 10 || pts[0].Y != 20 {
		t.Fatalf("start: %+v", pts[0])
	}
	last := pts[len(pts)-1]
	if last.T != 1 || last.X != 410 || last.Y != 320 {
		t.Fatalf("end must land exactly on the target: %+v", last)
	}
	// Progress along the chord never goes backwards, and the path leaves the
	// straight line a little (a slight arc reads as a hand, not a robot).
	dx, dy := 400.0, 300.0
	prev, bent := -1.0, false
	for i, p := range pts {
		if i > 0 && p.T <= pts[i-1].T {
			t.Fatalf("offsets not increasing at %d", i)
		}
		along := ((p.X-10)*dx + (p.Y-20)*dy) / (dx*dx + dy*dy)
		if along < prev-1e-9 {
			t.Fatalf("moves backwards at %d", i)
		}
		prev = along
		off := math.Abs((p.X-10)*dy-(p.Y-20)*dx) / math.Hypot(dx, dy)
		if off > 0.5 {
			bent = true
		}
		if off > 45 {
			t.Fatalf("arc too wide: %v px at %d", off, i)
		}
	}
	if !bent {
		t.Fatal("path is a dead-straight line")
	}
}

func TestCursorPathDegenerate(t *testing.T) {
	// Same point: still a valid two-frame path, no NaN from a zero chord.
	for _, p := range Path(5, 5, 5, 5, 10) {
		if math.IsNaN(p.X) || math.IsNaN(p.Y) || p.X != 5 || p.Y != 5 {
			t.Fatalf("bad point %+v", p)
		}
	}
	if n := len(Path(0, 0, 100, 0, 0)); n != 2 {
		t.Fatalf("steps<1 gives %d points, want 2", n)
	}
}

func TestPathSteps(t *testing.T) {
	if Steps(0) != 1 {
		t.Fatalf("0 ms: %d", Steps(0))
	}
	if got := Steps(250 * time.Millisecond); got < 8 || got > 30 {
		t.Fatalf("250 ms: %d", got)
	}
	if got := Steps(time.Minute); got != MaxSteps {
		t.Fatalf("1 min: %d, want cap %d", got, MaxSteps)
	}
}

func TestParseMS(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want time.Duration
	}{
		{"", DefaultDuration},
		{"0", 0},
		{"400", 400 * time.Millisecond},
		{" 1200 ", 1200 * time.Millisecond},
		{"-5", DefaultDuration},
		{"fast", DefaultDuration},
		{"99999999", MaxDuration},
	} {
		if got := ParseMS(tc.in); got != tc.want {
			t.Errorf("ParseMS(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestStartPoint(t *testing.T) {
	// The first move has no previous position: it starts a little up and to
	// the left of the target, inside the viewport.
	x, y := StartPoint(300, 200)
	if x >= 300 || y >= 200 || x < 0 || y < 0 {
		t.Fatalf("start %v,%v", x, y)
	}
	x, y = StartPoint(10, 5)
	if x != 0 || y != 0 {
		t.Fatalf("near the corner clamps to 0,0: %v,%v", x, y)
	}
}

func TestCursorKind(t *testing.T) {
	for _, tc := range []struct {
		button string
		count  int
		want   string
	}{{"", 1, "left"}, {"left", 2, "double"}, {"right", 1, "right"}, {"middle", 1, "middle"}, {"right", 2, "right"}} {
		if got := RippleKind(tc.button, tc.count); got != tc.want {
			t.Errorf("RippleKind(%q,%d) = %q, want %q", tc.button, tc.count, got, tc.want)
		}
	}
}
