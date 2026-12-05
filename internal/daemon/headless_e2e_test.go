package daemon

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// chromeArgs returns the command line of the main Chrome process (not a
// helper) running on dir.
func chromeArgs(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("ps", "-axww", "-o", "args=").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(out), "\n") {
		if strings.Contains(l, "--user-data-dir="+dir+" ") && !strings.Contains(l, "--type=") {
			return l
		}
	}
	t.Fatalf("no Chrome process on %s", dir)
	return ""
}

// TestProfileHeadlessEndToEnd launches a real Chrome for a headless and a
// headed profile from config.json and checks each launch's flags.
func TestProfileHeadlessEndToEnd(t *testing.T) {
	if os.Getenv("BROJEV_E2E") != "1" {
		t.Skip("set BROJEV_E2E=1")
	}
	home := t.TempDir()
	t.Setenv("BROJEV_HOME", home)
	for _, k := range []string{"BROJEV_PROFILE", "BROJEV_ATTACH", "BROJEV_CDP_URL", "BROJEV_CHROME_ARGS"} {
		t.Setenv(k, "")
	}
	bot, win := filepath.Join(home, "profiles", "bot"), filepath.Join(home, "profiles", "win")
	cfg := `{"profiles": {
  "bot": {"dir": "` + bot + `", "headless": true},
  "win": {"dir": "` + win + `", "headless": false}
}}`
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	// An engine default of headless: the headed profile must override it.
	s := &Server{Headless: true}
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s.mu.Lock()
		for _, ln := range s.links {
			s.dropLocked(ln)
		}
		s.mu.Unlock()
		exec.Command("pkill", "-f", "user-data-dir="+home).Run()
		for i := 0; i < 50 && exec.Command("pgrep", "-f", "user-data-dir="+home).Run() == nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	for _, tc := range []struct {
		name, dir string
		headless  bool
	}{{"bot", bot, true}, {"win", win, false}} {
		params, _ := json.Marshal(map[string]string{"profile": tc.name})
		out, err := s.dispatch(ctx, Request{Method: "status", Params: params})
		if err != nil {
			t.Fatalf("%s: status: %v", tc.name, err)
		}
		if st := out.(map[string]any); st["profile"] != tc.name {
			t.Fatalf("%s: status on profile %v", tc.name, st["profile"])
		}
		args := chromeArgs(t, tc.dir)
		if got := strings.Contains(args, "--headless"); got != tc.headless {
			t.Errorf("%s: --headless in args = %v, want %v: %s", tc.name, got, tc.headless, args)
		}
	}
}
