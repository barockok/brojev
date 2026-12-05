// Package recaptcha detects and resolves Google reCAPTCHA v2 widgets. It
// holds what needs no browser: status, anchor parsing, grid rules and the
// CapSolver client. The page driving lives in internal/page.
package recaptcha

// State is the externally visible state of a reCAPTCHA widget.
type State string

const (
	StateAbsent State = "absent"
	// StateIdle is an invisible widget with no challenge open: nothing to do
	// until the page asks for a token.
	StateIdle       State = "idle"
	StateSolved     State = "solved"
	StateUnresolved State = "unresolved"
)

// Status is what detection and resolution report. It rides on existing tool
// replies; it is not an action the caller has to take.
type Status struct {
	Detected   bool    `json:"detected"`
	Sitekey    string  `json:"sitekey,omitempty"`
	Enterprise bool    `json:"enterprise,omitempty"`
	Invisible  bool    `json:"invisible,omitempty"`
	State      State   `json:"state"`
	Attempts   int     `json:"attempts,omitempty"`
	Rounds     int     `json:"rounds,omitempty"` // Verify clicks in the grid solve
	Asks       int     `json:"asks,omitempty"`   // Jev asks in the grid solve
	VisualUsed bool    `json:"visualUsed,omitempty"`
	VisualMS   int64   `json:"visualMs,omitempty"`
	SolverUsed bool    `json:"solverUsed,omitempty"`
	CostUSD    float64 `json:"costUsd,omitempty"` // estimated external cost: Jev + CapSolver
	Reason     string  `json:"reason,omitempty"`
}

// Present reports whether a widget was detected, in any state. Replies
// carry the status only then: an "absent" object on every eval, snapshot
// and action is noise to the agent reading it.
func (s *Status) Present() bool { return s != nil && s.Detected && s.State != StateAbsent }

// Line renders the one line added to snapshots and action replies. Absent and
// idle widgets render nothing.
func (s *Status) Line() string {
	if s == nil || !s.Detected {
		return ""
	}
	switch s.State {
	case StateSolved:
		return "RECAPTCHA: solved"
	case StateUnresolved:
		if s.Reason != "" {
			return "RECAPTCHA: unresolved (" + s.Reason + ")"
		}
		return "RECAPTCHA: unresolved"
	}
	return ""
}
