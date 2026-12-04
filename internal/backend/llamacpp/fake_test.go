package llamacpp

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/UnixEU/ssh-llm-tui/internal/secret"
)

// The fakes below answer with the shapes llama-server b12995 sent in a
// local run (a 260K-parameter test model, router and single mode). Fields
// this package does not read are trimmed; paths are neutral.

const singleProps = `{"default_generation_settings":{"params":{"seed":4294967295,"temperature":0.8,"n_predict":-1},"n_ctx":256},` +
	`"total_slots":2,"model_alias":"models/tiny.gguf","model_ftype":"(guessed) all F32","model_path":"models/tiny.gguf",` +
	`"modalities":{"vision":false,"video":false,"audio":false},"endpoint_slots":true,"endpoint_props":false,` +
	`"endpoint_metrics":false,"ui":true,"build_info":"b12995-e86f02bcd","is_sleeping":false}`

const singleModels = `{"models":[{"name":"models/tiny.gguf","model":"models/tiny.gguf","type":"model","capabilities":["completion"]}],` +
	`"object":"list","data":[{"id":"models/tiny.gguf","aliases":["models/tiny.gguf"],"tags":[],"object":"model",` +
	`"architecture":{"input_modalities":["text"],"output_modalities":["text"]},"created":1796416643,"owned_by":"llamacpp",` +
	`"meta":{"vocab_type":1,"n_vocab":512,"n_ctx":256,"n_ctx_train":2048,"n_embd":64,"n_params":292800,"size":1171200,"ftype":"(guessed) all F32"}}]}`

const routerProps = `{"role":"router","max_instances":2,"models_autoload":true,"model_alias":"llama-server","model_path":"none",` +
	`"default_generation_settings":{"params":null,"n_ctx":0},"ui_settings":{},"build_info":"b12995-e86f02bcd"}`

// childProps is GET /props?model=tiny-a on a router, proxied to the child.
const childProps = `{"default_generation_settings":{"params":{"seed":4294967295},"n_ctx":4096},"total_slots":2,` +
	`"model_alias":"tiny-a","model_path":"models/tiny-a.gguf","modalities":{"vision":false},"build_info":"b12995-e86f02bcd"}`

const chatSSE = `data: {"choices":[{"finish_reason":null,"index":0,"delta":{"role":"assistant","content":null}}],"created":1796416643,"id":"chatcmpl-1","model":"tiny-a","object":"chat.completion.chunk"}

data: {"choices":[{"finish_reason":null,"index":0,"delta":{"content":"The"}}],"created":1796416643,"id":"chatcmpl-1","model":"tiny-a","object":"chat.completion.chunk"}

data: {"choices":[{"finish_reason":null,"index":0,"delta":{"content":"re was"}}],"created":1796416643,"id":"chatcmpl-1","model":"tiny-a","object":"chat.completion.chunk"}

data: {"choices":[{"finish_reason":"length","index":0,"delta":{}}],"created":1796416643,"id":"chatcmpl-1","model":"tiny-a","object":"chat.completion.chunk"}

data: {"choices":[],"created":1796416643,"id":"chatcmpl-1","model":"tiny-a","object":"chat.completion.chunk","usage":{"completion_tokens":8,"prompt_tokens":44,"total_tokens":52,"prompt_tokens_details":{"cached_tokens":0}},"timings":{"cache_n":0,"prompt_n":44,"prompt_ms":1.655,"predicted_n":8,"predicted_ms":1.444,"predicted_per_second":4847.6}}

data: [DONE]

`

func apiError(code int, typ, msg string) string {
	b, _ := json.Marshal(map[string]any{"error": map[string]any{"code": code, "message": msg, "type": typ}})
	return string(b)
}

// fakeModel is one router model.
type fakeModel struct {
	status   string
	failed   bool
	exitCode int
	// loadsAs is what a load turns into after loadPolls list calls:
	// "loaded", "failed" or "" (stays loading).
	loadsAs   string
	loadPolls int
	polls     int
	busy      bool
	ctxTrain  int
	aliases   []string
}

