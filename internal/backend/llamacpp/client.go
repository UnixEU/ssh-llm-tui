// Package llamacpp is the backend for llama.cpp's own server, llama-server.
// It finds out at connect time which of its two modes the server runs in:
//
//   - Router mode (started with --models-dir, --models-preset or a model
//     cache and no -m) serves many models, each in its own child process.
//     GET /models lists them with a status, POST /models/load and
//     /models/unload start and stop them, and GET /props?model= answers
//     for one loaded child.
//   - Single-model mode (started with -m) serves the one model it loaded
//     at startup. GET /v1/models lists it and GET /props describes it.
//
// Both modes stream chat at /v1/chat/completions and report the per-slot
// context size in /props (default_generation_settings.n_ctx). The router
// also loads and unloads models, which this package offers as Loader and
// Unloader; it only ever unloads models it loaded itself. Pulling models
// and changing their context or flags are not offered: llama-server takes
// those from its command line or preset file.
//
// Behaviour was pinned against llama.cpp build b12995 (December 2026).
// Parsing is tolerant: unknown fields are ignored and a missing field falls
// back to "unknown".
package llamacpp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
	"github.com/UnixEU/ssh-llm-tui/internal/backend/httpx"
	"github.com/UnixEU/ssh-llm-tui/internal/secret"
)

const (
	pathProps      = "/props"
	pathModels     = "/models"
	pathV1Models   = "/v1/models"
	pathChat       = "/v1/chat/completions"
	pathLoad       = "/models/load"
	pathUnload     = "/models/unload"
	pathSlots      = "/slots"
	userAgent      = "ssh-llm-tui"
	maxBody        = 8 << 20
	defaultPoll    = 500 * time.Millisecond
	defaultWarm    = 10 * time.Minute
	kindName       = "llamacpp"
	backendLabel   = "llama.cpp"
	statusLoaded   = "loaded"
	statusLoading  = "loading"
	statusSleeping = "sleeping"
	statusUnloaded = "unloaded"
)

// Mode is how the server runs.
type Mode int32

const (
	// ModeUnknown means the server has not answered yet.
	ModeUnknown Mode = iota
	// ModeRouter serves many models and loads them on request.
	ModeRouter
	// ModeSingle serves the one model it loaded at startup.
	ModeSingle
)

func (m Mode) String() string {
	switch m {
	case ModeRouter:
		return "router"
	case ModeSingle:
		return "single"
	default:
		return "unknown"
	}
}

// Capability sets per mode. CapLocalResources is always offered; config
// removes it unless the server runs on this host.
const (
	baseCaps   = backend.CapChat | backend.CapListModels | backend.CapLocalResources
	singleCaps = baseCaps | backend.CapReadCtx
	routerCaps = baseCaps | backend.CapReadCtx | backend.CapLoad | backend.CapUnload | backend.CapRunning
)

// Options configures a Client.
type Options struct {
	// BaseURL is the server's address. A trailing /v1 is dropped, since
	// the server's own routes sit next to it; any other path, such as a
	// reverse-proxy prefix, is kept.
	BaseURL        string
	APIKey         secret.Secret
	RequestTimeout time.Duration
	// WarmTimeout bounds a router load, including the wait for it to
	// finish. Default 10 minutes.
	WarmTimeout time.Duration
	// StreamUsage is the include_usage policy; the zero value is auto.
	StreamUsage httpx.UsageMode
	// ContextWindow is the context size used when the server cannot say,
	// such as for a router model that is not loaded. 0 means unknown.
	ContextWindow      int
	AllowInsecureKey   bool
	CAFile             string
	InsecureSkipVerify bool
	// PollInterval is how often a router load is checked. Default 500ms.
	PollInterval time.Duration
	// HTTP replaces the default client, for tests.
	HTTP *http.Client
}

// Client is a llamacpp backend. It is safe for concurrent use and is
// shared by every session on the backend.
type Client struct {
	hx             *httpx.Client
	requestTimeout time.Duration
	warmTimeout    time.Duration
	contextWindow  int
	poll           time.Duration

	mode  atomic.Int32
	build atomic.Value // string

	mu    sync.Mutex
	owned map[string]bool // router models this app loaded
}

