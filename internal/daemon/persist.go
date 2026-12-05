package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/chromedp/cdproto/target"

	"github.com/barockok/brojev/internal/browser"
)

// Session persistence (Server.KeepSessions). Chrome outlives the engine by
// design, but a new engine starts with no sessions, so after a restart an
// agent's tabs belong to nobody ("another brojev session") and its session
// name opens a new window. With KeepSessions the engine saves each named
// session (key, profile, owned tabs, current tab) to Home/sessions.json
// whenever that changes, and a new engine on the same home gives the tabs
// that still exist back to their sessions once the profile's Chrome is
// attached again.

const sessionsFile = "sessions.json"

type savedSession struct {
	Key     string   `json:"key"`
	ID      string   `json:"id"`
	Base    string   `json:"base"`
	Profile string   `json:"profile"`
	Tabs    []string `json:"tabs"`
	Current string   `json:"current,omitempty"`
}

type savedState struct {
	Sessions []savedSession `json:"sessions"`
}

func sessionsPath() string { return filepath.Join(Home(), sessionsFile) }

// loadSessions reads the saved sessions into s.restore. A missing or
// unreadable file means nothing to restore; it is not an error to start.
func (s *Server) loadSessions() {
	b, err := os.ReadFile(sessionsPath())
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("sessions: %v", err)
		}
		return
	}
	var st savedState
	if err := json.Unmarshal(b, &st); err != nil {
		log.Printf("sessions: ignoring %s: %v", sessionsPath(), err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.restore = map[string]savedSession{}
	for _, e := range st.Sessions {
		if e.Key != "" && e.Profile != "" && len(e.Tabs) > 0 {
			s.restore[e.Key] = e
		}
	}
	s.lastSaved = b
}

// stateLocked returns the state to save: live named sessions with tabs, plus
// saved ones whose Chrome has not been attached yet (they must survive a
// restart that never touched their profile).
func (s *Server) stateLocked() savedState {
	st := savedState{Sessions: []savedSession{}}
	for key, sess := range s.sessions {
		if sess.isDefault() || len(sess.owned) == 0 {
			continue
		}
		e := savedSession{Key: key, ID: sess.id, Base: sess.base, Profile: sess.prof.Name}
		for id := range sess.owned {
			e.Tabs = append(e.Tabs, string(id))
		}
		sort.Strings(e.Tabs)
		if sess.owned[sess.cur] {
			e.Current = string(sess.cur)
		}
		st.Sessions = append(st.Sessions, e)
	}
	for key, e := range s.restore {
		if live := s.sessions[key]; live != nil && len(live.owned) > 0 {
			continue
		}
		st.Sessions = append(st.Sessions, e)
	}
	sort.Slice(st.Sessions, func(i, j int) bool { return st.Sessions[i].Key < st.Sessions[j].Key })
	return st
}

// persist writes the session state if it changed since the last write. It
// is called after every request and session change, so it compares first
// and writes atomically (temp file + rename): a crash mid-write leaves the
// previous state, never a torn file.
func (s *Server) persist() {
	if !s.KeepSessions {
		return
	}
	s.mu.Lock()
	if s.closing { // Close dropped the links; the file keeps the last state
		s.mu.Unlock()
		return
	}
	b, err := json.MarshalIndent(s.stateLocked(), "", "  ")
	if err != nil || bytes.Equal(b, s.lastSaved) {
		s.mu.Unlock()
		return
	}
	s.lastSaved = b
	s.saveSeq++
	seq := s.saveSeq
	s.mu.Unlock()

	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	if seq <= s.writtenSeq { // a newer state was already written
		return
	}
	if err := writeAtomic(sessionsPath(), b); err != nil {
		log.Printf("sessions: %v", err)
		return
	}
	s.writtenSeq = seq
}

func writeAtomic(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// restorePending gives saved sessions on ln their tabs back, once ln has a
// live browser. It costs a map check when nothing is pending, so dispatch
// calls it on every request: the restore is lazy, on the first use of a
// profile after a restart (or after a reconnect, see dropLocked).
func (s *Server) restorePending(ctx context.Context, ln *link, b *browser.Browser) {
	s.mu.Lock()
	due := false
	for _, e := range s.restore {
		if prof, err := resolveProfile(e.Profile); err != nil || linkKey(prof) == ln.key {
			due = true
			break
		}
	}
	s.mu.Unlock()
	if !due {
		return
	}
	pages, err := b.Pages(ctx)
	if err != nil {
		return // try again on the next request
	}
	alive := make(map[target.ID]bool, len(pages))
	for _, t := range pages {
		alive[t.TargetID] = true
	}
	s.mu.Lock()
	s.restoreLinkLocked(ln, alive)
	s.mu.Unlock()
	s.persist()
}

// restoreLinkLocked restores the saved sessions on ln: tabs that no longer
// exist (alive is ln's Chrome's page targets) are dropped, a session with
// none left is forgotten, and a tab another live session already owns
// stays with it. A session the caller already recreated (same key) gets the
// tabs; otherwise the session is recreated here, so that its tabs are owned
// before any other session can see them as free.
func (s *Server) restoreLinkLocked(ln *link, alive map[target.ID]bool) {
	if s.sessions == nil {
		s.sessions = map[string]*session{}
	}
	for key, e := range s.restore {
		prof, err := resolveProfile(e.Profile)
		if err != nil { // the profile was removed
			delete(s.restore, key)
			continue
		}
		if linkKey(prof) != ln.key {
			continue
		}
		delete(s.restore, key)
		var tabs []target.ID
		for _, id := range e.Tabs {
			t := target.ID(id)
			if alive[t] && (ln.owner[t] == "" || ln.owner[t] == key) {
				tabs = append(tabs, t)
			}
		}
		if len(tabs) == 0 {
			continue
		}
		sess := s.sessions[key]
		if sess == nil {
			sess = &session{id: e.ID, key: key, base: e.Base, prof: prof, ln: ln, sem: make(chan struct{}, 1), owned: map[target.ID]bool{}, lastUsed: time.Now()}
			s.sessions[key] = sess
			s.reapLaterLocked(e.Base)
		} else if sess.ln != ln {
			continue
		}
		for _, t := range tabs {
			ln.owner[t] = key
			sess.owned[t] = true
		}
		if cur := target.ID(e.Current); sess.cur == "" && sess.owned[cur] {
			sess.cur = cur
		}
	}
}

// saveForReconnectLocked keeps the tabs of ln's sessions as pending restore
// entries before dropLocked forgets them. A dropped CDP connection does not
// mean Chrome quit: if the tabs are still there when ln reconnects, their
// sessions get them back; if Chrome did quit, the restore drops them.
func (s *Server) saveForReconnectLocked(ln *link) {
	if !s.KeepSessions || s.closing {
		return
	}
	for key, sess := range s.sessions {
		if sess.ln != ln || sess.isDefault() || len(sess.owned) == 0 {
			continue
		}
		e := savedSession{Key: key, ID: sess.id, Base: sess.base, Profile: sess.prof.Name}
		for id := range sess.owned {
			e.Tabs = append(e.Tabs, string(id))
		}
		sort.Strings(e.Tabs)
		if sess.owned[sess.cur] {
			e.Current = string(sess.cur)
		}
		if s.restore == nil {
			s.restore = map[string]savedSession{}
		}
		s.restore[key] = e
	}
}

// reapLaterLocked: the socket daemon ends a session when its brojev-mcp
// process goes away (its lease). A session restored from the file may
// belong to a process that never comes back, so it gets the same grace
// period as a dropped lease; a reconnect (hello) cancels it. In-process
// (embed) there are no leases: the embedder retires sessions itself.
func (s *Server) reapLaterLocked(base string) {
	if !s.serving || s.leases[base] > 0 || s.pending[base] != nil {
		return
	}
	if s.pending == nil {
		s.pending = map[string]*time.Timer{}
	}
	s.pending[base] = time.AfterFunc(graceDuration(), func() { s.reap(base) })
}
