package page

// Secret typing against real Chrome (BROJEV_E2E=1, see e2e_test.go).

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func init() {
	fixtures["/secret"] = `<title>secret</title><input id=u aria-label="User"><input id=pw type=password aria-label="Password">
<input id=other aria-label="Other"><button id=tog type=button onclick="pw.type = pw.type == 'password' ? 'text' : 'password'">Show</button>
<script>pw.addEventListener('focus', () => { if (location.hash == '#move') history.replaceState(0, '', '/secret?moved=1'); });</script>`
}

const pageSecret = "Qw3rty-Pa55word!"

func fixed(value string, seen *[]SecretTarget) SecretFunc {
	return func(_ context.Context, t SecretTarget) (string, error) {
		if seen != nil {
			*seen = append(*seen, t)
		}
		return value, nil
	}
}

func fieldValue(t *testing.T, p *Page, ctx context.Context, id string) string {
	t.Helper()
	return mainJSON[string](t, p, ctx, `document.getElementById('`+id+`').value`)
}

func TestSecretTypesAndMasks(t *testing.T) {
	p, ctx := open(t, "/secret")
	s := snap(t, p, ctx)
	pw := find(t, s, "textbox", "Password")
	var seen []SecretTarget
	res := need[*Result](t)(p.Type(ctx, pw, "{{secret:a/b}}", TypeOptions{Secret: fixed(pageSecret, &seen)}))
	if v := fieldValue(t, p, ctx, "pw"); v != pageSecret {
		t.Fatalf("field = %q", v)
	}
	if len(seen) != 1 || seen[0].Tag != "input" || seen[0].InputType != "password" || seen[0].TopURL != shared.base+"/secret" || seen[0].FrameURL != seen[0].TopURL {
		t.Fatalf("target: %+v", seen)
	}
	if strings.Contains(res.URL+res.Title+res.Note, pageSecret) {
		t.Fatalf("result: %+v", res)
	}

	// The page flips the type: still masked, whatever the type attribute says.
	mainJSON[string](t, p, ctx, `(document.getElementById('tog').click(), document.getElementById('pw').type)`)
	out := snap(t, p, ctx).String()
	if strings.Contains(out, pageSecret) || !strings.Contains(out, `"Password" value="••••••••"`) {
		t.Fatalf("snapshot after the flip to text:\n%s", out)
	}
	// The page cannot see or clear the mark: it is in the isolated world.
	if mainJSON[bool](t, p, ctx, `typeof globalThis.__bj === 'undefined'`) != true {
		t.Fatal("the page can see the brojev library")
	}

	// Append and key text are refused and change nothing.
	if _, err := p.Type(ctx, pw, "x", TypeOptions{Append: true}); err == nil {
		t.Fatal("append on a marked field")
	}
	if _, err := p.KeyType(ctx, "x"); err == nil {
		t.Fatal("key text into a marked field")
	}
	if _, err := p.Key(ctx, "ControlOrMeta+X"); err == nil {
		t.Fatal("cut from a marked field")
	}
	if v := fieldValue(t, p, ctx, "pw"); v != pageSecret {
		t.Fatalf("field changed to %q", v)
	}
	// Other fields are not affected by the mark.
	user := find(t, s, "textbox", "User")
	need[*Result](t)(p.Type(ctx, user, "ada", TypeOptions{}))
	need[*Result](t)(p.Type(ctx, user, "!", TypeOptions{Append: true}))
	need[*Result](t)(p.KeyType(ctx, "?"))

	// A normal type replaces it and clears the mark.
	need[*Result](t)(p.Type(ctx, pw, "plain", TypeOptions{}))
	if out := snap(t, p, ctx).String(); !strings.Contains(out, `"Password" value="plain"`) {
		t.Fatalf("after a normal type:\n%s", out)
	}
	need[*Result](t)(p.Type(ctx, pw, "2", TypeOptions{Append: true}))
	need[*Result](t)(p.KeyType(ctx, "3"))
	if v := fieldValue(t, p, ctx, "pw"); v != "plain23" {
		t.Fatalf("field = %q", v)
	}
}

