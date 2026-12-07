package page

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/barockok/brojev/internal/secret"
)

// SecretTarget is what the page knows about a field at the moment a secret
// is about to be typed into it: URLs from the CDP frame tree read just now,
// and the element's tag and input type. The engine adds the profile and
// session and calls the embedder's resolver.
type SecretTarget struct {
	TopURL, FrameURL string
	Tag, InputType   string
}

// SecretFunc resolves the reference being typed into the field described by
// t to its value. It is called after the field is focused and immediately
// before the text is inserted.
type SecretFunc func(ctx context.Context, t SecretTarget) (string, error)

// secretState is what a Page remembers about secrets it typed.
type secretState struct {
	used bool     // a mark was ever made on this page: only then do key checks scan frames
	vals []string // values typed, so replies can be scrubbed of an exact echo
}

func (p *Page) noteSecret(value string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.secrets.used = true
	for _, v := range p.secrets.vals {
		if v == value {
			return
		}
	}
	p.secrets.vals = append(p.secrets.vals, value)
}

func (p *Page) secretsUsed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.secrets.used
}

// Redact replaces any exact echo of a typed secret in s (a page that puts
// the value in its URL, title or text) with a placeholder. It is a backstop
// for replies; masking in snapshots is the primary defence.
func (p *Page) Redact(s string) string {
	if p == nil {
		return s
	}
	p.mu.Lock()
	vals := append([]string(nil), p.secrets.vals...)
	p.mu.Unlock()
	if len(vals) == 0 {
		return s
	}
	return secret.Redact(s, vals)
}

// RedactBytes is Redact for a JSON reply.
func (p *Page) RedactBytes(b []byte) []byte {
	if p == nil {
		return b
	}
	p.mu.Lock()
	n := len(p.secrets.vals)
	p.mu.Unlock()
	if n == 0 {
		return b
	}
	return []byte(p.Redact(string(b)))
}

// secretInputTypes are the input types a secret may be typed into.
var secretInputTypes = map[string]bool{"": true, "text": true, "search": true, "email": true, "tel": true, "url": true, "password": true, "number": true}

var errSecretField = errors.New("a secret can only be typed into a text input or a textarea; nothing was typed")

var errMarked = errors.New("this field holds a typed secret, so text cannot be appended to it or typed key by key; type again without append to replace it")

// focusedSecret reports whether the focused element of any frame holds a
// typed secret. It costs nothing on a page that never had one.
func (p *Page) focusedSecret(ctx context.Context) (bool, error) {
	if !p.secretsUsed() {
		return false, nil
	}
	fs, err := p.frames(ctx)
	if err != nil {
		return false, err
	}
	for _, f := range fs {
		var on bool
		if err := p.eval(ctx, f, "__bj.activeSecret()", &on); err != nil {
			return false, fmt.Errorf("could not check the focused field for a typed secret: %w", err)
		}
		if on {
			return true, nil
		}
	}
	return false, nil
}

func (p *Page) isSecretEl(ctx context.Context, f *frame, id int) (bool, error) {
	if !p.secretsUsed() {
		return false, nil
	}
	var on bool
	if err := p.eval(ctx, f, fmt.Sprintf("__bj.isSecret(%d)", id), &on); err != nil {
		return false, err
	}
	return on, nil
}

// checkKeyCombo refuses combos that would type text, or copy or cut, while
// the focused field holds a typed secret.
func (p *Page) checkKeyCombo(ctx context.Context, combo string) error {
	if !p.secretsUsed() {
		return nil
	}
	parts := strings.Split(strings.ToLower(combo), "+")
	key := parts[len(parts)-1]
	if key == "" && len(parts) > 1 { // "Control++"
		key = "+"
	}
	mods := map[string]bool{}
	for _, m := range parts[:len(parts)-1] {
		mods[m] = true
	}
	ctrl := mods["control"] || mods["ctrl"] || mods["meta"] || mods["cmd"] || mods["command"] || mods["controlormeta"]
	risky := (ctrl && (key == "c" || key == "x" || key == "insert")) || (mods["shift"] && key == "delete") ||
		(!ctrl && !mods["alt"] && len([]rune(key)) == 1)
	if !risky {
		return nil
	}
	on, err := p.focusedSecret(ctx)
	if err != nil {
		return err
	}
	if on {
		return fmt.Errorf("key %s: the focused field holds a typed secret; typing, copying or cutting from it is refused", combo)
	}
	return nil
}

