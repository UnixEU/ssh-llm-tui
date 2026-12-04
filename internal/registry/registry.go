// Package registry builds the admin-defined backends and the state each one
// needs while the server runs. A backend is a shared server, so the GPU
// gate, the session counter, the model-size resolver, the measured-usage
// file and the pull queue belong to it and are never shared with another
// backend. Sessions look a backend up by name; only the config list adds to
// it.
package registry

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
	"github.com/UnixEU/ssh-llm-tui/internal/backend/auto"
	"github.com/UnixEU/ssh-llm-tui/internal/backend/detect"
	"github.com/UnixEU/ssh-llm-tui/internal/backend/dmr"
	"github.com/UnixEU/ssh-llm-tui/internal/backend/httpx"
	"github.com/UnixEU/ssh-llm-tui/internal/backend/llamacpp"
	"github.com/UnixEU/ssh-llm-tui/internal/backend/openai"
	"github.com/UnixEU/ssh-llm-tui/internal/config"
	"github.com/UnixEU/ssh-llm-tui/internal/fit"
	"github.com/UnixEU/ssh-llm-tui/internal/gpu"
	"github.com/UnixEU/ssh-llm-tui/internal/hub"
	"github.com/UnixEU/ssh-llm-tui/internal/modelstore"
	"github.com/UnixEU/ssh-llm-tui/internal/netguard"
	"github.com/UnixEU/ssh-llm-tui/internal/pull"
	"github.com/UnixEU/ssh-llm-tui/internal/secret"
	"github.com/UnixEU/ssh-llm-tui/internal/session"
)

// Entry is one backend with its own shared state.
type Entry struct {
	// Name is the config name. Kind is the backend type, such as "dmr".
	Name string
	Kind string
	// URL is the server address with no user info or query, safe to show.
	URL string
	// Backend has its capabilities already narrowed by config.
	Backend backend.Backend
	// Gate serialises load, configure and unload on this server.
	Gate *gpu.Gate
	// Tracker counts the sessions on this backend and unloads when the
	// last one leaves, only if the backend may unload.
	Tracker *session.Tracker
	// Resolver reads model sizes. It is empty when the backend is not on
	// this host.
	Resolver *fit.Resolver
	// Learned is the measured GPU usage of this backend. Nil when the
	// backend is not on this host.
	Learned *fit.Learned
	// Pulls queues model downloads. Nil when the backend cannot pull or
	// pulls are off.
	Pulls *pull.Manager
	// Hub is the shared Docker Hub client. Set only with Pulls.
	Hub *hub.Client
	// ManageLifecycle and LocalResources are the config flags.
	ManageLifecycle bool
	LocalResources  bool
	// Custom marks a URL a user added for one session. It has no key,
	// never unloads, and goes through the dial guard.
	Custom bool

	health healthState
}

// Factory builds the backend for one config entry.
type Factory func(b config.Backend, cfg config.Config) (backend.Backend, error)

// Options configures New.
type Options struct {
	// Store is the opened model store, shared read-only. May be nil.
	Store *modelstore.Store
	// Hub is the Docker Hub client shared by the backends that pull. May
	// be nil, which turns pulls off.
	Hub *hub.Client
	// Log receives notes about pulls and unloads. May be nil.
	Log *log.Logger
	// Factories replaces the built-in kinds. Used in tests.
	Factories map[string]Factory
	// Guard adjusts the custom URL policy, such as a fake resolver in
	// tests. Nil uses the config as is.
	Guard func(netguard.Policy) netguard.Policy
}

// Registry resolves backends by name.
type Registry struct {
	entries []*Entry
	byName  map[string]*Entry
	def     *Entry
	cfg     config.Config
	opts    Options
	// probes caps the health and detection probes running at once.
	probes chan struct{}
}

// maxProbes is how many probes may run at once across all sessions.
const maxProbes = 4

