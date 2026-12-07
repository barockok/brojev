package secret

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		in   string
		want Kind
	}{
		{"{{secret:instagram/password}}", Ref},
		{"{{secret:a}}", Ref},
		{"{{secret:a.b-c_d:e}}", Ref},
		{"hello", Plain},
		{"", Plain},
		{"{{ secret:x}}", Plain},
		{"{secret:x}", Plain},
		{"{{SECRET:x}}", Plain},
		{"{{secret:}}", NearMiss},
		{"{{secret:a b}}", NearMiss},
		{"{{secret:a}} ", NearMiss},
		{" {{secret:a}}", NearMiss},
		{"{{secret:a}}\n", NearMiss},
		{"pw {{secret:a}}", NearMiss},
		{"{{secret:a}}{{secret:b}}", NearMiss},
		{"{{secret:a{b}}", NearMiss},
		{"{{secret:a}}}", NearMiss},
		{"{{secret:a", NearMiss},
		{"x{{secret:", NearMiss},
		{"{{secret:a\tb}}", NearMiss},
	}
	for _, c := range cases {
		if got := Classify(c.in); got != c.want {
			t.Errorf("Classify(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestCheckType(t *testing.T) {
	ref := "{{secret:x/y}}"
	cases := []struct {
		name     string
		text     string
		app, res bool
		want     error
	}{
		{"plain", "hello", false, false, nil},
		{"plain append", "hello", true, false, nil},
		{"ref", ref, false, true, nil},
		{"ref no resolver", ref, false, false, ErrNoResolver},
		{"ref append", ref, true, true, ErrAppend},
		{"near miss", "a" + ref, false, true, ErrNearMiss},
		{"near miss no resolver", "a" + ref, false, false, ErrNearMiss},
	}
	for _, c := range cases {
		if got := CheckType(c.text, c.app, c.res); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestScanJSONRefusalTable(t *testing.T) {
	ref := "{{secret:x}}"
	bad := map[string]string{
		"key text":      `{"text":"` + ref + `"}`,
		"dialog text":   `{"accept":true,"text":"` + ref + `"}`,
		"run goal":      `{"goal":"log in with ` + ref + `"}`,
		"run values":    `{"goal":"g","values":{"password":"` + ref + `"}}`,
		"eval js":       `{"js":"alert('` + ref + `')"}`,
		"navigate url":  `{"url":"https://e.test/?p=` + ref + `"}`,
		"select values": `{"ref":"e1","values":["` + ref + `"]}`,
		"files":         `{"files":["/tmp/` + ref + `"]}`,
		"name":          `{"name":"` + ref + `"}`,
		"key name":      `{"` + ref + `":1}`,
		"escaped":       `{"text":"{{secret:x}}"}`,
		"top level":     `"` + ref + `"`,
	}
	for name, p := range bad {
		err := ScanJSON(json.RawMessage(p))
		if err == nil {
			t.Errorf("%s: not refused", name)
			continue
		}
		if strings.Contains(err.Error(), "x}}") || strings.Contains(err.Error(), "log in") {
			t.Errorf("%s: error echoes the text: %v", name, err)
		}
	}
	good := []string{``, `{}`, `{"text":"hello"}`, `{"url":"https://e.test/{{ secret }}"}`, `{"n":1,"b":true,"x":null}`, `not json`}
	for _, p := range good {
		if err := ScanJSON(json.RawMessage(p)); err != nil {
			t.Errorf("%q refused: %v", p, err)
		}
	}
	// The type tool's own text is judged by CheckType, the rest still scanned.
	if err := ScanJSON(json.RawMessage(`{"ref":"e1","text":"`+ref+`"}`), "text"); err != nil {
		t.Errorf("allowed text refused: %v", err)
	}
	if err := ScanJSON(json.RawMessage(`{"ref":"`+ref+`","text":"a"}`), "text"); err == nil {
		t.Error("ref in the element ref argument not refused")
	}
}

func TestRedact(t *testing.T) {
	if got := Redact("url?p=hunter22&x=1", []string{"hunter22"}); got != "url?p=[secret]&x=1" {
		t.Errorf("got %q", got)
	}
	if got := Redact(`{"v":"a\"bcd"}`, []string{`a"bcd`}); got != `{"v":"[secret]"}` {
		t.Errorf("escaped form: %q", got)
	}
	if got := Redact("http://x/?pw=a%26b+c%21d", []string{"a&b c!d"}); got != "http://x/?pw=[secret]" {
		t.Errorf("url-encoded form: %q", got)
	}
	if got := Redact("<p>a&amp;b</p>", []string{"a&b-c"}); got != "<p>a&amp;b</p>" {
		t.Errorf("unrelated text changed: %q", got)
	}
	if got := Redact("<p>a&amp;b-c</p>", []string{"a&b-c"}); got != "<p>[secret]</p>" {
		t.Errorf("html-escaped form: %q", got)
	}
	if got := Redact("abc", []string{"ab"}); got != "abc" {
		t.Errorf("short value redacted: %q", got)
	}
}
