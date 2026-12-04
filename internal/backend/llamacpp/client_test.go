package llamacpp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
	"github.com/UnixEU/ssh-llm-tui/internal/backend/httpx"
	"github.com/UnixEU/ssh-llm-tui/internal/secret"
)

var ctx = context.Background()

func TestImplementsTheOptionalInterfaces(t *testing.T) {
	var c any = &Client{}
	if _, ok := c.(backend.Loader); !ok {
		t.Fatal("Loader")
	}
	if _, ok := c.(backend.Unloader); !ok {
		t.Fatal("Unloader")
	}
	if _, ok := c.(backend.ContextReader); !ok {
		t.Fatal("ContextReader")
	}
	if _, ok := c.(backend.RunnerLister); !ok {
		t.Fatal("RunnerLister")
	}
	if _, ok := c.(backend.Detecting); !ok {
		t.Fatal("Detecting")
	}
	if _, ok := c.(backend.Configurer); ok {
		t.Fatal("llama-server has no configure API")
	}
	if _, ok := c.(backend.Puller); ok {
		t.Fatal("pull is not offered")
	}
}

func TestDetectsRouterMode(t *testing.T) {
	f := newRouter(t)
	c := f.client(t, nil)
	if c.Kind() != "llamacpp" || c.Mode() != ModeUnknown {
		t.Fatalf("kind %s mode %s", c.Kind(), c.Mode())
	}
	if c.Caps() != backend.CapChat|backend.CapListModels|backend.CapLocalResources {
		t.Fatalf("caps before connect %v", c.Caps())
	}
	if _, err := c.ListModels(ctx); err != nil {
		t.Fatal(err)
	}
	want := backend.CapChat | backend.CapListModels | backend.CapLocalResources | backend.CapReadCtx |
		backend.CapLoad | backend.CapUnload | backend.CapRunning
	if c.Mode() != ModeRouter || c.Caps() != want || c.MaxCaps() != want {
		t.Fatalf("mode %s caps %v", c.Mode(), c.Caps())
	}
	if c.Caps().Has(backend.CapPull) || c.Caps().Has(backend.CapConfigure) {
		t.Fatal("no pull, no configure")
	}
	if got := c.Describe(); got != "llama.cpp router, build b12995-e86f02bcd" {
		t.Fatalf("describe %q", got)
	}
}

func TestDetectsSingleMode(t *testing.T) {
	f := newSingle(t)
	c := f.client(t, nil)
	models, err := c.ListModels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if c.Mode() != ModeSingle {
		t.Fatalf("mode %s", c.Mode())
	}
	if c.Caps() != backend.CapChat|backend.CapListModels|backend.CapLocalResources|backend.CapReadCtx {
		t.Fatalf("caps %v", c.Caps())
	}
	if len(models) != 1 {
		t.Fatalf("models %+v", models)
	}
	m := models[0]
	if m.ID != "models/tiny.gguf" || m.ContextWindow != 256 || m.Parameters != "292.8K" || m.Size != "1.1 MiB" ||
		m.Quantization != "(guessed) all F32" || !m.NoVision || m.State != "" {
		t.Fatalf("model %+v", m)
	}
	if c.DisplayName(m.ID) != "tiny.gguf" {
		t.Fatalf("display %q", c.DisplayName(m.ID))
	}
}

func TestOlderRouterWithoutRoleIsDetected(t *testing.T) {
	p := props{ModelPath: "none"}
	if !p.isRouter() {
		t.Fatal("placeholder props are a router")
	}
	p = props{ModelPath: "/m.gguf", TotalSlots: 1}
	p.DefaultGenSt.NCtx = 4096
	if p.isRouter() {
		t.Fatal("single")
	}
	if (props{Role: "router", ModelPath: "/x"}).isRouter() != true {
		t.Fatal("role wins")
	}
}

