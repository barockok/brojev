package recaptcha

import "testing"

func TestParseAnchor(t *testing.T) {
	cases := []struct {
		url        string
		ok         bool
		sitekey    string
		enterprise bool
		invisible  bool
	}{
		{"https://www.google.com/recaptcha/api2/anchor?ar=1&k=6Labc&co=aHR0&size=normal&hl=en", true, "6Labc", false, false},
		{"https://www.google.com/recaptcha/api2/anchor?k=6Lxyz&size=invisible", true, "6Lxyz", false, true},
		{"https://www.google.com/recaptcha/enterprise/anchor?k=6Lent&size=compact", true, "6Lent", true, false},
		{"https://www.recaptcha.net/recaptcha/api2/anchor?k=6Lnet&size=normal", true, "6Lnet", false, false},
		{"https://www.google.com/recaptcha/api2/bframe?hl=en&k=6Labc", false, "", false, false},
		{"https://example.com/anchor?k=1", false, "", false, false},
		{"", false, "", false, false},
	}
	for _, c := range cases {
		a, ok := ParseAnchor(c.url)
		if ok != c.ok {
			t.Errorf("ParseAnchor(%q) ok = %v", c.url, ok)
			continue
		}
		if ok && (a.Sitekey != c.sitekey || a.Enterprise != c.enterprise || a.Invisible != c.invisible) {
			t.Errorf("ParseAnchor(%q) = %+v", c.url, a)
		}
	}
}

func TestIsChallengeURL(t *testing.T) {
	for url, want := range map[string]bool{
		"https://www.google.com/recaptcha/api2/bframe?hl=en":       true,
		"https://www.google.com/recaptcha/enterprise/bframe?hl=en": true,
		"https://www.google.com/recaptcha/api2/anchor?k=1":         false,
		"https://example.com/bframe":                               false,
	} {
		if got := IsChallengeURL(url); got != want {
			t.Errorf("IsChallengeURL(%q) = %v", url, got)
		}
	}
}
