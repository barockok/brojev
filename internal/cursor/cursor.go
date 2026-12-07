// Package cursor holds the pure parts of brojev's pointer overlay: easing,
// path sampling and settings. The drawing itself is internal/page/cursor.js.
package cursor

import (
	"math"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultDuration is how long the pointer takes to travel to its target
	// before the real input is sent.
	DefaultDuration = 250 * time.Millisecond
	// MaxDuration caps BROJEV_CURSOR_MS: a typo must not make every action
	// wait minutes.
	MaxDuration = 10 * time.Second
	// MaxSteps caps the samples of one path.
	MaxSteps = 60
)

// ParseMS reads BROJEV_CURSOR_MS: milliseconds, 0 for a jump. Empty or
// invalid input gives the default; large values are capped.
func ParseMS(s string) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 0 {
		return DefaultDuration
	}
	d := time.Duration(n) * time.Millisecond
	if d > MaxDuration || n > int(MaxDuration/time.Millisecond) {
		return MaxDuration
	}
	return d
}

// EaseInOut is a cubic ease in and out on [0, 1].
func EaseInOut(t float64) float64 {
	switch {
	case t <= 0:
		return 0
	case t >= 1:
		return 1
	case t < 0.5:
		return 4 * t * t * t
	}
	u := -2*t + 2
	return 1 - u*u*u/2
}

type Point struct{ T, X, Y float64 }

// Path samples the pointer's route from (x1,y1) to (x2,y2) in steps+1
// points. T is the time offset (linear, 0..1) and the position follows
// EaseInOut along a shallow arc, so the pointer speeds up, bends a little
// like a hand and slows into the target. The last point is exactly the
// target.
func Path(x1, y1, x2, y2 float64, steps int) []Point {
	if steps < 1 {
		steps = 1
	}
	dx, dy := x2-x1, y2-y1
	dist := math.Hypot(dx, dy)
	// Control point of a quadratic curve, pushed sideways by a few percent of
	// the distance (at most 40 px) so the arc stays subtle.
	bend := math.Min(dist*0.08, 40)
	var cx, cy float64
	if dist > 0 {
		cx = (x1+x2)/2 - dy/dist*bend
		cy = (y1+y2)/2 + dx/dist*bend
	} else {
		cx, cy = x1, y1
	}
	out := make([]Point, steps+1)
	for i := 0; i <= steps; i++ {
		t := float64(i) / float64(steps)
		if dist == 0 {
			out[i] = Point{T: t, X: x1, Y: y1}
			continue
		}
		u := EaseInOut(t)
		a, b, c := (1-u)*(1-u), 2*u*(1-u), u*u
		out[i] = Point{T: t, X: a*x1 + b*cx + c*x2, Y: a*y1 + b*cy + c*y2}
	}
	out[steps].X, out[steps].Y = x2, y2
	return out
}

// Steps picks the sample count for a travel time: about one per frame,
// at least one segment, capped.
func Steps(d time.Duration) int {
	n := int(d / (16 * time.Millisecond))
	return min(max(n, 1), MaxSteps)
}

// StartPoint is where the pointer first appears: a little up and to the left
// of its target, inside the viewport, so the first action still shows it
// arriving.
func StartPoint(x, y float64) (float64, float64) {
	return math.Max(x-160, 0), math.Max(y-90, 0)
}

// RippleKind names the click style for a button and click count.
func RippleKind(button string, count int) string {
	switch strings.ToLower(button) {
	case "right":
		return "right"
	case "middle":
		return "middle"
	}
	if count >= 2 {
		return "double"
	}
	return "left"
}
