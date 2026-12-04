package detect

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/UnixEU/ssh-llm-tui/internal/secret"
)

const testKey = "sk-probe-0123456789"

// fake answers like one kind of server and records the paths asked for.
type fake struct {
	mu     sync.Mutex
	routes map[string]string // path -> JSON body; missing is 404
	paths  []string
	auth   []string
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.paths = append(f.paths, r.URL.Path)
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	f.mu.Unlock()
	body, ok := f.routes[r.URL.Path]
	if !ok {
		http.Error(w, `{"error":{"message":"File Not Found"}}`, http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body))
}

func serve(t *testing.T, routes map[string]string) (*httptest.Server, *fake) {
	t.Helper()
	f := &fake{routes: routes}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return srv, f
}

var (
	dmrRoutes = map[string]string{
		"/engines/v1/models": `{"object":"list","data":[{"id":"ai/smollm2"},{"id":"ai/gemma3"}]}`,
		"/engines/ps":        `[]`,
		"/v1/models":         `{"object":"list","data":[{"id":"ai/smollm2"},{"id":"ai/gemma3"}]}`,
	}
	routerRoutes = map[string]string{
		"/props":     `{"role":"router","build_info":"b9999-abc","model_path":"none","total_slots":0,"default_generation_settings":{"n_ctx":0}}`,
		"/models":    `{"object":"list","data":[{"id":"qwen","status":{"value":"unloaded"}},{"id":"llama","status":{"value":"loaded"}}]}`,
		"/v1/models": `{"object":"list","data":[{"id":"qwen"},{"id":"llama"}]}`,
	}
	singleRoutes = map[string]string{
		"/props":     `{"build_info":"b9999-abc","model_path":"/models/one.gguf","total_slots":1,"default_generation_settings":{"n_ctx":8192}}`,
		"/models":    `{"object":"list","data":[{"id":"one.gguf"}]}`,
		"/v1/models": `{"object":"list","data":[{"id":"one.gguf"}]}`,
	}
	openaiRoutes = map[string]string{
		"/v1/models": `{"object":"list","data":[{"id":"gpt-x"},{"id":"gpt-y"},{"id":"gpt-z"}]}`,
	}
)

func TestProbeFindsEachKind(t *testing.T) {
	for _, tc := range []struct {
		name   string
		routes map[string]string
		suffix string
		kind   string
		url    string // expected path after the origin
		detail string
		models int
	}{
		{"dmr", dmrRoutes, "", KindDMR, "", "Docker Model Runner", 2},
		{"dmr with a path", dmrRoutes, "/engines/v1", KindDMR, "", "Docker Model Runner", 2},
		{"llama router", routerRoutes, "", KindLlamaCpp, "", "llama.cpp router, build b9999-abc", 2},
		{"llama single via /v1", singleRoutes, "/v1", KindLlamaCpp, "", "llama.cpp single model, build b9999-abc", 1},
		{"openai origin", openaiRoutes, "", KindOpenAI, "/v1", "OpenAI-compatible", 3},
		{"openai /v1", openaiRoutes, "/v1", KindOpenAI, "/v1", "OpenAI-compatible", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := serve(t, tc.routes)
			r, err := Probe(context.Background(), Options{URL: srv.URL + tc.suffix})
			if err != nil {
				t.Fatal(err)
			}
			if r.Kind != tc.kind || r.URL != srv.URL+tc.url || r.Detail != tc.detail || r.Models != tc.models {
				t.Fatalf("result %+v", r)
			}
		})
	}
}

func TestProbeWithAKeySkipsDMRAndSendsTheKey(t *testing.T) {
	srv, f := serve(t, openaiRoutes)
	r, err := Probe(context.Background(), Options{URL: srv.URL, APIKey: secret.New(testKey)})
	if err != nil {
		t.Fatal(err)
	}
	if r.Kind != KindOpenAI {
		t.Fatalf("kind %q", r.Kind)
	}
	for i, p := range f.paths {
		if strings.HasPrefix(p, "/engines") {
			t.Fatalf("dmr route probed with a key: %v", f.paths)
		}
		if f.auth[i] != "Bearer "+testKey {
			t.Fatalf("auth %q on %s", f.auth[i], p)
		}
	}
}

func TestProbeFailureShowsStatusAndOneRedactedLine(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "denied for "+testKey+"\nsecond line", http.StatusForbidden)
	}))
	defer srv.Close()
	_, err := Probe(context.Background(), Options{URL: srv.URL, APIKey: secret.New(testKey)})
	var pe *Error
	if !errors.As(err, &pe) {
		t.Fatalf("error %T %v", err, err)
	}
	msg := err.Error()
	if pe.Status != http.StatusForbidden || !strings.Contains(msg, "HTTP 403") || strings.Contains(msg, testKey) || strings.Contains(msg, "second line") {
		t.Fatalf("error %q", msg)
	}
}

func TestProbeUnknownServer(t *testing.T) {
	srv, _ := serve(t, map[string]string{"/v1/models": `{"hello":"world"}`})
	_, err := Probe(context.Background(), Options{URL: srv.URL})
	if err == nil || !strings.Contains(err.Error(), "not an OpenAI-style list") {
		t.Fatalf("error %v", err)
	}
}

func TestProbeUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	u := srv.URL
	srv.Close()
	_, err := Probe(context.Background(), Options{URL: u})
	if err == nil || !strings.Contains(err.Error(), "no model server answered") {
		t.Fatalf("error %v", err)
	}
}

func TestProbeRejectsBadURLs(t *testing.T) {
	for _, raw := range []string{"ftp://a.example", "http://user:pw@a.example", "http://a.example/?q=1", "not a url"} {
		if _, err := Probe(context.Background(), Options{URL: raw}); err == nil {
			t.Fatalf("%q accepted", raw)
		}
	}
}
