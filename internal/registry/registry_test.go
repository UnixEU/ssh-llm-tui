package registry

import (
	"context"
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
	"github.com/UnixEU/ssh-llm-tui/internal/backend/dmr"
	"github.com/UnixEU/ssh-llm-tui/internal/config"
	"github.com/UnixEU/ssh-llm-tui/internal/hub"
	"github.com/UnixEU/ssh-llm-tui/internal/secret"
)

func load(t *testing.T, body string, env map[string]string) config.Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.LoadOptions{Path: path, RequireFile: true, Getenv: func(k string) string { return env[k] }})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func build(t *testing.T, cfg config.Config) *Registry {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r, err := New(ctx, cfg, Options{Hub: hub.New(hub.Options{})})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestLegacyConfigBuildsTheDefaultBackendWithEveryCapability(t *testing.T) {
	cfg, err := config.Load(config.LoadOptions{Getenv: func(string) string { return "" }})
	if err != nil {
		t.Fatal(err)
	}
	r := build(t, cfg)
	if r.Len() != 1 || r.Default().Name != "default" || r.Default().Kind != "dmr" {
		t.Fatalf("entries %d default %+v", r.Len(), r.Default())
	}
	e := r.Default()
	if got := e.Backend.Caps(); got != dmr.Caps {
		t.Fatalf("caps %v, want every dmr capability %v", got, dmr.Caps)
	}
	if !e.ManageLifecycle || !e.LocalResources {
		t.Fatalf("flags %v %v", e.ManageLifecycle, e.LocalResources)
	}
	if e.Gate == nil || e.Tracker == nil || e.Resolver == nil || e.Learned == nil || e.Pulls == nil || e.Hub == nil {
		t.Fatalf("state missing: %+v", e)
	}
	if e.URL != "http://host.docker.internal:12434" {
		t.Fatalf("url %q", e.URL)
	}
	if _, ok := backend.UnloaderOf(e.Backend); !ok {
		t.Fatal("legacy backend lost unload")
	}
}

func TestLookupByName(t *testing.T) {
	r := build(t, load(t, `
backends:
  - {name: Alpha, type: dmr, url: 'http://a.example:1'}
  - {name: beta, type: dmr, url: 'http://b.example:1', default: true}
`, nil))
	if r.Default().Name != "beta" || r.Len() != 2 {
		t.Fatalf("default %q len %d", r.Default().Name, r.Len())
	}
	if e, ok := r.Get(" alpha "); !ok || e.Name != "Alpha" {
		t.Fatalf("Get alpha: %v %v", e, ok)
	}
	if _, ok := r.Get("gamma"); ok {
		t.Fatal("unknown name found")
	}
	if all := r.All(); len(all) != 2 || all[0].Name != "Alpha" || all[1].Name != "beta" {
		t.Fatalf("order %v", all)
	}
}

func TestEveryBackendOwnsItsState(t *testing.T) {
	r := build(t, load(t, `
backends:
  - {name: a, type: dmr, url: 'http://a.example:1', local_resources: true, default: true}
  - {name: b, type: dmr, url: 'http://b.example:1', local_resources: true}
`, nil))
	a, _ := r.Get("a")
	b, _ := r.Get("b")
	if a.Gate == b.Gate || a.Tracker == b.Tracker || a.Resolver == b.Resolver || a.Learned == b.Learned || a.Pulls == b.Pulls || a.Backend == b.Backend {
		t.Fatal("two backends share session state")
	}
	a.Tracker.Enter()
	if a.Tracker.Count() != 1 || b.Tracker.Count() != 0 {
		t.Fatalf("counts %d %d", a.Tracker.Count(), b.Tracker.Count())
	}
}

func TestUsageFilePerBackend(t *testing.T) {
	for _, tc := range []struct {
		path, name string
		def        bool
		want       string
	}{
		{"", "x", false, ""},
		{"/data/fit/usage.json", "default", true, "/data/fit/usage.json"},
		{"/data/fit/usage.json", "other", false, "/data/fit/usage.other.json"},
		{"/data/usage", "other", false, "/data/usage.other"},
	} {
		if got := usagePath(tc.path, tc.name, tc.def); got != tc.want {
			t.Errorf("usagePath(%q,%q,%v) = %q, want %q", tc.path, tc.name, tc.def, got, tc.want)
		}
	}
}

// counting is a backend that counts unloads.
type counting struct {
	caps    backend.Caps
	unloads atomic.Int32
}

func (c *counting) Kind() string       { return "dmr" }
func (c *counting) Caps() backend.Caps { return c.caps }
func (c *counting) ListModels(context.Context) ([]backend.Model, error) {
	return nil, nil
}
func (c *counting) ChatStream(context.Context, string, []backend.Message) <-chan backend.StreamEvent {
	ch := make(chan backend.StreamEvent)
	close(ch)
	return ch
}
func (c *counting) DisplayName(id string) string { return id }
func (c *counting) SameModel(a, b string) bool   { return a == b }
func (c *counting) UnloadAll(context.Context) (int, error) {
	c.unloads.Add(1)
	return 1, nil
}

func TestManageLifecycleControlsUnload(t *testing.T) {
	cfg := load(t, `
backends:
  - {name: managed, type: dmr, url: 'http://a.example:1', manage_lifecycle: true, default: true}
  - {name: shared, type: dmr, url: 'http://b.example:1', manage_lifecycle: false}
`, nil)
	made := map[string]*counting{}
	ctx := context.Background()
	r, err := New(ctx, cfg, Options{Factories: map[string]Factory{
		"dmr": func(b config.Backend, _ config.Config) (backend.Backend, error) {
			c := &counting{caps: backend.CapChat | backend.CapListModels | backend.CapUnload}
			made[b.Name] = c
			return c, nil
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	managed, _ := r.Get("managed")
	shared, _ := r.Get("shared")
	if !managed.ManageLifecycle || shared.ManageLifecycle {
		t.Fatalf("flags %v %v", managed.ManageLifecycle, shared.ManageLifecycle)
	}
	if _, ok := backend.UnloaderOf(managed.Backend); !ok {
		t.Fatal("managed backend cannot unload")
	}
	if _, ok := backend.UnloaderOf(shared.Backend); ok {
		t.Fatal("unmanaged backend can unload")
	}
	for _, e := range []*Entry{managed, shared} {
		e.Tracker.Enter()
		if _, _, err := e.Tracker.UnloadIfSole(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if made["managed"].unloads.Load() != 1 || made["shared"].unloads.Load() != 0 {
		t.Fatalf("unloads managed=%d shared=%d", made["managed"].unloads.Load(), made["shared"].unloads.Load())
	}
}

func TestLocalResourcesAndPullsFollowConfig(t *testing.T) {
	cfg := load(t, `
backends:
  - {name: near, type: dmr, url: 'http://a.example:1', local_resources: true, default: true}
  - {name: far, type: dmr, url: 'http://b.example:1'}
`, nil)
	r := build(t, cfg)
	near, _ := r.Get("near")
	far, _ := r.Get("far")
	if !backend.Has(near.Backend, backend.CapLocalResources) || near.Learned == nil {
		t.Fatal("local backend lost its host figures")
	}
	if backend.Has(far.Backend, backend.CapLocalResources) || far.Learned != nil || far.LocalResources {
		t.Fatal("remote backend kept the host's figures")
	}
	// A remote dmr still configures, loads and pulls.
	for _, c := range []backend.Caps{backend.CapConfigure, backend.CapLoad, backend.CapPull} {
		if !backend.Has(far.Backend, c) {
			t.Fatalf("remote backend lost %v", c)
		}
	}

	cfg.Hub.Pull = "off"
	r = build(t, cfg)
	if e := r.Default(); e.Pulls != nil || e.Hub != nil || backend.Has(e.Backend, backend.CapPull) {
		t.Fatal("pulls are off but the backend still pulls")
	}
}

func TestBuildErrorsNeverCarryTheKey(t *testing.T) {
	const key = "sk-test-0123456789abcdef"
	cfg := load(t, "backends:\n  - {name: a, type: dmr, url: 'http://a.example:1'}\n", nil)
	cfg.Backends[0].APIKey = secret.New(key)
	_, err := New(context.Background(), cfg, Options{Factories: map[string]Factory{
		"dmr": func(config.Backend, config.Config) (backend.Backend, error) {
			return nil, errors.New("dial failed with Authorization: Bearer " + key)
		},
	}})
	if err == nil {
		t.Fatal("factory error was swallowed")
	}
	if strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), `backend "a"`) {
		t.Fatalf("error %q", err)
	}
}

func TestUnsupportedTypeIsRefused(t *testing.T) {
	cfg := load(t, "backends:\n  - {name: a, type: dmr, url: 'http://a.example:1'}\n", nil)
	cfg.Backends[0].Type = config.TypeLlamaCpp
	_, err := New(context.Background(), cfg, Options{})
	if err == nil || !strings.Contains(err.Error(), "not supported yet") {
		t.Fatalf("error %v", err)
	}
}

func TestShownURLDropsCredentials(t *testing.T) {
	cfg := load(t, "backends:\n  - {name: a, type: dmr, url: 'http://a.example:1'}\n", nil)
	cfg.Backends[0].URL = "http://user:pw0rd@a.example:1/?token=abc"
	r := build(t, cfg)
	if got := r.Default().URL; strings.Contains(got, "pw0rd") || strings.Contains(got, "abc") || got != "http://a.example:1/" {
		t.Fatalf("url %q", got)
	}
}

func TestOpenAIBackendIsChatAndListOnly(t *testing.T) {
	const key = "sk-test-0123456789abcdef"
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{"data":[{"id":"gpt-x"}]}`)
	}))
	defer srv.Close()
	cfg := load(t, `
backends:
  - {name: local, type: dmr, url: 'http://a.example:1', default: true}
  - {name: hosted, type: openai, url: '`+srv.URL+`/v1', api_key_env: HOSTED_KEY, context_window: 65536, stream_usage: off}
`, map[string]string{"HOSTED_KEY": key})
	r := build(t, cfg)
	e, ok := r.Get("hosted")
	if !ok {
		t.Fatal("no hosted backend")
	}
	if e.Kind != "openai" || e.Backend.Caps() != backend.CapChat|backend.CapListModels {
		t.Fatalf("kind %q caps %v", e.Kind, e.Backend.Caps())
	}
	if e.ManageLifecycle || e.LocalResources || e.Pulls != nil || e.Hub != nil || e.Learned != nil {
		t.Fatalf("entry %+v", e)
	}
	if e.Tracker == nil || e.Gate == nil {
		t.Fatal("no session state")
	}
	if e.Gate == r.Default().Gate || e.Tracker == r.Default().Tracker {
		t.Fatal("shares state with the dmr backend")
	}
	models, err := e.Backend.ListModels(context.Background())
	if err != nil || len(models) != 1 || models[0].ContextWindow != 65536 {
		t.Fatalf("models %+v err %v", models, err)
	}
	if gotAuth != "Bearer "+key {
		t.Fatalf("Authorization %q", gotAuth)
	}
	if strings.Contains(e.URL, key) || strings.Contains(fmt.Sprintf("%+v", e), key) {
		t.Fatal("the key is printable from the entry")
	}
	// Ending the last session on a backend that cannot unload only counts.
	e.Tracker.Enter()
	e.Tracker.Leave()
}

func TestOpenAIKeyOverPlainHTTPFailsStartup(t *testing.T) {
	cfg := load(t, "backends:\n  - {name: a, type: openai, url: 'https://a.example/v1', api_key_env: K}\n", map[string]string{"K": "k-0123456789"})
	cfg.Backends[0].URL = "http://remote.example/v1"
	_, err := New(context.Background(), cfg, Options{})
	if err == nil || !strings.Contains(err.Error(), "plain http") || strings.Contains(err.Error(), "k-0123456789") {
		t.Fatalf("error %v", err)
	}
}

func TestStreamUsageSettingReachesTheBackend(t *testing.T) {
	var raw []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		raw = append(raw, string(b))
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	for _, tc := range []struct {
		yaml string
		env  map[string]string
		want bool
	}{
		{"{name: a, type: openai, url: '" + srv.URL + "'}", nil, true},
		{"{name: a, type: openai, url: '" + srv.URL + "', stream_usage: off}", nil, false},
		{"{name: a, type: openai, url: '" + srv.URL + "'}", map[string]string{"CONTEXT_USAGE": "off"}, false},
		{"{name: a, type: openai, url: '" + srv.URL + "', stream_usage: on}", map[string]string{"CONTEXT_USAGE": "off"}, true},
	} {
		raw = nil
		r := build(t, load(t, "backends:\n  - "+tc.yaml+"\n", tc.env))
		for range r.Default().Backend.ChatStream(context.Background(), "m", nil) {
		}
		if len(raw) != 1 || strings.Contains(raw[0], "include_usage") != tc.want {
			t.Fatalf("%s %v: sent %v", tc.yaml, tc.env, raw)
		}
	}
}
