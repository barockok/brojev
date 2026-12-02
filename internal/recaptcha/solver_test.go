package recaptcha

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/barockok/brojev/internal/turnstile"
)

func fakeCapSolver(t *testing.T, solution string, created *map[string]any) *turnstile.CapSolver {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/createTask":
			_ = json.NewDecoder(r.Body).Decode(created)
			_, _ = w.Write([]byte(`{"errorId":0,"taskId":"t1"}`))
		case "/getTaskResult":
			_, _ = w.Write([]byte(`{"errorId":0,"status":"ready","solution":` + solution + `}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return &turnstile.CapSolver{Key: "k", Endpoint: srv.URL, HTTP: srv.Client(), Poll: time.Millisecond}
}

func TestSolverTask(t *testing.T) {
	cases := []struct {
		name     string
		target   Target
		wantType string
		wantInv  bool
	}{
		{"v2", Target{URL: "https://example.com/login", Sitekey: "6Lsite"}, "ReCaptchaV2TaskProxyLess", false},
		{"invisible", Target{URL: "https://example.com/login", Sitekey: "6Lsite", Invisible: true}, "ReCaptchaV2TaskProxyLess", true},
		{"enterprise", Target{URL: "https://example.com/login", Sitekey: "6Lsite", Enterprise: true}, "ReCaptchaV2EnterpriseTaskProxyLess", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var created map[string]any
			s := NewSolver(fakeCapSolver(t, `{"gRecaptchaResponse":"tok-abc"}`, &created))
			tok, err := s.Solve(context.Background(), c.target)
			if err != nil || tok != "tok-abc" {
				t.Fatalf("Solve = %q, %v", tok, err)
			}
			task := created["task"].(map[string]any)
			if task["type"] != c.wantType || task["websiteURL"] != c.target.URL || task["websiteKey"] != "6Lsite" {
				t.Fatalf("task = %#v", task)
			}
			inv, _ := task["isInvisible"].(bool)
			if inv != c.wantInv {
				t.Fatalf("isInvisible = %v", task["isInvisible"])
			}
		})
	}
}

func TestSolverNeedsToken(t *testing.T) {
	var created map[string]any
	s := NewSolver(fakeCapSolver(t, `{"userAgent":"x"}`, &created))
	_, err := s.Solve(context.Background(), Target{URL: "https://example.com", Sitekey: "k"})
	if err == nil || !strings.Contains(err.Error(), "gRecaptchaResponse") {
		t.Fatalf("err = %v", err)
	}
}

func TestSolverNeedsSitekey(t *testing.T) {
	s := NewSolver(turnstile.NewCapSolver("k"))
	if _, err := s.Solve(context.Background(), Target{URL: "https://example.com"}); err == nil {
		t.Fatal("expected an error")
	}
}

func TestFromEnv(t *testing.T) {
	t.Setenv("CAPSOLVER_API_KEY", "")
	if FromEnv() != nil {
		t.Fatal("solver without a key")
	}
	t.Setenv("CAPSOLVER_API_KEY", "${user_config.capsolver}")
	if FromEnv() != nil {
		t.Fatal("solver with an unexpanded placeholder")
	}
	t.Setenv("CAPSOLVER_API_KEY", "real")
	if FromEnv() == nil {
		t.Fatal("no solver with a key")
	}
}

func TestCost(t *testing.T) {
	if CostUSD(false) != 0.0008 || CostUSD(true) != 0.0010 {
		t.Fatalf("costs = %v %v", CostUSD(false), CostUSD(true))
	}
}
