package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/chromedp/cdproto/target"

	"github.com/barockok/brojev/internal/profile"
)

func readSaved(t *testing.T, home string) map[string]savedSession {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(home, sessionsFile))
	if err != nil {
		t.Fatal(err)
	}
	var st savedState
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	out := map[string]savedSession{}
	for _, s := range st.Sessions {
		out[s.Key] = s
	}
	return out
}

func keepServer(t *testing.T) *Server {
	t.Helper()
	s := &Server{KeepSessions: true}
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSessionsPersistAndRestore(t *testing.T) {
	home := profileHome(t)
	s := keepServer(t)
	a, err := s.sessionFor(named("x", "a", "work"))
	if err != nil {
		t.Fatal(err)
	}
	s.claim(a, "T1")
	s.claim(a, "T2")
	a.cur = "T2"
	u, err := s.sessionFor(sessionReq{id: "x", base: "x"}) // unnamed, default profile
	if err != nil {
		t.Fatal(err)
	}
	s.claim(u, "T3")
	u.cur = "T3"
	empty, _ := s.sessionFor(named("x", "empty", "")) // no tabs: nothing to keep
	_ = empty
	def, _ := s.sessionFor(sessionReq{id: defaultSession, base: defaultSession})
	_ = def
	s.persist()

	saved := readSaved(t, home)
	if len(saved) != 2 {
		t.Fatalf("saved: %+v", saved)
	}
	if g := saved["x#a"]; g.Profile != "work" || g.ID != "x#a" || g.Base != "x" || g.Current != "T2" || len(g.Tabs) != 2 {
		t.Fatalf("x#a: %+v", g)
	}
	if g := saved["x@default"]; g.Profile != "default" || g.ID != "x" || g.Tabs[0] != "T3" {
		t.Fatalf("x@default: %+v", g)
	}

	// A new engine on the same home (the embedder restarted).
	s2 := keepServer(t)
	if len(s2.restore) != 2 || len(s2.Sessions()) != 0 {
		t.Fatalf("loaded: %+v sessions %+v", s2.restore, s2.Sessions())
	}
	// The agent comes back to session a, naming no profile, before the link
	// reconnects: it lands on its saved profile, and the restore (which conn
	// runs once the link is attached) fills in its tabs.
	a2, err := s2.sessionFor(named("x", "a", ""))
	if err != nil || a2.prof.Name != "work" {
		t.Fatalf("x#a after restart: %+v %v", a2, err)
	}
	if _, err := s2.sessionFor(named("x", "a", "play")); err == nil {
		t.Fatal("a restored session moved to another profile")
	}
	// Only T2 survived in that profile's Chrome.
	s2.mu.Lock()
	s2.restoreLinkLocked(a2.ln, map[target.ID]bool{"T2": true, "T9": true})
	s2.mu.Unlock()
	got := s2.sessions["x#a"]
	if got != a2 || !got.owned["T2"] || got.owned["T1"] || got.cur != "T2" || a2.ln.owner["T2"] != "x#a" {
		t.Fatalf("restored x#a: %+v", got)
	}
	if _, still := s2.restore["x#a"]; still {
		t.Fatal("restored entry still pending")
	}
	s2.persist()
	saved = readSaved(t, home)
	if g := saved["x#a"]; len(g.Tabs) != 1 || g.Tabs[0] != "T2" {
		t.Fatalf("dropped tab still saved: %+v", g)
	}
	// x@default was not restored yet (its link never attached): still saved.
	if _, ok := saved["x@default"]; !ok {
		t.Fatalf("pending entry lost: %+v", saved)
	}
	// On its link, none of its tabs exist any more: it is dropped.
	dprof, _ := profile.Resolve(home, "default")
	s2.mu.Lock()
	dln, _ := s2.linkForLocked(dprof)
	s2.restoreLinkLocked(dln, map[target.ID]bool{})
	s2.mu.Unlock()
	if s2.sessions["x@default"] != nil {
		t.Fatal("session without live tabs restored")
	}
	s2.persist()
	if _, ok := readSaved(t, home)["x@default"]; ok {
		t.Fatal("dead session still saved")
	}
}

// A tab another live session already owns is not handed to a restored one.
func TestRestoreKeepsOtherOwners(t *testing.T) {
	home := profileHome(t)
	s := keepServer(t)
	a, _ := s.sessionFor(named("x", "a", ""))
	s.claim(a, "T1")
	s.persist()

	s2 := keepServer(t)
	b, _ := s2.sessionFor(named("y", "b", ""))
	s2.claim(b, "T1")
	s2.mu.Lock()
	s2.restoreLinkLocked(b.ln, map[target.ID]bool{"T1": true})
	s2.mu.Unlock()
	if b.ln.owner["T1"] != "y#b" || s2.sessions["x#a"] != nil {
		t.Fatalf("owner %q, restored %+v", b.ln.owner["T1"], s2.sessions["x#a"])
	}
	_ = home
}

// Losing the CDP connection (Chrome may still be running) keeps the
// sessions' tabs for the reconnect instead of forgetting them.
func TestDropKeepsTabsForReconnect(t *testing.T) {
	profileHome(t)
	s := keepServer(t)
	a, _ := s.sessionFor(named("x", "a", ""))
	s.claim(a, "T1")
	a.cur = "T1"
	s.mu.Lock()
	s.dropLocked(a.ln)
	if len(a.owned) != 0 || s.restore["x#a"].Current != "T1" {
		t.Fatalf("after drop: owned %v pending %+v", a.owned, s.restore)
	}
	s.restoreLinkLocked(a.ln, map[target.ID]bool{"T1": true})
	s.mu.Unlock()
	if !a.owned["T1"] || a.cur != "T1" {
		t.Fatalf("after reconnect: %+v", a)
	}
}

// Close drops the links but leaves the saved state as it was.
func TestCloseKeepsSavedState(t *testing.T) {
	home := profileHome(t)
	s := keepServer(t)
	a, _ := s.sessionFor(named("x", "a", ""))
	s.claim(a, "T1")
	s.persist()
	if err := s.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.persist() // a request finishing after Close must not wipe the file
	if g := readSaved(t, home)["x#a"]; len(g.Tabs) != 1 {
		t.Fatalf("saved after Close: %+v", readSaved(t, home))
	}
}

func TestNoStateFileWithoutKeepSessions(t *testing.T) {
	home := profileHome(t)
	s := &Server{}
	s.Init()
	a, _ := s.sessionFor(named("x", "a", ""))
	s.claim(a, "T1")
	s.persist()
	if _, err := os.Stat(filepath.Join(home, sessionsFile)); !os.IsNotExist(err) {
		t.Fatalf("state file written: %v", err)
	}
}

// A saved session nobody asked for yet is recreated when its link attaches,
// so the default session cannot adopt its tabs.
func TestRestoreCreatesSession(t *testing.T) {
	home := profileHome(t)
	s := keepServer(t)
	a, _ := s.sessionFor(named("x", "a", ""))
	s.claim(a, "T1")
	s.persist()

	s2 := keepServer(t)
	prof, _ := profile.Resolve(home, "")
	s2.mu.Lock()
	ln, _ := s2.linkForLocked(prof)
	s2.restoreLinkLocked(ln, map[target.ID]bool{"T1": true})
	s2.mu.Unlock()
	got := s2.sessions["x#a"]
	if got == nil || got.id != "x#a" || got.base != "x" || !got.owned["T1"] || got.cur != "" || ln.owner["T1"] != "x#a" {
		t.Fatalf("restored: %+v", got)
	}
	if list := s2.Sessions(); len(list) != 1 || list[0].Name != "a" || list[0].Tabs != 1 {
		t.Fatalf("Sessions: %+v", list)
	}
}
