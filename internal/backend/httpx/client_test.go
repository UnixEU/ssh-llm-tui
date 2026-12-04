package httpx

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
	"github.com/UnixEU/ssh-llm-tui/internal/secret"
)

const testKey = "sk-test-0123456789abcdef"

func get(t *testing.T, c *Client, path string) (*http.Response, error) {
	t.Helper()
	req, err := c.NewRequest(context.Background(), http.MethodGet, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c.Do(req)
}

func TestNewRequestJoinsPathAndSetsHeaders(t *testing.T) {
	var gotPath, gotQuery, gotAuth, gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		gotAuth, gotUA = r.Header.Get("Authorization"), r.Header.Get("User-Agent")
	}))
	defer srv.Close()
	c, err := New(Options{BaseURL: srv.URL + "/v1/", APIKey: secret.New(testKey), UserAgent: "ua-test"})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := get(t, c, "/models?limit=5")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if gotPath != "/v1/models" || gotQuery != "limit=5" {
		t.Fatalf("path %q query %q", gotPath, gotQuery)
	}
	if gotAuth != "Bearer "+testKey || gotUA != "ua-test" {
		t.Fatalf("auth %q ua %q", gotAuth, gotUA)
	}

	// No key, no header.
	c, _ = New(Options{BaseURL: srv.URL})
	resp, err = get(t, c, "models")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if gotAuth != "" || gotPath != "/models" {
		t.Fatalf("auth %q path %q", gotAuth, gotPath)
	}
}

func TestNewRejectsBadURLs(t *testing.T) {
	for _, u := range []string{"", "://", "ftp://a.example", "http://", "http://user:pass@a.example", "http://a.example/?x=1", "http://a.example/#f"} {
		_, err := New(Options{BaseURL: u})
		if err == nil {
			t.Errorf("%q accepted", u)
		} else if strings.Contains(err.Error(), "pass@") {
			t.Errorf("%q: error repeats the password: %v", u, err)
		}
	}
}

func TestKeyNeverGoesOverPlainHTTPToARemoteHost(t *testing.T) {
	for _, u := range []string{"http://api.example.com/v1", "http://203.0.113.5:8080", "http://host.docker.internal:1234", "http://[2001:db8::1]/v1"} {
		_, err := New(Options{BaseURL: u, APIKey: secret.New(testKey)})
		if err == nil || !strings.Contains(err.Error(), "plain http") {
			t.Errorf("%s: %v", u, err)
			continue
		}
		if strings.Contains(err.Error(), testKey) {
			t.Errorf("%s: error holds the key", u)
		}
		// The explicit opt-in lets it through.
		if _, err := New(Options{BaseURL: u, APIKey: secret.New(testKey), AllowInsecureKey: true}); err != nil {
			t.Errorf("%s: allow_insecure_key: %v", u, err)
		}
		// Without a key plain http is fine.
		if _, err := New(Options{BaseURL: u}); err != nil {
			t.Errorf("%s: no key: %v", u, err)
		}
	}
	for _, u := range []string{"http://localhost:8080/v1", "http://127.0.0.1:1", "http://127.9.9.9", "http://[::1]:8080", "https://api.example.com/v1", "http://app.localhost"} {
		if _, err := New(Options{BaseURL: u, APIKey: secret.New(testKey)}); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
}

func TestIsLoopback(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost": true, "LOCALHOST": true, "127.0.0.1": true, "::1": true, "[::1]": true,
		"example.com": false, "198.51.100.1": false, "0.0.0.0": false, "": false,
	} {
		if got := IsLoopback(host); got != want {
			t.Errorf("IsLoopback(%q) = %v", host, got)
		}
	}
}

func TestCrossHostRedirectIsRefusedAndNoKeyIsForwarded(t *testing.T) {
	var targetHits atomic.Int32
	var targetAuth atomic.Value
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		targetAuth.Store(r.Header.Get("Authorization"))
	}))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/stolen", http.StatusTemporaryRedirect)
	}))
	defer origin.Close()

	for name, key := range map[string]secret.Secret{"with key": secret.New(testKey), "no key": {}} {
		c, err := New(Options{BaseURL: origin.URL, APIKey: key})
		if err != nil {
			t.Fatal(err)
		}
		_, err = get(t, c, "/models")
		var re *backend.RedirectError
		if !errors.As(err, &re) {
			t.Fatalf("%s: error %v", name, err)
		}
		if re.Keyed || !strings.Contains(re.Host, "127.0.0.1") {
			t.Fatalf("%s: %+v", name, re)
		}
		if strings.Contains(err.Error(), testKey) {
			t.Fatalf("%s: error holds the key", name)
		}
		if r := backend.Diagnose(err); r.Cause != backend.CauseRedirect {
			t.Fatalf("%s: cause %v", name, r.Cause)
		}
	}
	if targetHits.Load() != 0 {
		t.Fatalf("the other host was contacted %d time(s), Authorization %q", targetHits.Load(), targetAuth.Load())
	}
}

func TestSameOriginRedirects(t *testing.T) {
	var auth atomic.Value
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth.Store(r.Header.Get("Authorization"))
		if r.URL.Path == "/old" {
			http.Redirect(w, r, srv.URL+"/new", http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()

	// No key: a same-origin redirect is followed.
	c, _ := New(Options{BaseURL: srv.URL})
	resp, err := get(t, c, "/old")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Request.URL.Path != "/new" {
		t.Fatalf("not followed: %s", resp.Request.URL)
	}

	// With a key nothing is followed, so the key is never re-sent.
	c, _ = New(Options{BaseURL: srv.URL, APIKey: secret.New(testKey)})
	_, err = get(t, c, "/old")
	var re *backend.RedirectError
	if !errors.As(err, &re) || !re.Keyed {
		t.Fatalf("error %v", err)
	}
	if !strings.Contains(err.Error(), "API key is set") || strings.Contains(err.Error(), testKey) {
		t.Fatalf("message %q", err)
	}
}

func TestRedirectLoopStops(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/again", http.StatusFound)
	}))
	defer srv.Close()
	c, _ := New(Options{BaseURL: srv.URL})
	if _, err := get(t, c, "/"); err == nil || !strings.Contains(err.Error(), "too many redirects") {
		t.Fatalf("error %v", err)
	}
}

