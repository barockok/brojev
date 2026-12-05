package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"
)

// This file is the in-process face of the daemon, used by package embed: the
// same request path as the unix socket, minus the socket. A program that
// embeds brojev calls Init once, then Do for every request, and Close at the
// end. Leases ("hello") do not exist in-process: the embedder decides when a
// session is done, with Sessions (lastUsed) and CloseSession.

// Do runs one request in-process, exactly as the socket handler would for a
// non-hello method, and returns the marshalled result. session is the
// caller's session base (the id a brojev-mcp process would send); a "session"
// name in params selects a window of that base, as over the socket.
func (s *Server) Do(ctx context.Context, session, method string, params json.RawMessage) (json.RawMessage, error) {
	if method == "hello" {
		// A lease ties a session to a live socket connection; in-process the
		// embedder owns the lifecycle instead (CloseSession).
		return nil, errors.New("hello: leases are not used in-process; close sessions with CloseSession")
	}
	out, err := s.dispatch(ctx, Request{Method: method, Session: session, Params: params})
	if err != nil {
		return nil, err
	}
	if out == nil {
		return nil, nil
	}
	return json.Marshal(out)
}

// touch records that a request just acquired sess.
func (s *Server) touch(sess *session) {
	s.mu.Lock()
	sess.lastUsed = time.Now()
	s.mu.Unlock()
}

// SessionInfo describes one live session (one window on one profile).
type SessionInfo struct {
	Key      string    `json:"key"`            // id for CloseSession: base, base#name, plus @profile for unnamed sessions
	Base     string    `json:"base"`           // the caller's session base (one MCP server, or one Do caller)
	Name     string    `json:"name,omitempty"` // the "session" param the caller picked; empty for the unnamed window
	Profile  string    `json:"profile"`
	LastUsed time.Time `json:"lastUsed"` // when a request last acquired the session
	Tabs     int       `json:"tabs"`     // tabs the session owns
	Default  bool      `json:"default,omitempty"`
}

// Sessions lists the live sessions, most recently used first.
func (s *Server) Sessions() []SessionInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]SessionInfo, 0, len(s.sessions))
	for _, sess := range s.sessions {
		out = append(out, SessionInfo{
			Key:      sess.key,
			Base:     sess.base,
			Name:     strings.TrimPrefix(strings.TrimPrefix(sess.id, sess.base), subSep),
			Profile:  sess.prof.Name,
			LastUsed: sess.lastUsed,
			Tabs:     len(sess.owned),
			Default:  sess.isDefault(),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].LastUsed.Equal(out[j].LastUsed) {
			return out[i].LastUsed.After(out[j].LastUsed)
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// CloseSession closes the tabs key owns and forgets it, as the lease reaper
// does when an MCP process goes away. The default session is shared (it sees
// every tab no named session owns) and is refused, as reap skips it.
//
// A request of that session still running finishes first: the session's
// action queue is taken before anything is torn down.
func (s *Server) CloseSession(ctx context.Context, key string) error {
	s.mu.Lock()
	sess := s.sessions[key]
	s.mu.Unlock()
	if sess == nil {
		return fmt.Errorf("no session %q", key)
	}
	if sess.isDefault() {
		return errors.New("the default session is shared and cannot be closed")
	}
	done, err := sess.acquire(ctx)
	if err != nil {
		return err
	}
	defer done()
	s.mu.Lock()
	if s.sessions[key] != sess { // closed meanwhile
		s.mu.Unlock()
		return nil
	}
	tabs := s.forgetSessionLocked(sess)
	s.mu.Unlock()
	closeTabs(tabs)
	s.persist()
	log.Printf("session %s closed: %d tab(s)", key, len(tabs))
	return nil
}

// Close stops Serve (if running) and drops every CDP connection, with the
// pages and sessions on them. Chrome itself keeps running: brojev is built so
// that Chrome outlives the daemon and is reattached by the next one (logins,
// open windows and an attach-mode Allow survive an upgrade). Quitting Chrome
// is the caller's business (for example the profile tool's use+quit).
func (s *Server) Close(_ context.Context) error {
	s.stop()
	s.mu.Lock()
	defer s.mu.Unlock()
	// Tabs are left open (they always were: Chrome outlives the engine),
	// and with KeepSessions the saved state stays as the last request left
	// it, so the next engine on this home restores the sessions.
	s.closing = true
	for base, t := range s.pending {
		t.Stop()
		delete(s.pending, base)
	}
	for _, ln := range s.links {
		s.dropLocked(ln)
	}
	s.sessions = map[string]*session{}
	return nil
}
