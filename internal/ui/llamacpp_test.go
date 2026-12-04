package ui

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
	"github.com/UnixEU/ssh-llm-tui/internal/backend/llamacpp"
)

// routerServer is a llama-server in router mode with two text-only
// models, shaped like build b12995's replies.
type routerServer struct {
	mu     sync.Mutex
	status map[string]string
	calls  []string
}

func (s *routerServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, r.Method+" "+r.URL.Path)
	switch r.URL.Path {
	case "/props":
		name := r.URL.Query().Get("model")
		switch {
		case name == "":
			_, _ = io.WriteString(w, `{"role":"router","model_path":"none","default_generation_settings":{"params":null,"n_ctx":0},"build_info":"b12995"}`)
		case s.status[name] == "loaded":
			_, _ = fmt.Fprintf(w, `{"default_generation_settings":{"n_ctx":16384},"total_slots":2,"model_alias":%q,"modalities":{"vision":false}}`, name)
		default:
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":{"code":400,"message":"model is not loaded","type":"invalid_request_error"}}`)
		}
	case "/models", "/v1/models":
		var items []string
		for _, id := range []string{"qwen", "tiny"} {
			items = append(items, fmt.Sprintf(`{"id":%q,"object":"model","owned_by":"llamacpp","status":{"value":%q},"context_length":40960,"architecture":{"input_modalities":["text"]}}`, id, s.status[id]))
		}
		_, _ = io.WriteString(w, `{"data":[`+strings.Join(items, ",")+`],"object":"list"}`)
	case "/models/load":
		b, _ := io.ReadAll(r.Body)
		for id := range s.status {
			if strings.Contains(string(b), `"`+id+`"`) {
				s.status[id] = "loaded"
			}
		}
		_, _ = io.WriteString(w, `{"success":true}`)
	default:
		http.NotFound(w, r)
	}
}

