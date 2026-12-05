// Package turnstile detects and resolves Cloudflare Turnstile challenges.
package turnstile

import "fmt"

// State is the externally visible state of a Turnstile widget.
type State string

const (
	StateAbsent       State = "absent"
	StateSolved       State = "solved"
	StateUnresolved   State = "unresolved"
	StateInterstitial State = "interstitial"
)

const (
	ModeManaged   = "managed"
	ModeInvisible = "invisible"
	ModeUnknown   = "unknown"
	// ModeInterstitial is a full-page challenge ("Just a moment..."), cleared
	// by leaving the challenge page rather than by a widget token.
	ModeInterstitial = "interstitial"
)

// CostPerSolveUSD is CapSolver's Cloudflare Turnstile list price: $1.20 per
// 1,000 tasks, checked 2026-11-20.
const CostPerSolveUSD = 0.0012

// Status is what detection and resolution report. It rides on existing tool
// replies; it is not an action the caller has to take.
type Status struct {
	Detected   bool    `json:"detected"`
	Sitekey    string  `json:"sitekey,omitempty"`
	Action     string  `json:"action,omitempty"`
	CData      string  `json:"cdata,omitempty"`
	Mode       string  `json:"mode,omitempty"`
	State      State   `json:"state"`
	Widgets    int     `json:"widgets,omitempty"`
	Unsolved   int     `json:"unsolved,omitempty"`
	Attempts   int     `json:"attempts,omitempty"`
	SolverUsed bool    `json:"solverUsed,omitempty"`
	VisualUsed bool    `json:"visualUsed,omitempty"`
	VisualMS   int64   `json:"visualMs,omitempty"`
	CostUSD    float64 `json:"costUsd,omitempty"` // estimated external cost: visual Jev + CapSolver
	Reason     string  `json:"reason,omitempty"`
}

// Present reports whether a widget was detected, in any state. Replies
// carry the status only then: an "absent" object on every eval, snapshot
// and action is noise to the agent reading it.
func (s *Status) Present() bool { return s != nil && s.Detected && s.State != StateAbsent }

// Line renders the one line added to snapshots and action replies.
func (s *Status) Line() string {
	if s == nil || !s.Detected {
		return ""
	}
	switch s.State {
	case StateSolved:
		return "TURNSTILE: solved"
	case StateInterstitial:
		if s.Reason != "" {
			return "TURNSTILE: interstitial (full-page Cloudflare challenge; " + s.Reason + ")"
		}
		return "TURNSTILE: interstitial (full-page Cloudflare challenge)"
	default:
		if s.Reason != "" {
			return "TURNSTILE: unresolved (" + s.Reason + ")"
		}
		if s.Widgets > 1 {
			return fmt.Sprintf("TURNSTILE: unresolved (%d of %d widgets)", s.Unsolved, s.Widgets)
		}
		return "TURNSTILE: unresolved"
	}
}
