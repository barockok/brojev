package recaptcha

import (
	"net/url"
	"strings"
)

// Anchor is what the checkbox frame's URL says about the widget.
type Anchor struct {
	Sitekey    string
	Enterprise bool
	Invisible  bool
}

// ParseAnchor reads the sitekey, size and flavor from the URL of a reCAPTCHA
// anchor frame. ok is false for any other URL.
func ParseAnchor(raw string) (a Anchor, ok bool) {
	switch {
	case strings.Contains(raw, "/recaptcha/api2/anchor"):
	case strings.Contains(raw, "/recaptcha/enterprise/anchor"):
		a.Enterprise = true
	default:
		return Anchor{}, false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return Anchor{}, false
	}
	q := u.Query()
	a.Sitekey = q.Get("k")
	a.Invisible = q.Get("size") == "invisible"
	return a, true
}

// IsChallengeURL reports whether raw is the URL of the image challenge frame.
func IsChallengeURL(raw string) bool {
	return strings.Contains(raw, "/recaptcha/api2/bframe") || strings.Contains(raw, "/recaptcha/enterprise/bframe")
}