func TestRouterListShowsStateAndSkipsDownloads(t *testing.T) {
	f := newRouter(t)
	f.set("tiny-b", func(m *fakeModel) { m.status = "loaded" })
	f.set("broken", func(m *fakeModel) { m.failed, m.exitCode = true, 1 })
	f.set("org/repo:Q4_K_M", func(m *fakeModel) { m.status = "downloading" })
	f.set("gone", func(m *fakeModel) { m.status = "incomplete" })
	c := f.client(t, nil)
	models, err := c.ListModels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range models {
		ids = append(ids, m.ID)
	}
	if strings.Join(ids, ",") != "broken,tiny-a,tiny-b" {
		t.Fatalf("ids %v", ids)
	}
	if models[0].State != "failed to load" || models[1].State != "" || models[2].State != "loaded" {
		t.Fatalf("states %+v", models)
	}
	// The trained maximum, not the loaded size: a child may load less.
	if models[1].ContextWindow != 2048 || models[2].ContextWindow != 2048 {
		t.Fatalf("windows %+v", models)
	}
	// Modalities count only once the child has loaded.
	if models[1].NoVision || !models[2].NoVision {
		t.Fatalf("vision %+v", models)
	}
	if !strings.Contains(models[2].Summary(), "loaded") || !strings.Contains(models[2].Summary(), "Q8_0") {
		t.Fatalf("summary %q", models[2].Summary())
	}
}

