// Package secret holds the secret-reference rules shared by every layer that
// accepts text: what a reference is, the request an embedder's resolver gets,
// and the refusals for text that must never carry a reference.
//
// An agent types a password without seeing it by passing a reference such as
// {{secret:instagram/password}} as the text of the type tool. The embedding
// program supplies the real value at the instant of typing (Resolver), and
// nothing derived from it is reported back.
package secret

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// Marker is the substring that makes text a reference or a near-miss.
const Marker = "{{secret:"

var refRe = regexp.MustCompile(`^\{\{secret:[^{}\s]+\}\}$`)

// Kind classifies a piece of text.
type Kind int

const (
	// Plain has no secret marker at all.
	Plain Kind = iota
	// Ref is exactly one reference.
	Ref
	// NearMiss contains the marker but is not exactly a reference.
	NearMiss
)

// Classify says whether text is a reference, a near-miss or plain text.
func Classify(text string) Kind {
	if !strings.Contains(text, Marker) {
		return Plain
	}
	if refRe.MatchString(text) {
		return Ref
	}
	return NearMiss
}

// Request describes one typing of a reference, for the Resolver.
type Request struct {
	Ref       string // the whole text argument, e.g. "{{secret:instagram/password}}"
	Profile   string // brojev profile name
	Session   string // session key, as Engine.Sessions reports it (base, base#name, plus @profile for an unnamed window)
	TopURL    string // top-level document URL from the CDP frame tree
	FrameURL  string // URL of the frame that owns the element (== TopURL in the main frame)
	Tag       string // lower-case element tag, e.g. "input"
	InputType string // lower-case type attribute for inputs, "" otherwise
}

// Resolver returns the value to type for r.Ref, or an error. The error text
// is shown to the agent unchanged, so it must not contain the value.
type Resolver func(ctx context.Context, r Request) (value string, err error)

// The refusals. The messages never contain the refused text.
var (
	ErrNoResolver = errors.New("type: secret references are not enabled here (the embedding program configured no secret resolver); nothing was typed")
	ErrAppend     = errors.New("type: a secret reference cannot be typed with append (the field would keep other text next to the secret); nothing was typed")
	ErrNearMiss   = errors.New("type: the text contains \"{{secret:\" but is not exactly one reference like {{secret:name}} (no spaces or braces in the name, nothing else around it); nothing was typed")
)

// ErrElsewhere is the refusal for a reference in a place that never takes one.
func ErrElsewhere(where string) error {
	return fmt.Errorf("refused: %s contains \"{{secret:\"; secret references are only accepted as the text of the type tool (this text would reach logs, URLs, page scripts or a model); nothing was done", where)
}

// CheckType validates the text and append flag of a type call. resolver is
// whether a resolver is configured.
func CheckType(text string, appendMode, resolver bool) error {
	switch Classify(text) {
	case NearMiss:
		return ErrNearMiss
	case Ref:
		if appendMode {
			return ErrAppend
		}
		if !resolver {
			return ErrNoResolver
		}
	}
	return nil
}

// ScanJSON refuses params that carry the marker anywhere in a string value
// or key, except the top-level fields named in allow (the type tool's text,
// which CheckType judges). It names the top-level field, never its content.
func ScanJSON(params json.RawMessage, allow ...string) error {
	if len(params) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(params, &v); err != nil {
		return nil // not our business; the tool reports bad params itself
	}
	obj, ok := v.(map[string]any)
	if !ok {
		if has(v) {
			return ErrElsewhere("the request")
		}
		return nil
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if strings.Contains(k, Marker) {
			return ErrElsewhere("an argument name")
		}
		skip := false
		for _, a := range allow {
			skip = skip || a == k
		}
		if !skip && has(obj[k]) {
			return ErrElsewhere(fmt.Sprintf("the %q argument", k))
		}
	}
	return nil
}

// ScanArgs is ScanJSON for already decoded arguments (a batch step).
func ScanArgs(args map[string]any, allow ...string) error {
	b, err := json.Marshal(args)
	if err != nil {
		return nil
	}
	return ScanJSON(b, allow...)
}

func has(v any) bool {
	switch x := v.(type) {
	case string:
		return strings.Contains(x, Marker)
	case []any:
		for _, e := range x {
			if has(e) {
				return true
			}
		}
	case map[string]any:
		for k, e := range x {
			if strings.Contains(k, Marker) || has(e) {
				return true
			}
		}
	}
	return false
}

// Redact replaces every occurrence of each value (and its JSON-escaped
// form) in s with a fixed placeholder. Values shorter than MinRedact are
// skipped: replacing one or two characters would wreck unrelated text.
func Redact(s string, values []string) string {
	for _, v := range values {
		if len(v) < MinRedact {
			continue
		}
		// The value as typed, and the forms a page or Chrome echoes it in:
		// JSON-escaped (an eval result), URL-encoded (a GET form, in the URL)
		// and HTML-escaped (text a page renders back).
		forms := []string{v, url.QueryEscape(v), url.PathEscape(v), html.EscapeString(v)}
		if b, err := json.Marshal(v); err == nil && len(b) > 2 {
			forms = append(forms, string(b[1:len(b)-1]))
		}
		for _, f := range forms {
			if len(f) >= MinRedact {
				s = strings.ReplaceAll(s, f, Placeholder)
			}
		}
	}
	return s
}

const (
	// MinRedact is the shortest value Redact will look for.
	MinRedact = 4
	// Placeholder stands in for a redacted value.
	Placeholder = "[secret]"
)