// New returns a client. It does not contact the server. Errors never
// contain the key.
func New(opts Options) (*Client, error) {
	base := strings.TrimSpace(opts.BaseURL)
	if u, err := url.Parse(base); err == nil && u.Host != "" {
		p := strings.TrimRight(u.Path, "/")
		p = strings.TrimSuffix(p, "/v1")
		u.Path, u.RawPath = p, ""
		base = u.String()
	}
	hx, err := httpx.New(httpx.Options{
		BaseURL:            base,
		APIKey:             opts.APIKey,
		AllowInsecureKey:   opts.AllowInsecureKey,
		CAFile:             opts.CAFile,
		InsecureSkipVerify: opts.InsecureSkipVerify,
		StreamUsage:        opts.StreamUsage,
		UserAgent:          userAgent,
		HTTP:               opts.HTTP,
	})
	if err != nil {
		return nil, fmt.Errorf("llamacpp: %w", err)
	}
	c := &Client{
		hx:             hx,
		requestTimeout: opts.RequestTimeout,
		warmTimeout:    opts.WarmTimeout,
		contextWindow:  opts.ContextWindow,
		poll:           opts.PollInterval,
		owned:          map[string]bool{},
	}
	if c.warmTimeout <= 0 {
		c.warmTimeout = defaultWarm
	}
	if c.poll <= 0 {
		c.poll = defaultPoll
	}
	c.build.Store("")
	return c, nil
}

// Kind names the backend type.
func (c *Client) Kind() string { return kindName }

// Mode is the mode found on the last model list, ModeUnknown before it.
func (c *Client) Mode() Mode { return Mode(c.mode.Load()) }

// Describe names the mode and build for logs: "llama.cpp router, build b1".
func (c *Client) Describe() string {
	s := backendLabel + " " + c.Mode().String()
	if b, _ := c.build.Load().(string); b != "" {
		s += ", build " + b
	}
	return s
}

// Caps depends on the mode the server was found in. Before the first
// model list only chat and the list are offered.
func (c *Client) Caps() backend.Caps {
	switch c.Mode() {
	case ModeRouter:
		return routerCaps
	case ModeSingle:
		return singleCaps
	default:
		return baseCaps
	}
}

// MaxCaps is every feature a llama.cpp server can offer (router mode).
func (c *Client) MaxCaps() backend.Caps { return routerCaps }