func TestSecretNeedsAResolver(t *testing.T) {
	p, ctx := open(t, "/secret")
	pw := find(t, snap(t, p, ctx), "textbox", "Password")
	for _, text := range []string{"{{secret:a/b}}", "x{{secret:a/b}}", "{{secret:a b}}"} {
		if _, err := p.Type(ctx, pw, text, TypeOptions{}); err == nil || strings.Contains(err.Error(), "a/b") {
			t.Fatalf("%q: %v", text, err)
		}
	}
	if _, err := p.KeyType(ctx, "{{secret:a/b}}"); err == nil {
		t.Fatal("key text with a reference")
	}
	if _, err := p.Eval(ctx, "'{{secret:a/b}}'"); err == nil {
		t.Fatal("eval with a reference")
	}
	if v := fieldValue(t, p, ctx, "pw"); v != "" {
		t.Fatalf("something was typed: %q", v)
	}
}

func TestSecretResolverErrorTypesNothing(t *testing.T) {
	p, ctx := open(t, "/secret")
	pw := find(t, snap(t, p, ctx), "textbox", "Password")
	_, err := p.Type(ctx, pw, "{{secret:a/b}}", TypeOptions{Secret: func(context.Context, SecretTarget) (string, error) {
		return "", errors.New("vault: denied")
	}})
	if err == nil || err.Error() != "vault: denied" {
		t.Fatalf("error = %v, want the resolver's message unchanged", err)
	}
	if _, err := p.Type(ctx, pw, "{{secret:a/b}}", TypeOptions{Secret: fixed("", nil)}); err == nil {
		t.Fatal("an empty value was accepted")
	}
	if v := fieldValue(t, p, ctx, "pw"); v != "" {
		t.Fatalf("something was typed: %q", v)
	}
	// Nothing was marked either: append still works.
	need[*Result](t)(p.Type(ctx, pw, "a", TypeOptions{Append: true}))
}

// The URLs come from the frame tree when the resolver is called, after the
// field took focus, not from an earlier read.
func TestSecretURLsAreReadAtTypingTime(t *testing.T) {
	p, ctx := open(t, "/secret#move")
	pw := find(t, snap(t, p, ctx), "textbox", "Password")
	var seen []SecretTarget
	need[*Result](t)(p.Type(ctx, pw, "{{secret:a/b}}", TypeOptions{Secret: fixed(pageSecret, &seen)}))
	if len(seen) != 1 || seen[0].TopURL != shared.base+"/secret?moved=1" || seen[0].FrameURL != seen[0].TopURL {
		t.Fatalf("seen: %+v", seen)
	}
}

// A page that moves focus while the resolver runs does not get the value.
func TestSecretFocusStolenDuringResolve(t *testing.T) {
	p, ctx := open(t, "/secret")
	pw := find(t, snap(t, p, ctx), "textbox", "Password")
	_, err := p.Type(ctx, pw, "{{secret:a/b}}", TypeOptions{Secret: func(context.Context, SecretTarget) (string, error) {
		mainJSON[bool](t, p, ctx, `(document.getElementById('other').focus(), true)`)
		return pageSecret, nil
	}})
	if err == nil || !strings.Contains(err.Error(), "nothing was typed") {
		t.Fatalf("error = %v", err)
	}
	for _, id := range []string{"pw", "other", "u"} {
		if v := fieldValue(t, p, ctx, id); v != "" {
			t.Fatalf("%s = %q", id, v)
		}
	}
}

func TestSecretRefusedFields(t *testing.T) {
	p, ctx := open(t, "/form")
	s := snap(t, p, ctx)
	for _, c := range [][2]string{{"date", "Day"}, {"textbox", "Editor"}, {"checkbox", "Accept terms"}} {
		_, err := p.Type(ctx, find(t, s, c[0], c[1]), "{{secret:a/b}}", TypeOptions{Secret: func(context.Context, SecretTarget) (string, error) {
			t.Errorf("the resolver was asked for %s", c[1])
			return "v", nil
		}})
		if err == nil {
			t.Errorf("%s: a secret went into a field it may not fill", c[1])
		}
	}
}