func TestRouterWarmLoadsAndPolls(t *testing.T) {
	f := newRouter(t)
	c := f.client(t, nil)
	if _, err := c.ListModels(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Warm(ctx, "tiny-a"); err != nil {
		t.Fatal(err)
	}
	loads, _, _, _, _ := f.snapshot()
	if strings.Join(loads, ",") != "tiny-a" {
		t.Fatalf("loads %v", loads)
	}
	if got := c.ownedModels(); strings.Join(got, ",") != "tiny-a" {
		t.Fatalf("owned %v", got)
	}
	// A model already running is used as is and never becomes ours.
	f.set("tiny-b", func(m *fakeModel) { m.status = "loaded" })
	if err := c.Warm(ctx, "tiny-b"); err != nil {
		t.Fatal(err)
	}
	if got := c.ownedModels(); strings.Join(got, ",") != "tiny-a" {
		t.Fatalf("owned after a foreign model %v", got)
	}
}

func TestRouterWarmByAlias(t *testing.T) {
	f := newRouter(t)
	f.set("tiny-a", func(m *fakeModel) { m.aliases = []string{"tiny"} })
	c := f.client(t, nil)
	if _, err := c.ListModels(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Warm(ctx, "tiny"); err != nil {
		t.Fatal(err)
	}
	if n, err := c.UnloadAll(ctx); n != 1 || err != nil {
		t.Fatalf("unload by alias: %d %v", n, err)
	}
}

func TestRouterWarmFailureIsClassified(t *testing.T) {
	f := newRouter(t)
	c := f.client(t, nil)
	if _, err := c.ListModels(ctx); err != nil {
		t.Fatal(err)
	}
	err := c.Warm(ctx, "broken")
	r := backend.Diagnose(err)
	if r.Cause != backend.CauseLoadFailed || r.Kind != "llamacpp" || !strings.Contains(err.Error(), "exit code 1") ||
		!strings.Contains(err.Error(), "server's log") {
		t.Fatalf("err %v report %+v", err, r)
	}
	if len(c.ownedModels()) != 0 {
		t.Fatal("a failed model is not owned")
	}
}

func TestRouterWarmUnknownModel(t *testing.T) {
	f := newRouter(t)
	c := f.client(t, nil)
	if _, err := c.ListModels(ctx); err != nil {
		t.Fatal(err)
	}
	err := c.Warm(ctx, "nope")
	if r := backend.Diagnose(err); r.Cause != backend.CauseModelNotFound || r.Kind != "llamacpp" {
		t.Fatalf("err %v report %+v", err, r)
	}
}

func TestRouterWarmTimesOut(t *testing.T) {
	f := newRouter(t)
	f.set("slow", func(m *fakeModel) {}) // stays loading
	c := f.client(t, func(o *Options) { o.WarmTimeout = 50 * time.Millisecond })
	if _, err := c.ListModels(ctx); err != nil {
		t.Fatal(err)
	}
	err := c.Warm(ctx, "slow")
	if r := backend.Diagnose(err); r.Cause != backend.CauseTimeout || !strings.Contains(err.Error(), "still loading") {
		t.Fatalf("err %v report %+v", err, r)
	}
}

func TestRouterModelUnloadedWhileLoading(t *testing.T) {
	f := newRouter(t)
	f.set("evicted", func(m *fakeModel) { m.loadsAs = "" })
	c := f.client(t, nil)
	if _, err := c.ListModels(ctx); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- c.Warm(ctx, "evicted") }()
	time.Sleep(20 * time.Millisecond)
	f.set("evicted", func(m *fakeModel) { m.status = "unloaded" })
	err := <-done
	if r := backend.Diagnose(err); r.Cause != backend.CauseLoadFailed || !strings.Contains(err.Error(), "before it finished loading") {
		t.Fatalf("err %v", err)
	}
}

func TestUnloadAllOnlyTouchesOwnIdleModels(t *testing.T) {
	f := newRouter(t)
	c := f.client(t, nil)
	if _, err := c.ListModels(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := c.UnloadAll(ctx); n != 0 || err != nil {
		t.Fatalf("nothing owned: %d %v", n, err)
	}
	if err := c.Warm(ctx, "tiny-a"); err != nil {
		t.Fatal(err)
	}
	f.set("tiny-b", func(m *fakeModel) { m.status = "loaded" }) // someone else's
	f.set("tiny-a", func(m *fakeModel) { m.busy = true })
	if n, err := c.UnloadAll(ctx); n != 0 || err != nil {
		t.Fatalf("busy model unloaded: %d %v", n, err)
	}
	f.set("tiny-a", func(m *fakeModel) { m.busy = false })
	n, err := c.UnloadAll(ctx)
	if n != 1 || err != nil {
		t.Fatalf("unload %d %v", n, err)
	}
	_, unloads, _, _, _ := f.snapshot()
	if strings.Join(unloads, ",") != "tiny-a" {
		t.Fatalf("unloads %v", unloads)
	}
	if len(c.ownedModels()) != 0 {
		t.Fatal("unloaded model still owned")
	}
	// A model this app loaded that the server dropped on its own is
	// forgotten without a call.
	if err := c.Warm(ctx, "tiny-a"); err != nil {
		t.Fatal(err)
	}
	f.set("tiny-a", func(m *fakeModel) { m.status = "unloaded" })
	if n, err := c.UnloadAll(ctx); n != 0 || err != nil || len(c.ownedModels()) != 0 {
		t.Fatalf("stale: %d %v %v", n, err, c.ownedModels())
	}
}

func TestRunningComesFromRouterStatus(t *testing.T) {
	f := newRouter(t)
	f.set("tiny-a", func(m *fakeModel) { m.status, m.busy = "loaded", true })
	f.set("tiny-b", func(m *fakeModel) { m.status, m.loadsAs = "loading", "" })
	c := f.client(t, nil)
	if _, err := c.ListModels(ctx); err != nil {
		t.Fatal(err)
	}
	rs, err := c.Running(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 2 || rs[0].Model != "tiny-a" || !rs[0].InUse || rs[0].Loading || rs[1].Model != "tiny-b" || !rs[1].Loading {
		t.Fatalf("runners %+v", rs)
	}
}

func TestConfigsReadsPerSlotContext(t *testing.T) {
	t.Run("router child", func(t *testing.T) {
		f := newRouter(t)
		f.set("tiny-a", func(m *fakeModel) { m.status = "loaded" })
		c := f.client(t, nil)
		if _, err := c.ListModels(ctx); err != nil {
			t.Fatal(err)
		}
		cfgs, err := c.Configs(ctx, "tiny-a")
		if err != nil || len(cfgs) != 1 || cfgs[0].ContextSize != 4096 || cfgs[0].Model != "tiny-a" {
			t.Fatalf("%+v %v", cfgs, err)
		}
		_, _, children, _, _ := f.snapshot()
		if len(children) != 1 || !strings.Contains(children[0], "autoload=false") {
			t.Fatalf("child query %v", children)
		}
	})
	t.Run("router model not loaded falls back", func(t *testing.T) {
		f := newRouter(t)
		c := f.client(t, func(o *Options) { o.ContextWindow = 8192 })
		if _, err := c.ListModels(ctx); err != nil {
			t.Fatal(err)
		}
		cfgs, err := c.Configs(ctx, "tiny-b")
		if err != nil || len(cfgs) != 1 || cfgs[0].ContextSize != 8192 {
			t.Fatalf("%+v %v", cfgs, err)
		}
		c2 := f.client(t, nil)
		if _, err := c2.ListModels(ctx); err != nil {
			t.Fatal(err)
		}
		cfgs, err = c2.Configs(ctx, "tiny-b")
		if len(cfgs) != 0 || backend.Diagnose(err).Cause != backend.CauseNotLoaded {
			t.Fatalf("%+v %v", cfgs, err)
		}
	})
	t.Run("single", func(t *testing.T) {
		f := newSingle(t)
		c := f.client(t, func(o *Options) { o.ContextWindow = 99999 })
		if _, err := c.ListModels(ctx); err != nil {
			t.Fatal(err)
		}
		cfgs, err := c.Configs(ctx, "models/tiny.gguf")
		if err != nil || len(cfgs) != 1 || cfgs[0].ContextSize != 256 {
			t.Fatalf("the server's own size wins: %+v %v", cfgs, err)
		}
	})
}

func TestSingleModeHasNothingToLoadOrUnload(t *testing.T) {
	f := newSingle(t)
	c := f.client(t, nil)
	if _, err := c.ListModels(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Warm(ctx, "models/tiny.gguf"); err != nil {
		t.Fatal(err)
	}
	if n, err := c.UnloadAll(ctx); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	if rs, err := c.Running(ctx); len(rs) != 0 || err != nil {
		t.Fatal(rs, err)
	}
	_, _, _, _, paths := f.snapshot()
	for _, p := range paths {
		if strings.HasPrefix(p, "/models/") {
			t.Fatalf("called %s on a single server", p)
		}
	}
}

func TestSingleServerStillLoading(t *testing.T) {
	f := newSingle(t)
	f.loading = true
	c := f.client(t, nil)
	_, err := c.ListModels(ctx)
	r := backend.Diagnose(err)
	if r.Cause != backend.CauseLoading || r.Kind != "llamacpp" || c.Mode() != ModeSingle {
		t.Fatalf("err %v report %+v mode %s", err, r, c.Mode())
	}
}

func collect(ch <-chan backend.StreamEvent) (text string, usage *backend.Usage, err error) {
	for ev := range ch {
		text += ev.Content
		if ev.Usage != nil {
			usage = ev.Usage
		}
		if ev.Err != nil {
			err = ev.Err
		}
	}
	return
}

func TestChatStreamWithUsage(t *testing.T) {
	f := newRouter(t)
	var got map[string]any
	f.chat = func(w http.ResponseWriter, body map[string]any) {
		got = body
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(chatSSE))
	}
	c := f.client(t, nil)
	text, usage, err := collect(c.ChatStream(ctx, "tiny-a", []backend.Message{{Role: "user", Content: "Once"}}))
	if err != nil || text != "There was" {
		t.Fatalf("text %q err %v", text, err)
	}
	if usage == nil || usage.PromptTokens != 44 || usage.CompletionTokens != 8 || usage.TokensPerSecond < 4000 {
		t.Fatalf("usage %+v", usage)
	}
	if got["model"] != "tiny-a" || got["stream"] != true || got["stream_options"] == nil {
		t.Fatalf("request %v", got)
	}
	_, _, _, _, paths := f.snapshot()
	if paths[len(paths)-1] != "/v1/chat/completions" {
		t.Fatalf("paths %v", paths)
	}
}

func TestChatStreamWithoutUsage(t *testing.T) {
	f := newSingle(t)
	f.chat = func(w http.ResponseWriter, body map[string]any) {
		if body["stream_options"] != nil {
			t.Errorf("usage asked with stream_usage off")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		var b strings.Builder
		for _, line := range strings.Split(chatSSE, "\n\n") {
			if !strings.Contains(line, `"usage"`) && strings.TrimSpace(line) != "" {
				b.WriteString(line + "\n\n")
			}
		}
		_, _ = w.Write([]byte(b.String()))
	}
	c := f.client(t, func(o *Options) { o.StreamUsage = httpx.UsageOff })
	text, usage, err := collect(c.ChatStream(ctx, "models/tiny.gguf", []backend.Message{{Role: "user", Content: "x"}}))
	if err != nil || text != "There was" || usage != nil {
		t.Fatalf("text %q usage %+v err %v", text, usage, err)
	}
}

func TestChatErrorsAreClassified(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		cause   backend.Cause
		summary string
	}{
		{"context", 400, `{"error":{"code":400,"message":"request (2041 tokens) exceeds the available context size (256 tokens), try increasing it","type":"exceed_context_size_error","n_prompt_tokens":2041,"n_ctx":256}}`,
			backend.CauseContext, "(2041 tokens) does not fit the server's context (256 tokens per slot)"},
		{"unknown model", 400, apiError(400, "invalid_request_error", "model 'nope' not found"), backend.CauseModelNotFound, "does not know this model"},
		{"not loaded", 400, apiError(400, "invalid_request_error", "model is not loaded"), backend.CauseNotLoaded, "not loaded"},
		{"failed load", 500, apiError(500, "server_error", "model name=broken failed to load"), backend.CauseLoadFailed, "could not load"},
		{"loading", 503, apiError(503, "unavailable_error", "Loading model"), backend.CauseLoading, "still loading"},
		{"no slot", 503, apiError(503, "unavailable_error", "no slot available"), backend.CauseNoSlot, "slot"},
		{"oom text", 500, apiError(500, "server_error", "llama_init_from_model: failed to allocate buffer for kv cache: cudaMalloc failed: out of memory"), backend.CauseOOM, "out of memory"},
		{"arch text", 500, apiError(500, "server_error", "llama_model_load: error loading model: unknown model architecture: 'newarch'"), backend.CauseUnsupportedArch, "newarch"},
		{"pre-tokenizer text", 500, apiError(500, "server_error", "llama_model_load: error loading model: unknown pre-tokenizer type: 'newtok'"), backend.CauseUnsupportedTokenizer, "newtok"},
		{"rate limit", 429, `{"error":{"message":"slow down"}}`, backend.CauseRateLimit, "rate limiting"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRouter(t)
			f.chat = func(w http.ResponseWriter, _ map[string]any) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}
			c := f.client(t, nil)
			_, _, err := collect(c.ChatStream(ctx, "tiny-a", []backend.Message{{Role: "user", Content: "x"}}))
			r := backend.Diagnose(err)
			if r.Cause != tc.cause || r.Kind != "llamacpp" || !strings.Contains(r.Summary, tc.summary) {
				t.Fatalf("err %v report %+v", err, r)
			}
			if tc.cause == backend.CauseContext && !backend.ContextError(err) {
				t.Fatal("ContextError must still see a context error")
			}
		})
	}
}

func TestKeyIsSentAndNeverShown(t *testing.T) {
	const key = "sk-llama-test-7f3a9c"
	f := newRouter(t)
	f.key = key
	c := f.client(t, nil)
	if _, err := c.ListModels(ctx); err != nil {
		t.Fatal(err)
	}
	_, _, _, auths, _ := f.snapshot()
	for _, a := range auths {
		if a != "Bearer "+key {
			t.Fatalf("auth header %q", a)
		}
	}
	if s := fmt.Sprintf("%v %+v %#v", c, c, c); strings.Contains(s, key) {
		t.Fatal("client prints the key")
	}
	// A wrong key: the server's 401 is an auth error and the key is not in it.
	bad := f.client(t, func(o *Options) { o.APIKey = secret.New("sk-wrong-key-123") })
	_, err := bad.ListModels(ctx)
	if r := backend.Diagnose(err); r.Cause != backend.CauseAuth || strings.Contains(err.Error(), "sk-wrong-key-123") {
		t.Fatalf("err %v report %+v", err, r)
	}
}

func TestKeyOverPlainHTTPIsRefused(t *testing.T) {
	_, err := New(Options{BaseURL: "http://llama.example:8080", APIKey: secret.New("sk-x")})
	if err == nil || strings.Contains(err.Error(), "sk-x") {
		t.Fatalf("err %v", err)
	}
	if _, err := New(Options{BaseURL: "http://llama.example:8080", APIKey: secret.New("sk-x"), AllowInsecureKey: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Options{BaseURL: "http://llama.example:8080"}); err != nil {
		t.Fatal("no key, no refusal:", err)
	}
}

func TestCrossHostRedirectIsRefused(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the other host was contacted: %s", r.URL.Path)
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(other.URL, "127.0.0.1", "localhost", 1)+r.URL.Path, http.StatusFound)
	}))
	defer srv.Close()
	c, err := New(Options{BaseURL: srv.URL, APIKey: secret.New("sk-redirect")})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.ListModels(ctx)
	var re *backend.RedirectError
	if !errors.As(err, &re) || backend.Diagnose(err).Cause != backend.CauseRedirect {
		t.Fatalf("err %v", err)
	}
}

