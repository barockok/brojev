package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/barockok/brojev/internal/secret"
)

const testRef = "{{secret:site/pw}}"

// Every place that takes text refuses a reference before the request touches
// a session, a tab or a model, and the error does not echo the text.
func TestSecretRefusalTable(t *testing.T) {
	withResolver := &Server{Secrets: func(context.Context, secret.Request) (string, error) { return "v", nil }}
	without := &Server{}
	table := []struct{ name, method, params string }{
		{"key text", "keytype", `{"text":"` + testRef + `"}`},
		{"key combo", "key", `{"combo":"` + testRef + `"}`},
		{"dialog text", "dialog", `{"accept":true,"text":"` + testRef + `"}`},
		{"run goal", "run", `{"goal":"type ` + testRef + `"}`},
		{"run values", "run", `{"goal":"g","values":{"password":"` + testRef + `"}}`},
		{"eval js", "eval", `{"js":"'` + testRef + `'"}`},
		{"navigate url", "navigate", `{"url":"https://e.test/?q=` + testRef + `"}`},
		{"tab_new url", "tab_new", `{"url":"https://e.test/?q=` + testRef + `"}`},
		{"tabs url", "tab_switch", `{"targetId":"` + testRef + `"}`},
		{"fetch url", "fetch", `{"url":"https://e.test/` + testRef + `"}`},
		{"select values", "select", `{"ref":"e1","values":["` + testRef + `"]}`},
		{"wait text", "wait", `{"text":"` + testRef + `"}`},
		{"type element ref", "type", `{"ref":"` + testRef + `","text":"x"}`},
		{"type near-miss prefix", "type", `{"ref":"e1","text":"a` + testRef + `"}`},
		{"type near-miss suffix", "type", `{"ref":"e1","text":"` + testRef + ` "}`},
		{"type near-miss space", "type", `{"ref":"e1","text":"{{secret:a b}}"}`},
		{"type near-miss open", "type", `{"ref":"e1","text":"{{secret:abc"}`},
		{"type append", "type", `{"ref":"e1","text":"` + testRef + `","append":true}`},
		{"profile name", "profile", `{"action":"add","name":"` + testRef + `"}`},
	}
	for _, srv := range []*Server{withResolver, without} {
		for _, c := range table {
			_, err := srv.dispatch(context.Background(), Request{Method: c.method, Params: json.RawMessage(c.params)})
			if err == nil {
				t.Errorf("%s: not refused", c.name)
				continue
			}
			if strings.Contains(err.Error(), "site/pw") {
				t.Errorf("%s: error echoes the reference: %v", c.name, err)
			}
		}
	}
}

func TestSecretTypeGate(t *testing.T) {
	on := &Server{Secrets: func(context.Context, secret.Request) (string, error) { return "v", nil }}
	off := &Server{}
	ok := Request{Method: "type", Params: json.RawMessage(`{"ref":"e1","text":"` + testRef + `"}`)}
	if err := on.checkSecretRefs(ok); err != nil {
		t.Errorf("a reference with a resolver: %v", err)
	}
	if err := off.checkSecretRefs(ok); err != secret.ErrNoResolver {
		t.Errorf("a reference without a resolver: %v, want ErrNoResolver", err)
	}
	plain := Request{Method: "type", Params: json.RawMessage(`{"ref":"e1","text":"hello","append":true}`)}
	for _, s := range []*Server{on, off} {
		if err := s.checkSecretRefs(plain); err != nil {
			t.Errorf("plain text: %v", err)
		}
	}
	if err := off.checkSecretRefs(Request{Method: "keytype", Params: json.RawMessage(`{"text":"hello {{ secret }}"}`)}); err != nil {
		t.Errorf("text without the marker: %v", err)
	}
}
