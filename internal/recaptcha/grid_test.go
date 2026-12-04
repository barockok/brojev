package recaptcha

import (
	"reflect"
	"testing"
)

func TestKindOf(t *testing.T) {
	cases := []struct {
		rows        int
		instruction string
		want        Kind
	}{
		{3, "Select all images with traffic lights Click verify once there are none left.", KindDynamic},
		{3, "Select all images with crosswalks If there are none, click skip", KindStatic},
		{3, "Select all images with a bus", KindStatic},
		{4, "Select all squares with a bus If there are none, click skip", KindSquares},
		{4, "Select all squares with a bus. Click verify once there are none left.", KindSquares},
	}
	for _, c := range cases {
		if got := KindOf(c.rows, c.instruction); got != c.want {
			t.Errorf("KindOf(%d, %q) = %v, want %v", c.rows, c.instruction, got, c.want)
		}
	}
}

func TestScore(t *testing.T) {
	cases := []struct{ grid, tile, want float64 }{
		{0.8, 0.4, 0.6},
		{0.2, 0.2, 0.2},
		{-1, 0.7, 0.7},
		{0.9, -1, 0.9},
		{-1, -1, -1},
	}
	for _, c := range cases {
		if got := Score(c.grid, c.tile); got < c.want-1e-9 || got > c.want+1e-9 {
			t.Errorf("Score(%v, %v) = %v, want %v", c.grid, c.tile, got, c.want)
		}
	}
}

func TestPicks(t *testing.T) {
	scores := []float64{0.9, 0.5, 0.49, -1, 0.8, 0.1}
	selected := []bool{false, false, false, false, true, false}
	got := Picks(scores, selected)
	if want := []int{0, 1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Picks = %v, want %v", got, want)
	}
	if got := Picks([]float64{0.2, 0.3}, []bool{false, false}); len(got) != 0 {
		t.Fatalf("Picks below threshold = %v", got)
	}
}

func TestBestUnpicked(t *testing.T) {
	// The escalation rule: after "select more" or "check the new images",
	// the best tile at 0.25 or above that is not selected yet.
	scores := []float64{0.9, 0.3, 0.45, 0.2, 0.26}
	selected := []bool{true, false, false, false, false}
	if got := BestUnpicked(scores, selected); got != 2 {
		t.Fatalf("BestUnpicked = %d, want 2", got)
	}
	selected[2] = true
	if got := BestUnpicked(scores, selected); got != 1 {
		t.Fatalf("BestUnpicked = %d, want 1", got)
	}
	if got := BestUnpicked([]float64{0.1, 0.24, -1}, []bool{false, false, false}); got != -1 {
		t.Fatalf("BestUnpicked with nothing near = %d, want -1", got)
	}
}