// typeSecret types the value of a secret reference into ref. The value goes
// from the resolver to the field and nowhere else.
func (p *Page) typeSecret(ctx context.Context, r string, o TypeOptions) (*Result, error) {
	f, id, pt, err := p.point(ctx, r, "{editable:true}")
	if err != nil {
		return nil, err
	}
	if !(pt.Tag == "textarea" || (pt.Tag == "input" && secretInputTypes[pt.Type])) {
		return nil, errSecretField
	}
	return p.do(ctx, func(ctx context.Context) error {
		if err := p.clickAt(ctx, pt.X, pt.Y, ClickOptions{}); err != nil {
			return err
		}
		p.cursorTyping(ctx, true, &pt.Rect)
		defer p.cursorTyping(ctx, false, nil)
		var focused bool
		if err := p.eval(ctx, f, fmt.Sprintf("__bj.focusEl(%d, true)", id), &focused); err != nil {
			return err
		}
		if !focused {
			return fmt.Errorf("%s did not take focus", r)
		}
		// Frame URLs and the element's kind are read now, not from an earlier
		// snapshot: the page may have navigated since the click.
		tgt, err := p.secretTarget(ctx, f, id)
		if err != nil {
			return err
		}
		value, err := o.Secret(ctx, tgt)
		if err != nil {
			return err // the resolver's own message, unchanged
		}
		if value == "" {
			return errors.New("the secret resolver returned an empty value; nothing was typed")
		}
		// The page may have moved focus while the resolver ran (a script on
		// the focus event): insert only into the field that was resolved for.
		var st struct {
			Focused bool   `json:"focused"`
			Tag     string `json:"tag"`
			Type    string `json:"type"`
		}
		if err := p.eval(ctx, f, fmt.Sprintf("__bj.secretTarget(%d)", id), &st); err != nil || !st.Focused || st.Tag != tgt.Tag || st.Type != tgt.InputType {
			return errors.New("the field lost focus or changed before the secret could be typed; nothing was typed")
		}
		// Mark before inserting: from here on any snapshot masks the field.
		if err := p.eval(ctx, f, fmt.Sprintf("__bj.markSecret(%d, true)", id), nil); err != nil {
			return errors.New("could not mark the field as holding a secret; nothing was typed")
		}
		p.noteSecret(value)
		kb := p.keyboard()
		if err := kb.InsertText(ctx, value); err != nil {
			return errors.New("typing the secret failed")
		}
		if o.Submit {
			return kb.Press(ctx, "Enter")
		}
		return nil
	})
}

// secretTarget reads the frame tree now and the element's kind.
func (p *Page) secretTarget(ctx context.Context, f *frame, id int) (SecretTarget, error) {
	fs, err := p.frames(ctx)
	if err != nil {
		return SecretTarget{}, err
	}
	t := SecretTarget{}
	found := false
	for _, x := range fs {
		if x.num == 0 {
			t.TopURL = x.URL
		}
		if x.ID == f.ID {
			t.FrameURL, found = x.URL, true
		}
	}
	if !found {
		return SecretTarget{}, errors.New("the frame of the field is gone; nothing was typed")
	}
	var st struct {
		Focused bool   `json:"focused"`
		Tag     string `json:"tag"`
		Type    string `json:"type"`
	}
	if err := p.eval(ctx, f, fmt.Sprintf("__bj.secretTarget(%d)", id), &st); err != nil {
		return SecretTarget{}, err
	}
	if !st.Focused {
		return SecretTarget{}, errors.New("the field lost focus; nothing was typed")
	}
	if !(st.Tag == "textarea" || (st.Tag == "input" && secretInputTypes[st.Type])) {
		return SecretTarget{}, errSecretField
	}
	t.Tag, t.InputType = st.Tag, st.Type
	return t, nil
}

// refuseRefs is the page-level backstop of the engine's own check: text for
// a place that never takes a secret reference (an eval, a URL, a dialog
// answer, a select value) is refused if it carries one.
func refuseRefs(where string, texts ...string) error {
	for _, t := range texts {
		if strings.Contains(t, secret.Marker) {
			return secret.ErrElsewhere(where)
		}
	}
	return nil
}
