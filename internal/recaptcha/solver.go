package recaptcha

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/barockok/brojev/internal/turnstile"
)

// CapSolver list prices per solve, checked 2026-12-02.
const (
	CostPerSolveUSD           = 0.0008
	CostPerSolveEnterpriseUSD = 0.0010
)

// CostUSD is the estimated price of one CapSolver solve.
func CostUSD(enterprise bool) float64 {
	if enterprise {
		return CostPerSolveEnterpriseUSD
	}
	return CostPerSolveUSD
}

// Target is what a solver needs to produce a token.
type Target struct {
	URL        string
	Sitekey    string
	Enterprise bool
	Invisible  bool
}

// Solver turns a reCAPTCHA v2 sitekey into a response token.
type Solver interface {
	Solve(ctx context.Context, t Target) (string, error)
}

// FromEnv builds the configured solver, or nil when CAPSOLVER_API_KEY is not
// set. The same key serves Turnstile.
func FromEnv() Solver {
	key := strings.TrimSpace(os.Getenv("CAPSOLVER_API_KEY"))
	if key == "" || strings.HasPrefix(key, "${") {
		return nil
	}
	return NewSolver(turnstile.NewCapSolver(key))
}

type capSolver struct{ c *turnstile.CapSolver }

// NewSolver wraps a CapSolver client with the reCAPTCHA v2 tasks.
func NewSolver(c *turnstile.CapSolver) Solver { return &capSolver{c: c} }

func (s *capSolver) Solve(ctx context.Context, t Target) (string, error) {
	if t.URL == "" || t.Sitekey == "" {
		return "", errors.New("capsolver: websiteURL and websiteKey are required")
	}
	typ := "ReCaptchaV2TaskProxyLess"
	if t.Enterprise {
		typ = "ReCaptchaV2EnterpriseTaskProxyLess"
	}
	task := map[string]any{"type": typ, "websiteURL": t.URL, "websiteKey": t.Sitekey}
	if t.Invisible {
		task["isInvisible"] = true
	}
	sol, err := s.c.SolveTask(ctx, task)
	if err != nil {
		return "", err
	}
	tok, _ := sol["gRecaptchaResponse"].(string)
	if tok == "" {
		return "", errors.New("capsolver: ready without a gRecaptchaResponse")
	}
	return tok, nil
}
