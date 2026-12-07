package embed

// Secret references, no browser needed: the engine refuses before it opens a
// session, so these run in a plain `go test`.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

const secretRef = "{{secret:site/pw}}"

func TestSecretsRefusedWithoutBrowser(t *testing.T) {
	isolate(t)
	resolverCalls := 0
	cases := map[string]struct {
		method, params string
		onlyNil        bool // refused only when no resolver is configured
	}{
		"type ref, nil resolver": {"type", `{"ref":"e1","text":"` + secretRef + `"}`, true},
		"type append":            {"type", `{"ref":"e1","text":"` + secretRef + `","append":true}`, false},
		"type near-miss":         {"type", `{"ref":"e1","text":"my ` + secretRef + `"}`, false},
		"type near-miss spaced":  {"type", `{"ref":"e1","text":"{{secret:a b}}"}`, false},
		"key text":               {"keytype", `{"text":"` + secretRef + `"}`, false},
		"dialog":                 {"dialog", `{"accept":true,"text":"` + secretRef + `"}`, false},
		"run goal":               {"run", `{"goal":"log in with ` + secretRef + `"}`, false},
		"run values":             {"run", `{"goal":"g","values":{"p":"` + secretRef + `"}}`, false},
		"eval":                   {"eval", `{"js":"'` + secretRef + `'"}`, false},
		"navigate":               {"navigate", `{"url":"https://e.test/` + secretRef + `"}`, false},
		"tab_new":                {"tab_new", `{"url":"https://e.test/` + secretRef + `"}`, false},
		"fetch":                  {"fetch", `{"url":"https://e.test/` + secretRef + `"}`, false},
		"select":                 {"select", `{"ref":"e1","values":["` + secretRef + `"]}`, false},
	}
	for _, resolver := range []bool{false, true} {
		cfg := Config{Home: t.TempDir(), Headless: true}
		if resolver {
			cfg.Secrets = func(context.Context, SecretRequest) (string, error) { resolverCalls++; return "v", nil }
		}
		e := start(t, cfg)
		for name, c := range cases {
			if c.onlyNil && resolver {
				continue
			}
			_, err := e.Do(context.Background(), "agent", c.method, json.RawMessage(c.params))
			if err == nil {
				t.Errorf("resolver=%v %s: not refused", resolver, name)
			} else if strings.Contains(err.Error(), "site/pw") {
				t.Errorf("resolver=%v %s: the error echoes the reference: %v", resolver, name, err)
			}
		}
		e.Close(context.Background())
	}
	if resolverCalls != 0 {
		t.Fatalf("the resolver ran %d times for refused calls", resolverCalls)
	}
}

func TestSecretsNilResolverMessage(t *testing.T) {
	isolate(t)
	e := start(t, Config{Home: t.TempDir(), Headless: true})
	_, err := e.Do(context.Background(), "agent", "type", json.RawMessage(`{"ref":"e1","text":"`+secretRef+`"}`))
	if err == nil || !strings.Contains(err.Error(), "not enabled") || !strings.Contains(err.Error(), "nothing was typed") {
		t.Fatalf("error: %v", err)
	}
}