// New builds every backend in cfg. ctx bounds the pull queues.
func New(ctx context.Context, cfg config.Config, opts Options) (*Registry, error) {
	factories := map[string]Factory{config.TypeDMR: newDMR, config.TypeLlamaCpp: newLlamaCpp, config.TypeOpenAI: newOpenAI, config.TypeAuto: newAuto}
	for k, f := range opts.Factories {
		factories[k] = f
	}
	r := &Registry{byName: map[string]*Entry{}, cfg: cfg, opts: opts, probes: make(chan struct{}, maxProbes)}
	for _, bc := range cfg.Backends {
		f, ok := factories[bc.Type]
		if !ok {
			return nil, fmt.Errorf("backend %q: type %q is not supported yet", bc.Name, bc.Type)
		}
		be, err := f(bc, cfg)
		if err != nil {
			return nil, fmt.Errorf("backend %q: %s", bc.Name, secret.Redact(err.Error(), bc.APIKey))
		}
		e := r.build(ctx, cfg, bc, be, opts)
		r.entries = append(r.entries, e)
		r.byName[strings.ToLower(e.Name)] = e
		if strings.EqualFold(e.Name, cfg.DefaultBackend) {
			r.def = e
		}
	}
	if r.def == nil {
		return nil, errors.New("no default backend")
	}
	return r, nil
}

func (r *Registry) build(ctx context.Context, cfg config.Config, bc config.Backend, be backend.Backend, opts Options) *Entry {
	var drop backend.Caps
	if !bc.Manages() {
		drop |= backend.CapUnload
	}
	if !bc.Local() {
		drop |= backend.CapLocalResources
	}
	if !cfg.PullOn() || opts.Hub == nil {
		drop |= backend.CapPull
	}
	be = backend.Narrow(be, drop)

	e := &Entry{
		Name:            bc.Name,
		Kind:            be.Kind(),
		URL:             secret.RedactURL(bc.URL),
		Backend:         be,
		Gate:            gpu.New(),
		ManageLifecycle: backend.MaxCaps(be).Has(backend.CapUnload),
		LocalResources:  backend.MaxCaps(be).Has(backend.CapLocalResources),
		Resolver:        fit.NewResolver(nil),
		health:          healthState{timeout: cfg.BackendPolicy.Timeout(), sem: r.probes},
	}
	var unloader backend.Unloader
	if e.ManageLifecycle {
		// A llama.cpp server only offers unload once it is found in router
		// mode, so look the feature up at unload time.
		unloader = session.UnloadFunc(func(ctx context.Context) (int, error) {
			u, ok := backend.UnloaderOf(be)
			if !ok {
				return 0, nil
			}
			return u.UnloadAll(ctx)
		})
	}
	e.Tracker = session.New(session.Options{
		Gate:    e.Gate,
		Unload:  unloader,
		Timeout: 15 * time.Second,
		Log:     opts.Log,
	})
	if e.LocalResources {
		e.Resolver = fit.NewResolver(opts.Store)
		e.Learned = fit.LoadLearned(usagePath(cfg.Fit.UsagePath, bc.Name, bc.Default))
	}
	if puller, ok := backend.PullerOf(be); ok {
		e.Pulls = pull.New(ctx, puller, cfg.Hub.Concurrency)
		e.Hub = opts.Hub
	}
	return e
}

// usagePath keeps the configured file for the default backend, so an
// existing file stays in use, and gives every other backend its own file
// next to it.
func usagePath(path, name string, isDefault bool) string {
	if path == "" || isDefault {
		return path
	}
	ext := filepath.Ext(path)
	return strings.TrimSuffix(path, ext) + "." + name + ext
}

// Default is the backend a new session starts on.
func (r *Registry) Default() *Entry { return r.def }

// Get returns the backend called name, ignoring case.
func (r *Registry) Get(name string) (*Entry, bool) {
	e, ok := r.byName[strings.ToLower(strings.TrimSpace(name))]
	return e, ok
}

// All lists the backends in config order.
func (r *Registry) All() []*Entry { return append([]*Entry(nil), r.entries...) }

// Len is the number of backends.
func (r *Registry) Len() int { return len(r.entries) }

func newDMR(b config.Backend, cfg config.Config) (backend.Backend, error) {
	return makeDMR(b, cfg, nil)
}

func newLlamaCpp(b config.Backend, cfg config.Config) (backend.Backend, error) {
	return makeLlamaCpp(b, cfg, nil)
}

