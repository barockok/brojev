package chrome

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEndpointFromURL(t *testing.T) {
	var body string
	var status int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/json/version":
			w.WriteHeader(status)
			w.Write([]byte(body))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	host := strings.TrimPrefix(srv.URL, "http://")

	status, body = 200, `{"Browser":"Chrome/155","webSocketDebuggerUrl":"ws://127.0.0.1:9222/devtools/browser/abc"}`
	for _, base := range []string{srv.URL, srv.URL + "/"} {
		ep, err := EndpointFromURL(ctx, base)
		if err != nil {
			t.Fatal(err)
		}
		if want := "ws://" + host + "/devtools/browser/abc"; ep != want {
			t.Fatalf("EndpointFromURL(%q) = %q, want %q", base, ep, want)
		}
	}

	bad := []struct {
		name, base, body, want string
		status                 int
	}{
		{"non-200", srv.URL, "nope", "status 500", 500},
		{"bad json", srv.URL, "{", "bad /json/version", 200},
		{"missing field", srv.URL, `{"Browser":"x"}`, "no webSocketDebuggerUrl", 200},
		{"scheme", "ws://" + host, "", "http or https", 200},
		{"no host", "http://", "", "http or https", 200},
	}
	for _, c := range bad {
		status, body = c.status, c.body
		_, err := EndpointFromURL(ctx, c.base)
		if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), c.base) {
			t.Fatalf("%s: err = %v, want it to contain %q and the URL %q", c.name, err, c.want, c.base)
		}
	}
	// redirects are not followed
	red := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.invalid/json/version", http.StatusFound)
	}))
	defer red.Close()
	if _, err := EndpointFromURL(ctx, red.URL); err == nil || !strings.Contains(err.Error(), "status 302") {
		t.Fatalf("redirect must not be followed: %v", err)
	}
	// nothing listening
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	if _, err := EndpointFromURL(ctx, deadURL); err == nil || !strings.Contains(err.Error(), deadURL) {
		t.Fatalf("dead endpoint: %v", err)
	}
}

func TestEndpointFromURLHTTPS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"webSocketDebuggerUrl":"ws://localhost/devtools/browser/x"}`))
	}))
	defer srv.Close()
	// httptest's self-signed cert: swap in its client transport for this test
	old := httpClient.Transport
	httpClient.Transport = srv.Client().Transport
	defer func() { httpClient.Transport = old }()
	ep, err := EndpointFromURL(context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if want := "wss://" + strings.TrimPrefix(srv.URL, "https://") + "/devtools/browser/x"; ep != want {
		t.Fatalf("got %q, want %q", ep, want)
	}
}

func TestEndpointFromURLRedactsCredentials(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	live := strings.Replace(srv.URL, "http://", "http://user:s3cret@", 1)
	ctx := context.Background()
	_, err := EndpointFromURL(ctx, live)
	srv.Close()
	_, err2 := EndpointFromURL(ctx, live) // nothing listening now
	_, err3 := EndpointFromURL(ctx, "ftp://user:s3cret@host")
	for _, e := range []error{err, err2, err3} {
		if e == nil || strings.Contains(e.Error(), "s3cret") || strings.Contains(e.Error(), "user:") {
			t.Fatalf("error leaks credentials or is nil: %v", e)
		}
	}
	if got := RedactURL("http://a:b@h:1/x"); got != "http://redacted@h:1/x" {
		t.Fatalf("RedactURL = %q", got)
	}
}

// A profile's own binary and flags are used for its launch: the binary
// instead of Find, the flags after $BROJEV_CHROME_ARGS.
func TestEnsureUsesProfileBinaryAndArgs(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-browser")
	script := "#!/bin/sh\nfor a; do case \"$a\" in --user-data-dir=*) d=\"${a#--user-data-dir=}\";; esac; done\n" +
		"printf '%s\\n' \"$@\" > \"$d/args.txt\"\nprintf '%s\\n/devtools/browser/x\\n' \"$FAKE_PORT\" > \"$d/DevToolsActivePort\"\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_PORT", port)
	t.Setenv("BROJEV_CHROME", "/nonexistent/should-not-be-used")
	t.Setenv("BROJEV_CHROME_ARGS", "--lang=en --proxy-server=global:1")
	prof := filepath.Join(dir, "prof")
	ep, launched, err := Ensure(context.Background(), Options{Profile: prof, Headless: true, Binary: bin,
		Args: []string{"--proxy-server=http://127.0.0.1:8001", "--disable-quic"}})
	if err != nil || !launched || !strings.HasSuffix(ep, "/devtools/browser/x") {
		t.Fatalf("Ensure = %q, %v, %v", ep, launched, err)
	}
	b, err := os.ReadFile(filepath.Join(prof, "args.txt"))
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(string(b)), "\n")
	idx := func(s string) int {
		for i, a := range args {
			if a == s {
				return i
			}
		}
		return -1
	}
	global, own := idx("--proxy-server=global:1"), idx("--proxy-server=http://127.0.0.1:8001")
	if global < 0 || own < 0 || own < global || idx("--disable-quic") < 0 || idx("--lang=en") < 0 {
		t.Errorf("args = %q", args)
	}
	if args[len(args)-1] != "about:blank" {
		t.Errorf("about:blank must stay last: %q", args)
	}
}