// fake is a llama-server in router or single mode.
type fake struct {
	t      *testing.T
	router bool
	key    string

	mu       sync.Mutex
	models   map[string]*fakeModel
	loading  bool // single: still loading at startup
	chat     func(w http.ResponseWriter, body map[string]any)
	auths    []string
	paths    []string
	loads    []string
	unloads  []string
	children []string // /props?model= queries
	srv      *httptest.Server
}

func newRouter(t *testing.T) *fake {
	f := &fake{t: t, router: true, models: map[string]*fakeModel{
		"tiny-a": {status: "unloaded", loadsAs: "loaded", loadPolls: 1, ctxTrain: 2048},
		"tiny-b": {status: "unloaded", loadsAs: "loaded", ctxTrain: 2048},
		"broken": {status: "unloaded", loadsAs: "failed", loadPolls: 1},
	}}
	f.start()
	return f
}

func newSingle(t *testing.T) *fake {
	f := &fake{t: t}
	f.start()
	return f
}

func (f *fake) start() {
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	f.t.Cleanup(f.srv.Close)
}

func (f *fake) client(t *testing.T, mod func(*Options)) *Client {
	t.Helper()
	opts := Options{BaseURL: f.srv.URL, PollInterval: time.Millisecond, RequestTimeout: 5 * time.Second, WarmTimeout: 5 * time.Second}
	if f.key != "" {
		opts.APIKey = secret.New(f.key)
	}
	if mod != nil {
		mod(&opts)
	}
	c, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (f *fake) write(w http.ResponseWriter, code int, body string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_, _ = io.WriteString(w, body)
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auths = append(f.auths, r.Header.Get("Authorization"))
	f.paths = append(f.paths, r.URL.Path)
	if r.URL.Path == "/health" || r.URL.Path == "/v1/health" {
		if f.loading {
			f.write(w, 503, apiError(503, "unavailable_error", "Loading model"))
			return
		}
		f.write(w, 200, `{"status":"ok"}`)
		return
	}
	if f.key != "" && r.Header.Get("Authorization") != "Bearer "+f.key {
		f.write(w, 401, apiError(401, "authentication_error", "Invalid API Key"))
		return
	}
	if f.loading {
		f.write(w, 503, apiError(503, "unavailable_error", "Loading model"))
		return
	}
	var body map[string]any
	if r.Method == http.MethodPost {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/props":
		f.props(w, r)
	case r.Method == http.MethodGet && (r.URL.Path == "/models" || r.URL.Path == "/v1/models"):
		if !f.router {
			f.write(w, 200, singleModels)
			return
		}
		f.write(w, 200, f.list())
	case r.Method == http.MethodPost && r.URL.Path == "/models/load" && f.router:
		name, _ := body["model"].(string)
		f.loads = append(f.loads, name)
		m, ok := f.lookup(name)
		switch {
		case !ok:
			f.write(w, 404, apiError(404, "not_found_error", "File Not Found"))
		case m.status == "loaded" || m.status == "loading" || m.status == "sleeping":
			f.write(w, 400, apiError(400, "invalid_request_error", "model is already running"))
		default:
			m.status, m.failed, m.exitCode, m.polls = "loading", false, 0, 0
			f.write(w, 200, `{"success":true}`)
		}
	case r.Method == http.MethodPost && r.URL.Path == "/models/unload" && f.router:
		name, _ := body["model"].(string)
		m, ok := f.lookup(name)
		switch {
		case !ok:
			f.write(w, 400, apiError(400, "invalid_request_error", "model is not found"))
		case m.status != "loaded" && m.status != "loading" && m.status != "sleeping":
			f.write(w, 400, apiError(400, "invalid_request_error", "model is not running"))
		default:
			f.unloads = append(f.unloads, name)
			m.status = "unloaded"
			f.write(w, 200, `{"success":true}`)
		}
	case r.Method == http.MethodGet && r.URL.Path == "/slots":
		f.slots(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions":
		if f.chat != nil {
			f.chat(w, body)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, chatSSE)
	default:
		f.write(w, 404, apiError(404, "not_found_error", "File Not Found"))
	}
}

func (f *fake) props(w http.ResponseWriter, r *http.Request) {
	if !f.router {
		f.write(w, 200, singleProps)
		return
	}
	name := r.URL.Query().Get("model")
	if name == "" {
		f.write(w, 200, routerProps)
		return
	}
	f.children = append(f.children, r.URL.RawQuery)
	m, ok := f.lookup(name)
	switch {
	case !ok:
		f.write(w, 400, apiError(400, "invalid_request_error", fmt.Sprintf("model '%s' not found", name)))
	case r.URL.Query().Get("autoload") != "false":
		f.t.Errorf("props for %s without autoload=false would load the model", name)
		f.write(w, 500, apiError(500, "server_error", "test refused an autoload"))
	case m.status != "loaded" && m.status != "sleeping":
		f.write(w, 400, apiError(400, "invalid_request_error", "model is not loaded"))
	default:
		f.write(w, 200, strings.Replace(childProps, `"tiny-a"`, `"`+name+`"`, 1))
	}
}

func (f *fake) slots(w http.ResponseWriter, r *http.Request) {
	if !f.router {
		f.write(w, 200, `[{"id":0,"n_ctx":256,"speculative":false,"is_processing":false},{"id":1,"n_ctx":256,"speculative":false,"is_processing":false}]`)
		return
	}
	name := r.URL.Query().Get("model")
	if name == "" {
		f.write(w, 400, apiError(400, "invalid_request_error", "model name is missing from the request"))
		return
	}
	m, ok := f.lookup(name)
	if !ok || m.status != "loaded" {
		f.write(w, 400, apiError(400, "invalid_request_error", "model is not loaded"))
		return
	}
	f.write(w, 200, fmt.Sprintf(`[{"id":0,"n_ctx":4096,"speculative":false,"is_processing":%t},{"id":1,"n_ctx":4096,"speculative":false,"is_processing":false}]`, m.busy))
}

// list is GET /models on the router. A loading model moves on after its
// loadPolls.
func (f *fake) list() string {
	names := make([]string, 0, len(f.models))
	for n := range f.models {
		names = append(names, n)
	}
	sort.Strings(names)
	var items []string
	for _, n := range names {
		m := f.models[n]
		if m.status == "loading" {
			if m.polls >= m.loadPolls {
				switch m.loadsAs {
				case "loaded":
					m.status = "loaded"
				case "failed":
					m.status, m.failed, m.exitCode = "unloaded", true, 1
				}
			}
			m.polls++
		}
		status := map[string]any{"value": m.status, "args": []string{"llama-server", "--alias", n}}
		if m.failed {
			status["failed"], status["exit_code"] = true, m.exitCode
		}
		item := map[string]any{
			"id": n, "aliases": nonNil(m.aliases), "tags": []string{}, "object": "model", "owned_by": "llamacpp",
			"created": 1796416663, "status": status, "source": "models_dir", "can_remove": false,
			"architecture": map[string]any{"input_modalities": []string{"text"}, "output_modalities": []string{"text"}},
		}
		if m.ctxTrain > 0 {
			item["context_length"] = m.ctxTrain
		}
		if m.status == "loaded" {
			item["meta"] = map[string]any{"vocab_type": 1, "n_vocab": 512, "n_ctx": 4096, "n_ctx_train": m.ctxTrain, "n_params": 292800, "size": 1171200, "ftype": "Q8_0"}
		}
		b, _ := json.Marshal(item)
		items = append(items, string(b))
	}
	return `{"data":[` + strings.Join(items, ",") + `],"object":"list"}`
}

// lookup resolves a name or alias, as the router does.
func (f *fake) lookup(name string) (*fakeModel, bool) {
	if m, ok := f.models[name]; ok {
		return m, true
	}
	for _, m := range f.models {
		for _, a := range m.aliases {
			if a == name {
				return m, true
			}
		}
	}
	return nil, false
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (f *fake) set(name string, mod func(*fakeModel)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.models[name]
	if !ok {
		m = &fakeModel{status: "unloaded"}
		f.models[name] = m
	}
	mod(m)
}

func (f *fake) snapshot() (loads, unloads, children, auths, paths []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := func(s []string) []string { return append([]string(nil), s...) }
	return cp(f.loads), cp(f.unloads), cp(f.children), cp(f.auths), cp(f.paths)
}
