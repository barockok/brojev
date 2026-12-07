package daemon

import (
	"context"
	"os"

	"github.com/barockok/brojev/internal/page"
	"github.com/barockok/brojev/internal/profile"
)

// cursorConfig is the pointer overlay setting for a session on prof: on when
// the profile (else Server.ShowCursor) asks for it and its Chrome has a
// window. A launched headless Chrome has nothing to watch, so it is skipped
// here at no cost; an attach-mode profile is the user's own headed Chrome.
// The page layer also checks the real Chrome's user agent once, which covers
// a Chrome that was already running in another mode.
//
// The travel time comes from BROJEV_CURSOR_MS (milliseconds, 0 to jump).
func (s *Server) cursorConfig(prof profile.Profile) page.CursorConfig {
	headless := !prof.Attach && prof.HeadlessOr(s.Headless)
	return page.CursorConfig{
		Enabled:  prof.CursorOr(s.ShowCursor) && !headless,
		Duration: page.ParseCursorMS(os.Getenv("BROJEV_CURSOR_MS")),
	}
}

// applyCursor sets p's overlay from the session's profile as it is in
// config.json now (so editing show_cursor needs no restart). It never fails
// the call that triggered it.
func (s *Server) applyCursor(ctx context.Context, sess *session, p *page.Page) {
	prof := sess.prof
	if fresh, err := resolveProfile(prof.Name); err == nil {
		prof = fresh
	}
	p.SetCursor(ctx, s.cursorConfig(prof))
}