func (s *routerServer) called(prefix string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func TestLlamaCppRouterFlow(t *testing.T) {
	srv := &routerServer{status: map[string]string{"qwen": "unloaded", "tiny": "unloaded"}}
	hs := httptest.NewServer(srv)
	defer hs.Close()
	c, err := llamacpp.New(llamacpp.Options{BaseURL: hs.URL, PollInterval: 1})
	if err != nil {
		t.Fatal(err)
	}
	m := testModel(t)
	// The registry narrows a shared server: no unload, not this host.
	m.backend = backend.Narrow(c, backend.CapUnload|backend.CapLocalResources)
	m.screen = screenModels

	msg, ok := runCmd(t, m.startFetch()).(modelsMsg)
	if !ok || msg.err != nil {
		t.Fatalf("list %+v", msg)
	}
	m.Update(msg)
	if len(m.models) != 2 || m.models[0].ContextWindow != 40960 {
		t.Fatalf("models %+v", m.models)
	}
	// Found in router mode: load, context and runners, never setup,
	// pull, unload or host figures.
	if !backend.Has(m.backend, backend.CapLoad|backend.CapReadCtx|backend.CapRunning) {
		t.Fatalf("caps %v", m.backend.Caps())
	}
	if m.configures() || m.fitOn() || m.localResources() || m.canUnload() || m.hubReady() {
		t.Fatal("router offers setup, fit, host figures, unload or pull")
	}

	_, cmd := m.selectModel()
	wm, ok := runCmd(t, cmd).(warmMsg)
	if !ok || wm.err != nil {
		t.Fatalf("warm %+v", wm)
	}
	if !srv.called("POST /models/load") {
		t.Fatal("selecting a model did not load it on the router")
	}
	m.Update(wm)
	if m.screen != screenChat || m.modelID != "qwen" {
		t.Fatalf("screen %v model %q", m.screen, m.modelID)
	}
	cs, ok := runCmd(t, m.fetchCtxSize("qwen")).(ctxSizeMsg)
	if !ok || cs.size != 16384 {
		t.Fatalf("ctx %+v", cs)
	}
	m.Update(cs)
	if n, src := m.ctxLimit(); n != 16384 || src != "configured on the backend" {
		t.Fatalf("limit %d %q", n, src)
	}
	// Before the load the router's modalities are a guess and images are
	// tried; once the child has loaded, the list says it takes none.
	if !m.imagesAllowed() {
		t.Fatal("images refused on a guess")
	}
	msg, _ = runCmd(t, m.startFetch()).(modelsMsg)
	m.Update(msg)
	m.screen, m.modelID = screenChat, "qwen"
	if !m.models[0].NoVision || m.imagesAllowed() {
		t.Fatal("images offered to a text-only model")
	}
	// ctrl+n goes back to the list without unloading anything.
	_, _ = m.changeModel()
	if m.screen != screenModels || srv.called("POST /models/unload") {
		t.Fatalf("screen %v", m.screen)
	}
}

func TestLlamaCppErrorsGetServerSideHints(t *testing.T) {
	he := &backend.HTTPError{Op: "chat", Path: "/v1/chat/completions", Status: 400,
		Body: `{"error":{"code":400,"message":"request (9000 tokens) exceeds the available context size (8192 tokens), try increasing it","type":"exceed_context_size_error","n_prompt_tokens":9000,"n_ctx":8192}}`}
	cases := []struct {
		err  error
		want []string
		not  string
	}{
		{&backend.ClassifiedError{Kind: "llamacpp", Cause: backend.CauseContext, Summary: "the conversation does not fit", Err: he},
			[]string{"ctrl+x", "--ctx-size"}, "ctrl+o"},
		{&backend.ClassifiedError{Kind: "llamacpp", Err: fmt.Errorf("llama_model_load: error loading model: unknown model architecture: 'newarch'")},
			[]string{"newarch", "Update llama.cpp"}, "Model Runner"},
		{&backend.ClassifiedError{Kind: "llamacpp", Err: fmt.Errorf("llama_model_load: unknown pre-tokenizer type: 'newtok'")},
			[]string{"newtok", "Update llama.cpp"}, "Model Runner"},
		{&backend.ClassifiedError{Kind: "llamacpp", Cause: backend.CauseLoadFailed, Summary: "the server could not load the model", Err: fmt.Errorf("exit code 1")},
			[]string{"server's log", "update llama.cpp"}, ""},
		{&backend.ClassifiedError{Kind: "llamacpp", Err: fmt.Errorf("cudaMalloc failed: out of memory")},
			[]string{"out of memory", "--ctx-size"}, "another target"},
		{&backend.ClassifiedError{Kind: "llamacpp", Cause: backend.CauseNoSlot, Summary: "every slot on the server is busy", Err: fmt.Errorf("x")},
			[]string{"--parallel"}, ""},
		{&backend.ClassifiedError{Kind: "llamacpp", Cause: backend.CauseNotLoaded, Summary: "the model is not loaded", Err: fmt.Errorf("x")},
			[]string{"ctrl+n"}, ""},
		{&backend.ClassifiedError{Kind: "llamacpp", Cause: backend.CauseLoading, Summary: "the server is still loading the model", Err: fmt.Errorf("x")},
			[]string{"Wait"}, ""},
		{&backend.ClassifiedError{Kind: "llamacpp", Cause: backend.CauseEndpointNotFound, Summary: "no /props", Err: fmt.Errorf("x")},
			[]string{"llama-server"}, "/v1"},
	}
	for i, tc := range cases {
		display, _ := formatError(tc.err, errChat)
		for _, w := range tc.want {
			if !strings.Contains(display, w) {
				t.Errorf("%d: %q lacks %q", i, display, w)
			}
		}
		if tc.not != "" && strings.Contains(display, tc.not) {
			t.Errorf("%d: %q has %q", i, display, tc.not)
		}
	}
}