func TestNotALlamaServer(t *testing.T) {
	t.Run("no /props", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		defer srv.Close()
		c, _ := New(Options{BaseURL: srv.URL})
		_, err := c.ListModels(ctx)
		r := backend.Diagnose(err)
		if r.Cause != backend.CauseEndpointNotFound || r.Kind != "llamacpp" || !strings.Contains(r.Summary, "llama-server") {
			t.Fatalf("err %v report %+v", err, r)
		}
	})
	t.Run("html", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("<html>login</html>"))
		}))
		defer srv.Close()
		c, _ := New(Options{BaseURL: srv.URL})
		_, err := c.ListModels(ctx)
		if r := backend.Diagnose(err); r.Cause != backend.CauseEndpointNotFound || strings.Contains(err.Error(), "login") {
			t.Fatalf("err %v report %+v", err, r)
		}
	})
	t.Run("unreachable", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		u := srv.URL
		srv.Close()
		c, _ := New(Options{BaseURL: u})
		_, err := c.ListModels(ctx)
		if r := backend.Diagnose(err); r.Cause != backend.CauseConnection || r.Kind != "llamacpp" {
			t.Fatalf("err %v report %+v", err, r)
		}
	})
}

func TestBaseURLForms(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if strings.HasSuffix(r.URL.Path, "/props") {
			_, _ = w.Write([]byte(singleProps))
			return
		}
		_, _ = w.Write([]byte(singleModels))
	}))
	defer srv.Close()
	for _, tc := range []struct{ base, want string }{
		{srv.URL, "/props"},
		{srv.URL + "/", "/props"},
		{srv.URL + "/v1", "/props"},
		{srv.URL + "/v1/", "/props"},
		{srv.URL + "/llama", "/llama/props"},
	} {
		paths = nil
		c, err := New(Options{BaseURL: tc.base})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.ListModels(ctx); err != nil {
			t.Fatal(err)
		}
		if paths[0] != tc.want {
			t.Fatalf("%s: %v", tc.base, paths)
		}
	}
}

func TestDisplayNameAndSameModel(t *testing.T) {
	c := &Client{}
	for in, want := range map[string]string{
		"tiny-a":                       "tiny-a",
		" org/repo:Q4_K_M ":            "org/repo:Q4_K_M",
		"/models/Qwen3-8B-Q4_K_M.gguf": "Qwen3-8B-Q4_K_M.gguf",
		`C:\models\x.GGUF`:             "x.GGUF",
	} {
		if got := c.DisplayName(in); got != want {
			t.Fatalf("%q: %q", in, got)
		}
	}
	if !c.SameModel("a ", "a") || c.SameModel("A", "a") {
		t.Fatal("SameModel")
	}
}

func TestFormatHelpers(t *testing.T) {
	if formatCount(7.6e9) != "7.6B" || formatCount(0) != "" || formatCount(500) != "500" || formatCount(3e6) != "3M" {
		t.Fatal("count")
	}
	if formatBytes(4.9*1024*1024*1024) != "4.9 GiB" || formatBytes(0) != "" || formatBytes(10) != "10 B" {
		t.Fatal("bytes")
	}
}
