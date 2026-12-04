package recaptcha

import "testing"

func TestStatusLine(t *testing.T) {
	cases := []struct {
		s    *Status
		want string
	}{
		{nil, ""},
		{&Status{State: StateAbsent}, ""},
		{&Status{Detected: true, State: StateIdle}, ""},
		{&Status{Detected: true, State: StateSolved}, "RECAPTCHA: solved"},
		{&Status{Detected: true, State: StateUnresolved}, "RECAPTCHA: unresolved"},
		{&Status{Detected: true, State: StateUnresolved, Reason: "gave up after 2 attempts"}, "RECAPTCHA: unresolved (gave up after 2 attempts)"},
	}
	for _, c := range cases {
		if got := c.s.Line(); got != c.want {
			t.Errorf("Line() = %q, want %q", got, c.want)
		}
	}
}