func newOpenAI(b config.Backend, cfg config.Config) (backend.Backend, error) {
	return makeOpenAI(b, cfg, nil)
}

// newAuto probes the server on first use and builds the matching kind with
// the same settings. The probe uses the entry's key and TLS settings.
func newAuto(b config.Backend, cfg config.Config) (backend.Backend, error) {
	tr, err := httpx.NewTransport(b.TLS.CAFile, b.TLS.InsecureSkipVerify)
	if err != nil {
		return nil, err
	}
	hc := &http.Client{Transport: tr}
	probe := func(ctx context.Context) (detect.Result, error) {
		return detect.Probe(ctx, detect.Options{
			URL:              b.URL,
			APIKey:           b.APIKey,
			AllowInsecureKey: b.AllowInsecureKey,
			HTTP:             hc,
			Timeout:          cfg.BackendPolicy.Timeout(),
		})
	}
	return auto.New(probe, func(r detect.Result) (backend.Backend, error) {
		return makeKind(r.Kind, withURL(b, r), cfg, nil)
	}), nil
}

func withURL(b config.Backend, r detect.Result) config.Backend {
	b.Type, b.URL = r.Kind, r.URL
	return b
}

// makeKind builds a found or chosen kind. hc replaces the default HTTP
// client, such as the guarded one for a custom URL.
func makeKind(kind string, b config.Backend, cfg config.Config, hc *http.Client) (backend.Backend, error) {
	switch kind {
	case config.TypeDMR:
		if b.APIKey.IsSet() {
			return nil, errors.New("the server is a dmr server, which takes no API key; remove the key or set the type")
		}
		return makeDMR(b, cfg, hc)
	case config.TypeLlamaCpp:
		return makeLlamaCpp(b, cfg, hc)
	case config.TypeOpenAI:
		return makeOpenAI(b, cfg, hc)
	}
	return nil, fmt.Errorf("type %q cannot be built", kind)
}

func makeDMR(b config.Backend, cfg config.Config, hc *http.Client) (backend.Backend, error) {
	return dmr.New(dmr.Options{
		BaseURL:            b.URL,
		HTTP:               hc,
		RequestTimeout:     b.RequestTimeout.Duration(),
		WarmTimeout:        b.WarmTimeout.Duration(),
		StreamUsage:        usageMode(b, cfg),
		CAFile:             b.TLS.CAFile,
		InsecureSkipVerify: b.TLS.InsecureSkipVerify,
	})
}

func makeLlamaCpp(b config.Backend, cfg config.Config, hc *http.Client) (backend.Backend, error) {
	return llamacpp.New(llamacpp.Options{
		BaseURL:            b.URL,
		HTTP:               hc,
		APIKey:             b.APIKey,
		AllowInsecureKey:   b.AllowInsecureKey,
		RequestTimeout:     b.RequestTimeout.Duration(),
		WarmTimeout:        b.WarmTimeout.Duration(),
		StreamUsage:        usageMode(b, cfg),
		ContextWindow:      b.ContextWindow,
		CAFile:             b.TLS.CAFile,
		InsecureSkipVerify: b.TLS.InsecureSkipVerify,
	})
}

func makeOpenAI(b config.Backend, cfg config.Config, hc *http.Client) (backend.Backend, error) {
	return openai.New(openai.Options{
		BaseURL:            b.URL,
		HTTP:               hc,
		APIKey:             b.APIKey,
		AllowInsecureKey:   b.AllowInsecureKey,
		RequestTimeout:     b.RequestTimeout.Duration(),
		StreamUsage:        usageMode(b, cfg),
		ContextWindow:      b.ContextWindow,
		CAFile:             b.TLS.CAFile,
		InsecureSkipVerify: b.TLS.InsecureSkipVerify,
	})
}

// usageMode is the backend's stream_usage, or, when it has none, off when
// chat.context_usage is off and auto otherwise.
func usageMode(b config.Backend, cfg config.Config) httpx.UsageMode {
	if b.StreamUsage == "" {
		if !cfg.UsageOn() {
			return httpx.UsageOff
		}
		return httpx.UsageAuto
	}
	m, err := httpx.ParseUsageMode(b.StreamUsage)
	if err != nil {
		return httpx.UsageAuto
	}
	return m
}
