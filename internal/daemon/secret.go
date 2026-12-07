package daemon

import (
	"context"
	"encoding/json"

	"github.com/barockok/brojev/internal/page"
	"github.com/barockok/brojev/internal/secret"
)

// checkSecretRefs is the engine's gate for secret references, run before a
// request touches a session, a tab or a model. Text with the marker is only
// accepted as the text of the type tool (and then only a whole reference,
// without append, and only when a resolver is configured). Anywhere else
// (key text, dialog text, run goal and values, eval js, URLs, select values,
// every other argument) it is refused with no side effect, because those
// places reach logs, URLs, page scripts or an external model.
func (s *Server) checkSecretRefs(req Request) error {
	if req.Method != "type" {
		return secret.ScanJSON(req.Params)
	}
	if err := secret.ScanJSON(req.Params, "text"); err != nil {
		return err
	}
	var a struct {
		Text   string `json:"text"`
		Append bool   `json:"append"`
	}
	if len(req.Params) > 0 {
		_ = json.Unmarshal(req.Params, &a)
	}
	return secret.CheckType(a.Text, a.Append, s.Secrets != nil)
}

// secretFor builds the page-level resolver for one type call: it adds the
// profile and session to what the page knows and calls the embedder's
// resolver. Nil when no resolver is configured.
func (s *Server) secretFor(sess *session, ref string) page.SecretFunc {
	if s.Secrets == nil {
		return nil
	}
	return func(ctx context.Context, t page.SecretTarget) (string, error) {
		return s.Secrets(ctx, secret.Request{
			Ref: ref, Profile: sess.prof.Name, Session: sess.key,
			TopURL: t.TopURL, FrameURL: t.FrameURL, Tag: t.Tag, InputType: t.InputType,
		})
	}
}
