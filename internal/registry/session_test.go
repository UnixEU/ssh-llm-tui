package registry

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
	"github.com/UnixEU/ssh-llm-tui/internal/config"
	"github.com/UnixEU/ssh-llm-tui/internal/netguard"
)

// openAIFake answers like an OpenAI-style server and records whether any
// request carried credentials.
type openAIFake struct {
	mu      sync.Mutex
	auth    []string
	listErr bool
}

func (f *openAIFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	failing := f.listErr
	f.mu.Unlock()
	switch r.URL.Path {
	case "/v1/models":
		if failing {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"m1"},{"id":"m2"}]}`))
	default:
		http.NotFound(w, r)
	}
}

func keysEnv(t *testing.T, extra map[string]string) map[string]string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"AUTH_MODE": "keys", "AUTHORIZED_KEYS_PATH": path}
	for k, v := range extra {
		env[k] = v
	}
	return env
}

const twoBackends = `
backends:
  - {name: managed, type: dmr, url: 'http://a.example:1', manage_lifecycle: true, default: true}
  - {name: shared, type: dmr, url: 'http://b.example:1', manage_lifecycle: false}
`

func countingRegistry(t *testing.T, cfg config.Config, guard func(netguard.Policy) netguard.Policy) (*Registry, map[string]*counting) {
	t.Helper()
	made := map[string]*counting{}
	r, err := New(context.Background(), cfg, Options{
		Guard: guard,
		Factories: map[string]Factory{
			"dmr": func(b config.Backend, _ config.Config) (backend.Backend, error) {
				c := &counting{caps: backend.CapChat | backend.CapListModels | backend.CapUnload}
				made[b.Name] = c
				return c, nil
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return r, made
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSessionBindMovesTheSessionCount(t *testing.T) {
	r, made := countingRegistry(t, load(t, twoBackends, nil), nil)
	managed, _ := r.Get("managed")
	shared, _ := r.Get("shared")

	s := r.NewSession()
	if s.Current() != managed || managed.Tracker.Count() != 1 {
		t.Fatalf("start: current %s count %d", s.Current().Name, managed.Tracker.Count())
	}
	if err := s.Bind(shared); err != nil {
		t.Fatal(err)
	}
	if managed.Tracker.Count() != 0 || shared.Tracker.Count() != 1 {
		t.Fatalf("after bind: %d %d", managed.Tracker.Count(), shared.Tracker.Count())
	}
	// The last session left a backend that may unload: it unloads.
	waitFor(t, func() bool { return made["managed"].unloads.Load() == 1 })

	if err := s.Bind(managed); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s.Close()
	if managed.Tracker.Count() != 0 || shared.Tracker.Count() != 0 {
		t.Fatalf("after close: %d %d", managed.Tracker.Count(), shared.Tracker.Count())
	}
	time.Sleep(50 * time.Millisecond)
	// shared has manage_lifecycle false: never unloaded.
	if made["shared"].unloads.Load() != 0 {
		t.Fatalf("shared unloaded %d times", made["shared"].unloads.Load())
	}
	if err := s.Bind(shared); err == nil {
		t.Fatal("bind after close accepted")
	}
}

func TestSessionBindKeepsOtherSessionsLoaded(t *testing.T) {
	r, made := countingRegistry(t, load(t, twoBackends, nil), nil)
	shared, _ := r.Get("shared")
	a, b := r.NewSession(), r.NewSession()
	if err := a.Bind(shared); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if made["managed"].unloads.Load() != 0 {
		t.Fatal("unloaded while another session is still on the backend")
	}
	a.Close()
	b.Close()
}

func TestCustomURLsOffByDefault(t *testing.T) {
	r, _ := countingRegistry(t, load(t, twoBackends, nil), nil)
	s := r.NewSession()
	defer s.Close()
	if s.CustomOn() {
		t.Fatal("custom URLs on by default")
	}
	if _, err := s.AddCustom(context.Background(), "https://llm.example.com", ""); !errors.Is(err, ErrCustomOff) {
		t.Fatalf("error %v", err)
	}
}

func TestCustomURLAllowlistAddsAKeylessBackend(t *testing.T) {
	fake := &openAIFake{}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	cfg := load(t, twoBackends+"backend_policy:\n  custom_urls: allowlist\n  allow_hosts: ['127.0.0.1']\n", nil)
	r, _ := countingRegistry(t, cfg, nil)
	s := r.NewSession()
	defer s.Close()

	e, err := s.AddCustom(context.Background(), srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if !e.Custom || e.Kind != "openai" || e.URL != srv.URL+"/v1" || e.ManageLifecycle {
		t.Fatalf("entry %+v", e)
	}
	h := e.Health()
	if h.State != HealthOK || h.Models != 2 {
		t.Fatalf("health %+v", h)
	}
	if backend.Has(e.Backend, backend.CapUnload) || backend.Has(e.Backend, backend.CapLocalResources) {
		t.Fatalf("custom caps %v", e.Backend.Caps())
	}
	for _, a := range fake.auth {
		if a != "" {
			t.Fatalf("custom URL sent credentials %q", a)
		}
	}
	if got := s.Entries(); len(got) != 3 || got[2] != e {
		t.Fatalf("entries %d", len(got))
	}
	if err := s.Bind(e); err != nil {
		t.Fatal(err)
	}
	if e.Tracker.Count() != 1 {
		t.Fatalf("count %d", e.Tracker.Count())
	}

	// Another session cannot bind to it.
	other := r.NewSession()
	defer other.Close()
	if err := other.Bind(e); err == nil {
		t.Fatal("custom URL shared across sessions")
	}

	// Removing the bound entry moves the session back to the default.
	if err := s.RemoveCustom(e); err != nil {
		t.Fatal(err)
	}
	if s.Current() != r.Default() || e.Tracker.Count() != 0 {
		t.Fatalf("after remove: %s %d", s.Current().Name, e.Tracker.Count())
	}
	if def, _ := r.Get("managed"); s.RemoveCustom(def) == nil {
		t.Fatal("admin backend removed")
	}
}

func TestCustomURLExplicitType(t *testing.T) {
	srv := httptest.NewServer(&openAIFake{})
	defer srv.Close()
	cfg := load(t, twoBackends+"backend_policy:\n  custom_urls: allowlist\n  allow_hosts: ['127.0.0.1']\n", nil)
	r, _ := countingRegistry(t, cfg, nil)
	s := r.NewSession()
	defer s.Close()
	e, err := s.AddCustom(context.Background(), srv.URL+"/v1", "openai")
	if err != nil {
		t.Fatal(err)
	}
	if e.Kind != "openai" {
		t.Fatalf("kind %q", e.Kind)
	}
	if _, err := s.AddCustom(context.Background(), srv.URL, "ollama"); err == nil {
		t.Fatal("unknown type accepted")
	}
	e2, err := s.ReplaceCustom(context.Background(), e, srv.URL, "auto")
	if err != nil || e2.Name != e.Name {
		t.Fatalf("replace %v %v", e2, err)
	}
}

func TestCustomURLAnyModeRefusesInternalAndMetadata(t *testing.T) {
	srv := httptest.NewServer(&openAIFake{})
	defer srv.Close()
	cfg := load(t, twoBackends+"backend_policy:\n  custom_urls: any\n", keysEnv(t, nil))
	r, _ := countingRegistry(t, cfg, nil)
	s := r.NewSession()
	defer s.Close()
	for _, raw := range []string{srv.URL, "http://169.254.169.254/latest/meta-data", "http://[fe80::1]:8080", "http://10.0.0.8:8080"} {
		if _, err := s.AddCustom(context.Background(), raw, ""); !errors.Is(err, netguard.ErrBlocked) {
			t.Fatalf("%s: error %v", raw, err)
		}
	}
	if len(s.Entries()) != 2 {
		t.Fatal("a refused URL was added")
	}
}

// TestCustomURLCheckedAtDialTime: the name passes the URL check, but it
// resolves to the metadata address, which the dialer refuses.
func TestCustomURLCheckedAtDialTime(t *testing.T) {
	cfg := load(t, twoBackends+"backend_policy:\n  custom_urls: any\n", keysEnv(t, nil))
	var dialed bool
	r, _ := countingRegistry(t, cfg, func(p netguard.Policy) netguard.Policy {
		p.Resolve = func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
		}
		p.Dial = func(context.Context, string, string) (net.Conn, error) {
			dialed = true
			return nil, errors.New("must not dial")
		}
		return p
	})
	s := r.NewSession()
	defer s.Close()
	_, err := s.AddCustom(context.Background(), "http://rebind.example.com:8080", "")
	if !errors.Is(err, netguard.ErrBlocked) || !strings.Contains(err.Error(), "169.254.169.254") || dialed {
		t.Fatalf("error %v dialed %v", err, dialed)
	}
}

func TestCustomURLRedirectToAnotherHostIsRefused(t *testing.T) {
	target := httptest.NewServer(&openAIFake{})
	defer target.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
	}))
	defer redir.Close()
	cfg := load(t, twoBackends+"backend_policy:\n  custom_urls: allowlist\n  allow_hosts: ['127.0.0.1']\n", nil)
	r, _ := countingRegistry(t, cfg, nil)
	s := r.NewSession()
	defer s.Close()
	if _, err := s.AddCustom(context.Background(), redir.URL+"/v1", "openai"); err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("error %v", err)
	}
}

func TestCustomURLLimitPerSession(t *testing.T) {
	srv := httptest.NewServer(&openAIFake{})
	defer srv.Close()
	cfg := load(t, twoBackends+"backend_policy:\n  custom_urls: allowlist\n  allow_hosts: ['127.0.0.1']\n", nil)
	r, _ := countingRegistry(t, cfg, nil)
	s := r.NewSession()
	defer s.Close()
	for i := 0; i < MaxCustom; i++ {
		if _, err := s.AddCustom(context.Background(), srv.URL+"/v1", "openai"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AddCustom(context.Background(), srv.URL+"/v1", "openai"); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("error %v", err)
	}
}

func TestHealthProbeCachesAndObserveTurnsRed(t *testing.T) {
	fake := &openAIFake{}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	cfg := load(t, "backends:\n  - {name: hosted, type: openai, url: '"+srv.URL+"/v1'}\n", nil)
	r := build(t, cfg)
	e := r.Default()
	if h := e.Health(); h.State != HealthUnknown || h.Models != -1 {
		t.Fatalf("initial %+v", h)
	}
	if h := e.Probe(context.Background(), false); h.State != HealthOK || h.Models != 2 || h.Detail != "openai" {
		t.Fatalf("probe %+v", h)
	}
	n := len(fake.auth)
	e.Probe(context.Background(), false)
	if len(fake.auth) != n {
		t.Fatal("a fresh result was not reused")
	}
	e.Observe(errors.New("chat failed: connection reset"), -1)
	if h := e.Health(); h.State != HealthDown || h.Models != 2 {
		t.Fatalf("after failure %+v", h)
	}
	e.Observe(context.Canceled, -1)
	if e.Health().State != HealthDown {
		t.Fatal("a cancelled call changed the dot")
	}
	fake.mu.Lock()
	fake.listErr = true
	fake.mu.Unlock()
	e.Observe(nil, -1)
	if h := e.Probe(context.Background(), true); h.State != HealthDown || h.Err != "HTTP 503 from /models" {
		t.Fatalf("forced probe %+v", h)
	}
}

func TestAutoAdminBackendFindsItsKind(t *testing.T) {
	srv := httptest.NewServer(&openAIFake{})
	defer srv.Close()
	cfg := load(t, "backends:\n  - {name: found, type: auto, url: '"+srv.URL+"', context_window: 8192}\n", nil)
	r := build(t, cfg)
	e := r.Default()
	if e.Type() != "auto" || e.ManageLifecycle {
		t.Fatalf("before: %s %v", e.Type(), e.ManageLifecycle)
	}
	models, err := e.Backend.ListModels(context.Background())
	if err != nil || len(models) != 2 {
		t.Fatalf("list %v %v", models, err)
	}
	if e.Type() != "openai" || e.Describe() != "OpenAI-compatible" {
		t.Fatalf("after: %s %q", e.Type(), e.Describe())
	}
}