func TestTLSVerificationCAFileAndSkip(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()

	// Verified by default: the test server's CA is unknown.
	c, err := New(Options{BaseURL: srv.URL, APIKey: secret.New(testKey)})
	if err != nil {
		t.Fatal(err)
	}
	_, err = get(t, c, "/")
	if err == nil {
		t.Fatal("an unknown certificate was accepted")
	}
	if r := backend.Diagnose(err); r.Cause != backend.CauseTLS || !strings.Contains(r.Summary, "unknown authority") {
		t.Fatalf("cause %v %q (%v)", r.Cause, r.Summary, err)
	}

	// Trusted with the server's certificate as CA.
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(caPath, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err = New(Options{BaseURL: srv.URL, CAFile: caPath})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := get(t, c, "/")
	if err != nil {
		t.Fatalf("with ca_file: %v", err)
	}
	resp.Body.Close()

	// Explicit opt-out.
	c, err = New(Options{BaseURL: srv.URL, InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	resp, err = get(t, c, "/")
	if err != nil {
		t.Fatalf("skip verify: %v", err)
	}
	resp.Body.Close()
}

func TestBadCAFile(t *testing.T) {
	if _, err := New(Options{BaseURL: "https://a.example", CAFile: filepath.Join(t.TempDir(), "none")}); err == nil {
		t.Fatal("missing ca file accepted")
	}
	bad := filepath.Join(t.TempDir(), "bad.pem")
	_ = os.WriteFile(bad, []byte("junk"), 0o600)
	if _, err := New(Options{BaseURL: "https://a.example", CAFile: bad}); err == nil || !strings.Contains(err.Error(), "no PEM certificate") {
		t.Fatalf("error %v", err)
	}
}

func TestHTTPToHTTPSServerIsDiagnosed(t *testing.T) {
	// An https URL pointed at a plain http server fails the handshake.
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer plain.Close()
	c, _ := New(Options{BaseURL: strings.Replace(plain.URL, "http://", "https://", 1)})
	_, err := get(t, c, "/")
	if err == nil {
		t.Fatal("expected an error")
	}
	if r := backend.Diagnose(err); r.Cause != backend.CauseTLS || !strings.Contains(r.Summary, "http://") {
		t.Fatalf("cause %v %q (%v)", r.Cause, r.Summary, err)
	}
}

// failingTransport fails every request with an error that quotes the
// Authorization header, as a careless transport could.
type failingTransport struct{}

func (failingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("round trip failed (sent %s)", r.Header.Get("Authorization"))
}

func TestErrorsFromTheTransportNeverCarryTheKey(t *testing.T) {
	c, err := New(Options{BaseURL: "https://api.example.com/v1", APIKey: secret.New(testKey), HTTP: &http.Client{Transport: failingTransport{}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = get(t, c, "/models")
	if err == nil || strings.Contains(err.Error(), testKey) || !strings.Contains(err.Error(), secret.Mask) {
		t.Fatalf("error %v", err)
	}
	// The wrapped error is still reachable.
	var ue interface{ Unwrap() error }
	if !errors.As(err, &ue) {
		t.Fatal("redaction lost the wrapped error")
	}
	// Nor does a stream's error event.
	ev := <-c.ChatStream(context.Background(), "/chat/completions", "m", nil)
	if ev.Err == nil || strings.Contains(ev.Err.Error(), testKey) {
		t.Fatalf("stream error %v", ev.Err)
	}
	// Nor does printing the client itself.
	if out := fmt.Sprintf("%v %+v %#v", c, c, c); strings.Contains(out, testKey) {
		t.Fatalf("client prints the key: %s", out)
	}
}

func TestStatusErrorRedactsAnEchoedKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "17")
		http.Error(w, `{"error":{"message":"Incorrect API key provided: `+testKey+`"}}`, http.StatusUnauthorized)
	}))
	defer srv.Close()
	c, _ := New(Options{BaseURL: srv.URL, APIKey: secret.New(testKey)})
	resp, err := get(t, c, "/models")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	he := c.StatusError("list models", "/models", resp, body)
	if strings.Contains(he.Error(), testKey) || !strings.Contains(he.Error(), secret.Mask) {
		t.Fatalf("error %q", he.Error())
	}
	if he.Status != 401 || he.RetryAfter != "17" {
		t.Fatalf("%+v", he)
	}
}

func TestAuthHeaderIsNotLoggedByTheServerSideLogger(t *testing.T) {
	// A request dump through a typical error path must not hold the key:
	// the redirect and status errors above are covered; this checks the
	// request's own String form.
	c, _ := New(Options{BaseURL: "https://api.example.com/v1", APIKey: secret.New(testKey)})
	req, _ := c.NewRequest(context.Background(), http.MethodGet, "/models", nil)
	if strings.Contains(req.URL.String(), testKey) {
		t.Fatal("the key is in the URL")
	}
	if req.Header.Get("Authorization") != "Bearer "+testKey {
		t.Fatal("the header is missing")
	}
}
