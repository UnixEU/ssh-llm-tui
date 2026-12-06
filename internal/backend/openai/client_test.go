package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
	"github.com/UnixEU/ssh-llm-tui/internal/secret"
)

const testKey = "sk-test-0123456789abcdef"

var _ backend.Backend = (*Client)(nil)

func newClient(t *testing.T, base string, mod func(*Options)) *Client {
	t.Helper()
	opts := Options{BaseURL: base, APIKey: secret.New(testKey), RequestTimeout: 2 * time.Second}
	if mod != nil {
		mod(&opts)
	}
	c, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestKindCapsAndNaming(t *testing.T) {
	c := newClient(t, "https://api.example.com/v1", nil)
	if c.Kind() != "openai" {
		t.Fatalf("kind %q", c.Kind())
	}
	if got := c.Caps().String(); got != "chat,list" {
		t.Fatalf("caps %s", got)
	}
	for _, cp := range []backend.Caps{backend.CapLoad, backend.CapUnload, backend.CapConfigure, backend.CapReadCtx, backend.CapRunning, backend.CapPull, backend.CapLocalResources} {
		if c.Caps().Has(cp) {
			t.Fatalf("offers %v", cp)
		}
	}
	// No optional interface is implemented either.
	var be backend.Backend = c
	if _, ok := be.(backend.Loader); ok {
		t.Fatal("Loader")
	}
	if _, ok := be.(backend.Unloader); ok {
		t.Fatal("Unloader")
	}
	if _, ok := be.(backend.Configurer); ok {
		t.Fatal("Configurer")
	}
	if _, ok := be.(backend.Puller); ok {
		t.Fatal("Puller")
	}
	if c.DisplayName("  org/Model:Q4 ") != "org/Model:Q4" || !c.SameModel("a", " a") || c.SameModel("a", "A") {
		t.Fatal("naming")
	}
	if c.URL() != "https://api.example.com/v1" {
		t.Fatalf("url %q", c.URL())
	}
}

func TestListModels(t *testing.T) {
	var gotPath, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"zeta","owned_by":"org"},{"id":""},{"id":"alpha"}]}`)
	}))
	defer srv.Close()
	c := newClient(t, srv.URL+"/v1", func(o *Options) { o.ContextWindow = 32768 })
	models, err := c.ListModels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/models" || gotAuth != "Bearer "+testKey {
		t.Fatalf("path %q auth %q", gotPath, gotAuth)
	}
	if len(models) != 2 || models[0].ID != "alpha" || models[1].ID != "zeta" || models[1].OwnedBy != "org" {
		t.Fatalf("models %+v", models)
	}
	if models[0].ContextWindow != 32768 {
		t.Fatalf("context window %d", models[0].ContextWindow)
	}
}

func TestListModelsEmptyAndNoKey(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{"data":[]}`)
	}))
	defer srv.Close()
	c := newClient(t, srv.URL, func(o *Options) { o.APIKey = secret.Secret{} })
	models, err := c.ListModels(context.Background())
	if err != nil || models == nil || len(models) != 0 {
		t.Fatalf("models %#v err %v", models, err)
	}
	if gotAuth != "" {
		t.Fatalf("Authorization %q sent without a key", gotAuth)
	}
}

func TestListModelsErrorClasses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		cause  backend.Cause
		want   string
	}{
		{"unauthorized", 401, `{"error":{"message":"Incorrect API key provided: ` + testKey + `"}}`, backend.CauseAuth, "rejected the API key"},
		{"forbidden", 403, `{"error":{"message":"no access"}}`, backend.CauseAuth, "refused access"},
		{"wrong base", 404, `404 page not found`, backend.CauseEndpointNotFound, "no such address"},
		{"rate limit", 429, `{"error":{"message":"Rate limit reached"}}`, backend.CauseRateLimit, "rate limiting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, tc.body, tc.status)
			}))
			defer srv.Close()
			_, err := newClient(t, srv.URL, nil).ListModels(context.Background())
			if err == nil {
				t.Fatal("no error")
			}
			if strings.Contains(err.Error(), testKey) {
				t.Fatalf("error holds the key: %v", err)
			}
			r := backend.Diagnose(err)
			if r.Cause != tc.cause || !strings.Contains(r.Summary, tc.want) {
				t.Fatalf("cause %v summary %q", r.Cause, r.Summary)
			}
			for _, l := range r.KeyLines {
				if strings.Contains(l, testKey) {
					t.Fatalf("key line holds the key: %q", l)
				}
			}
		})
	}
}

func TestListModelsNotAModelList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "<html>login</html>")
	}))
	defer srv.Close()
	_, err := newClient(t, srv.URL, nil).ListModels(context.Background())
	if err == nil || !strings.Contains(err.Error(), "ending in /v1") {
		t.Fatalf("error %v", err)
	}
	if strings.Contains(err.Error(), "login") {
		t.Fatalf("error echoes the body: %v", err)
	}
}

func TestListModelsConnectionErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()
	_, err := newClient(t, url, nil).ListModels(context.Background())
	if r := backend.Diagnose(err); r.Cause != backend.CauseConnection {
		t.Fatalf("cause %v (%v)", r.Cause, err)
	}
}

func TestListModelsTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	c := newClient(t, srv.URL, func(o *Options) { o.RequestTimeout = 50 * time.Millisecond })
	_, err := c.ListModels(context.Background())
	if r := backend.Diagnose(err); r.Cause != backend.CauseTimeout {
		t.Fatalf("cause %v (%v)", r.Cause, err)
	}
}

func TestChatStream(t *testing.T) {
	var gotAuth, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hi\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":1}}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	c := newClient(t, srv.URL+"/v1", nil)
	var text string
	var usage *backend.Usage
	var done bool
	for ev := range c.ChatStream(context.Background(), "m", []backend.Message{{Role: "user", Content: "hi"}}) {
		if ev.Err != nil {
			t.Fatal(ev.Err)
		}
		text += ev.Content
		if ev.Usage != nil {
			usage = ev.Usage
		}
		done = done || ev.Done
	}
	if text != "Hi" || !done || usage == nil || usage.PromptTokens != 5 {
		t.Fatalf("text %q done %v usage %+v", text, done, usage)
	}
	if gotPath != "/v1/chat/completions" || gotAuth != "Bearer "+testKey {
		t.Fatalf("path %q auth %q", gotPath, gotAuth)
	}
}

func TestChatStreamModelNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"The model 'nope' does not exist"}}`, http.StatusNotFound)
	}))
	defer srv.Close()
	ev := <-newClient(t, srv.URL, nil).ChatStream(context.Background(), "nope", nil)
	if r := backend.Diagnose(ev.Err); r.Cause != backend.CauseModelNotFound {
		t.Fatalf("cause %v (%v)", r.Cause, ev.Err)
	}
}

func TestNewRefusesAKeyOverPlainHTTP(t *testing.T) {
	_, err := New(Options{BaseURL: "http://api.example.com/v1", APIKey: secret.New(testKey)})
	if err == nil || !strings.Contains(err.Error(), "plain http") || strings.Contains(err.Error(), testKey) {
		t.Fatalf("error %v", err)
	}
	if _, err := New(Options{BaseURL: "http://api.example.com/v1", APIKey: secret.New(testKey), AllowInsecureKey: true}); err != nil {
		t.Fatalf("allowed: %v", err)
	}
	if _, err := New(Options{BaseURL: "http://localhost:8080/v1", APIKey: secret.New(testKey)}); err != nil {
		t.Fatalf("loopback: %v", err)
	}
}

func TestRedirectToAnotherHostIsRefused(t *testing.T) {
	var hit bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/v1/models", http.StatusFound)
	}))
	defer srv.Close()
	_, err := newClient(t, srv.URL, nil).ListModels(context.Background())
	if r := backend.Diagnose(err); r.Cause != backend.CauseRedirect || hit {
		t.Fatalf("cause %v hit %v (%v)", r.Cause, hit, err)
	}
}

func TestLocalProviderFixtures(t *testing.T) {
	for _, tc := range []struct {
		name, id, first string
	}{
		{"vllm", "Qwen/Qwen3-0.6B", `{"choices":[{"delta":{"reasoning_content":"Thinking"}}]}`},
		{"ollama", "qwen3:0.6b", `{"choices":[{"delta":{"reasoning":"Thinking"}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/models":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"object": "list",
						"data":   []map[string]string{{"id": tc.id, "owned_by": tc.name}},
					})
				case "/v1/chat/completions":
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: "+tc.first+"\n\n")
					_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hello\"},\"finish_reason\":\"stop\"}]}\n\n")
					_, _ = io.WriteString(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\n")
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			ctx := context.Background()
			client := newClient(t, srv.URL+"/v1", nil)
			models, err := client.ListModels(ctx)
			if err != nil || len(models) != 1 || models[0].ID != tc.id {
				t.Fatalf("models=%+v err=%v", models, err)
			}
			var text, reasoning string
			var done bool
			var usage *backend.Usage
			for event := range client.ChatStream(ctx, models[0].ID, []backend.Message{{Role: "user", Content: "Hi"}}) {
				if event.Err != nil {
					t.Fatal(event.Err)
				}
				text += event.Content
				reasoning += event.Reasoning
				if event.Usage != nil {
					usage = event.Usage
				}
				done = done || event.Done
			}
			if !done || text != "Hello" || reasoning != "Thinking" || usage == nil || usage.PromptTokens != 3 {
				t.Fatalf("done=%v text=%q reasoning=%q usage=%+v", done, text, reasoning, usage)
			}
		})
	}
}
