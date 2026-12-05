package agent

import (
	"strings"
	"testing"
)

// h builds an executed history entry whose next snapshot had fingerprint fp.
func h(action string, fp uint64) hist {
	return hist{Kind: "CLICK", Action: action, fp: fp, seen: true}
}

func TestRepeating(t *testing.T) {
	cases := []struct {
		name string
		h    []hist
		want string // substring of the cycle description; empty: not stuck
	}{
		{"too short", []hist{h("A", 1), h("B", 2), h("A", 1), h("B", 2)}, ""},
		{"period 2 oscillating page", []hist{h("A", 1), h("B", 2), h("A", 1), h("B", 2), h("A", 1), h("B", 2)}, "A -> B"},
		{"period 1 same page", []hist{h("A", 1), h("A", 1), h("A", 1)}, "A"},
		{"period 1 page moves", []hist{h("Next", 1), h("Next", 2), h("Next", 3)}, ""},
		{"period 3", []hist{h("X", 9), h("A", 1), h("B", 2), h("C", 3), h("A", 1), h("B", 2), h("C", 3), h("A", 1), h("B", 2), h("C", 3)}, "A -> B -> C"},
		{"period 2 but page progresses", []hist{h("A", 1), h("B", 2), h("A", 3), h("B", 4), h("A", 5), h("B", 6)}, ""},
		{"different actions", []hist{h("A", 1), h("B", 2), h("C", 1), h("B", 2), h("A", 1), h("B", 2)}, ""},
		{"waits and failures are ignored", []hist{h("A", 1), {Kind: "WAIT", Action: "wait"}, h("B", 2), h("A", 1), {Kind: "CLICK", Action: "B", Error: "covered"}, h("B", 2), h("A", 1), h("B", 2)}, "A -> B"},
		{"pending fingerprint", []hist{h("A", 1), h("B", 2), h("A", 1), h("B", 2), h("A", 1), {Kind: "CLICK", Action: "B"}}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := repeating(c.h, 3)
			if c.want == "" {
				if ok {
					t.Fatalf("stuck: %q", got)
				}
				return
			}
			if !ok || !strings.Contains(got, c.want) {
				t.Fatalf("got %q %v, want %q", got, ok, c.want)
			}
		})
	}
}