// DisplayName is the model id, with a GGUF path shortened to its file name.
func (c *Client) DisplayName(id string) string {
	id = strings.TrimSpace(id)
	if strings.HasSuffix(strings.ToLower(id), ".gguf") && strings.ContainsAny(id, `/\`) {
		return path.Base(strings.ReplaceAll(id, `\`, "/"))
	}
	return id
}

// SameModel reports whether two ids are the same. Ids are case sensitive.
func (c *Client) SameModel(a, b string) bool {
	return strings.TrimSpace(a) == strings.TrimSpace(b)
}

// URL is the base address, without user info or query, for messages.
func (c *Client) URL() string { return c.hx.URL() }

// props is the part of GET /props this package reads. A router answers
// for itself without ?model= (role "router", n_ctx 0) and proxies to the
// child with it.
type props struct {
	Role         string `json:"role"`
	ModelPath    string `json:"model_path"`
	ModelAlias   string `json:"model_alias"`
	TotalSlots   int    `json:"total_slots"`
	BuildInfo    string `json:"build_info"`
	DefaultGenSt struct {
		NCtx int `json:"n_ctx"`
	} `json:"default_generation_settings"`
	Modalities *struct {
		Vision bool `json:"vision"`
	} `json:"modalities"`
}

// isRouter tells the two modes apart. Current builds say role "router";
// older ones only answered with placeholder values.
func (p props) isRouter() bool {
	if p.Role != "" {
		return p.Role == "router"
	}
	return p.ModelPath == "none" && p.TotalSlots == 0 && p.DefaultGenSt.NCtx == 0
}

// detect asks GET /props which mode the server runs in and remembers it.
func (c *Client) detect(ctx context.Context) (Mode, props, error) {
	var p props
	if err := c.getJSON(ctx, "connect", pathProps, &p); err != nil {
		var he *backend.HTTPError
		if asHTTP(err, &he) {
			switch he.Status {
			case http.StatusServiceUnavailable:
				// Only a single-model server has a loading phase.
				c.mode.Store(int32(ModeSingle))
			case http.StatusNotFound:
				return ModeUnknown, p, &backend.ClassifiedError{
					Kind: kindName, Cause: backend.CauseEndpointNotFound,
					Summary: "the server has no /props, so it does not look like llama-server",
					Err:     err,
				}
			}
		}
		return ModeUnknown, p, classify(err)
	}
	m := ModeSingle
	if p.isRouter() {
		m = ModeRouter
	}
	c.mode.Store(int32(m))
	c.build.Store(strings.TrimSpace(p.BuildInfo))
	return m, p, nil
}

// ListModels finds the server's mode and returns its models, sorted by id.
// The slice is never nil.
func (c *Client) ListModels(ctx context.Context) ([]backend.Model, error) {
	ctx, cancel := httpx.WithTimeout(ctx, c.requestTimeout)
	defer cancel()
	m, _, err := c.detect(ctx)
	if err != nil {
		return nil, err
	}
	if m == ModeRouter {
		entries, err := c.routerModels(ctx)
		if err != nil {
			return nil, err
		}
		models := make([]backend.Model, 0, len(entries))
		for _, e := range entries {
			if mod, ok := e.model(); ok {
				models = append(models, mod)
			}
		}
		sortModels(models)
		return models, nil
	}
	var list struct {
		Data []modelEntry `json:"data"`
	}
	if err := c.getJSON(ctx, "list models", pathV1Models, &list); err != nil {
		return nil, err
	}
	models := make([]backend.Model, 0, len(list.Data))
	for _, e := range list.Data {
		if strings.TrimSpace(e.ID) == "" {
			continue
		}
		mod := e.base()
		// The one model is loaded; its slot context is what the server
		// will use, so the gauge can rely on it.
		if e.Meta != nil && e.Meta.NCtx > 0 {
			mod.ContextWindow = e.Meta.NCtx
		}
		mod.NoVision = e.Architecture != nil && !e.Architecture.takesImages()
		models = append(models, mod)
	}
	sortModels(models)
	return models, nil
}

func sortModels(models []backend.Model) {
	sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
}

// ChatStream starts a streaming chat completion. On a router the model
// field picks the child, and the router may load it first. Events are
// sent until Done or Err, then the channel is closed.
func (c *Client) ChatStream(ctx context.Context, model string, messages []backend.Message) <-chan backend.StreamEvent {
	in := c.hx.ChatStream(ctx, pathChat, model, messages)
	out := make(chan backend.StreamEvent)
	go func() {
		defer close(out)
		for ev := range in {
			if ev.Err != nil {
				ev.Err = classify(ev.Err)
			}
			select {
			case out <- ev:
			case <-ctx.Done():
				// Drain so the producer can finish.
				for range in {
				}
				return
			}
		}
	}()
	return out
}

// Configs reports the per-slot context of model: what one chat can use.
// A router answers for a loaded child only. When the server cannot say,
// the backend's context_window is reported instead, if set.
func (c *Client) Configs(ctx context.Context, model string) ([]backend.ModelConfig, error) {
	ctx, cancel := httpx.WithTimeout(ctx, c.requestTimeout)
	defer cancel()
	p, err := c.modelProps(ctx, model)
	if err == nil && p.DefaultGenSt.NCtx > 0 {
		name := model
		if name == "" {
			name = p.ModelAlias
		}
		return []backend.ModelConfig{{Backend: backendLabel, Model: name, ContextSize: p.DefaultGenSt.NCtx}}, nil
	}
	if c.contextWindow > 0 {
		return []backend.ModelConfig{{Backend: backendLabel, Model: model, ContextSize: c.contextWindow}}, nil
	}
	if err != nil {
		return nil, err
	}
	return []backend.ModelConfig{}, nil
}

// modelProps is GET /props for model: the router's child with ?model=,
// never loading it, or the single server itself.
func (c *Client) modelProps(ctx context.Context, model string) (props, error) {
	var p props
	route := pathProps
	if c.Mode() == ModeRouter {
		if model == "" {
			return p, nil
		}
		route += "?" + url.Values{"model": {model}, "autoload": {"false"}}.Encode()
	}
	err := c.getJSON(ctx, "read context", route, &p)
	return p, err
}

// getJSON fetches route and decodes it into v. Errors are classified.
func (c *Client) getJSON(ctx context.Context, op, route string, v any) error {
	req, err := c.hx.NewRequest(ctx, http.MethodGet, route, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	body, err := c.do(op, route, req)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, v); err != nil {
		return &backend.ClassifiedError{
			Kind: kindName, Cause: backend.CauseEndpointNotFound,
			Summary: "the server's reply is not what llama-server sends",
			Err:     fmt.Errorf("%s: the reply to %s is not llama-server JSON; check the url and the backend type", op, pathOnly(route)),
		}
	}
	return nil
}

// postJSON sends v to route. The reply body is returned on success.
func (c *Client) postJSON(ctx context.Context, op, route string, v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	req, err := c.hx.NewRequest(ctx, http.MethodPost, route, strings.NewReader(string(b)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.do(op, route, req)
}

func (c *Client) do(op, route string, req *http.Request) ([]byte, error) {
	resp, err := c.hx.Do(req)
	if err != nil {
		return nil, classify(fmt.Errorf("%s: %w", op, err))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, classify(fmt.Errorf("%s: read body: %w", op, err))
	}
	if !httpx.OK(resp) {
		return nil, classify(c.hx.StatusError(op, pathOnly(route), resp, body))
	}
	return body, nil
}

// pathOnly drops the query, which may hold a model name, from messages.
func pathOnly(route string) string {
	if i := strings.IndexByte(route, '?'); i >= 0 {
		return route[:i]
	}
	return route
}
