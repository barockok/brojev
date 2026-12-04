package recaptcha

import "strings"

// Kind is how a challenge behaves after a pick.
type Kind string

const (
	// KindStatic is a 3x3 grid that stays as it is: pick, then Verify.
	KindStatic Kind = "static"
	// KindDynamic is a 3x3 grid whose picked tiles are replaced by new
	// images; look again until none is left, then Verify.
	KindDynamic Kind = "dynamic"
	// KindSquares is one photo cut in 4x4; Skip when none matches.
	KindSquares Kind = "squares"
)

// KindOf classifies a challenge from its row count and instruction text.
func KindOf(rows int, instruction string) Kind {
	switch {
	case rows == 4:
		return KindSquares
	case strings.Contains(strings.ToLower(instruction), "none left"):
		return KindDynamic
	}
	return KindStatic
}

const (
	// PickThreshold is the score at which a tile is clicked.
	PickThreshold = 0.5
	// EscalateThreshold is the lower bar used after Google asks for more
	// ("select all matching", "also check the new images").
	EscalateThreshold = 0.25
)

// Score combines the two Jev views of one tile (the whole grid and the tile
// alone). Either may be missing (negative); both missing gives -1.
func Score(grid, tile float64) float64 {
	switch {
	case grid < 0 && tile < 0:
		return -1
	case grid < 0:
		return tile
	case tile < 0:
		return grid
	}
	return (grid + tile) / 2
}

// Picks returns the tiles to click: score at the threshold or above and not
// selected already.
func Picks(scores []float64, selected []bool) []int {
	var out []int
	for i, s := range scores {
		if s >= PickThreshold && !isSelected(selected, i) {
			out = append(out, i)
		}
	}
	return out
}

// BestUnpicked returns the best tile at EscalateThreshold or above that is
// not selected, or -1.
func BestUnpicked(scores []float64, selected []bool) int {
	best, bi := EscalateThreshold-1e-9, -1
	for i, s := range scores {
		if s > best && !isSelected(selected, i) {
			best, bi = s, i
		}
	}
	return bi
}

func isSelected(selected []bool, i int) bool { return i < len(selected) && selected[i] }
