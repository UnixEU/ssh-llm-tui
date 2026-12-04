// Package auto is the backend for type auto: it probes the server on first
// use, builds the matching dmr, llamacpp or openai backend, and passes
// every call on to it. A failed probe is not remembered, so a server that
// starts later is found on the next call.
package auto

import (
	"context"
	"strings"
	"sync"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
	"github.com/UnixEU/ssh-llm-tui/internal/backend/detect"
)

// Kind is reported until the server has been found.
const Kind = "auto"

// maxCaps is what any found backend could offer. Pulls are left out: the
// pull queue is set up at startup, before the kind is known.
const maxCaps = backend.CapChat | backend.CapListModels | backend.CapLoad | backend.CapUnload |
	backend.CapConfigure | backend.CapReadCtx | backend.CapRunning | backend.CapLocalResources

// Build makes the backend for what a probe found.
type Build func(r detect.Result) (backend.Backend, error)

// Probe finds the server kind. Tests replace detect.Probe with a fake.
type Probe func(ctx context.Context) (detect.Result, error)

// Backend finds its server kind on first use.
type Backend struct {
	probe Probe
	build Build

	mu    sync.Mutex
	inner backend.Backend
	found detect.Result
}

// New returns a backend that probes with probe and builds with build.
func New(probe Probe, build Build) *Backend {
	return &Backend{probe: probe, build: build}
}

// Detect probes the server once and keeps the result. Later calls return
// the backend found first.
func (b *Backend) Detect(ctx context.Context) (backend.Backend, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.inner != nil {
		return b.inner, nil
	}
	r, err := b.probe(ctx)
	if err != nil {
		return nil, err
	}
	in, err := b.build(r)
	if err != nil {
		return nil, err
	}
	b.inner, b.found = in, r
	return in, nil
}

// Found returns the probe result once the server has been found.
func (b *Backend) Found() (detect.Result, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.found, b.inner != nil
}

func (b *Backend) current() backend.Backend {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.inner
}

// Kind is the found kind, or "auto" before the first probe succeeds.
func (b *Backend) Kind() string {
	if in := b.current(); in != nil {
		return in.Kind()
	}
	return Kind
}

// Caps is the found backend's features, without pulls. Before the probe
// only chat and the model list are offered; both probe first.
func (b *Backend) Caps() backend.Caps {
	if in := b.current(); in != nil {
		return in.Caps() &^ backend.CapPull
	}
	return backend.CapChat | backend.CapListModels
}

// MaxCaps is every feature any found backend could offer.
func (b *Backend) MaxCaps() backend.Caps { return maxCaps }

// Describe is the found backend's description, for logs and the picker.
func (b *Backend) Describe() string {
	in := b.current()
	if in == nil {
		return "auto, not found yet"
	}
	if d, ok := backend.Unwrap(in).(interface{ Describe() string }); ok {
		return d.Describe()
	}
	r, _ := b.Found()
	return r.Detail
}

// ListModels probes when needed, then lists.
func (b *Backend) ListModels(ctx context.Context) ([]backend.Model, error) {
	in, err := b.Detect(ctx)
	if err != nil {
		return []backend.Model{}, err
	}
	return in.ListModels(ctx)
}

// ChatStream probes when needed, then streams.
func (b *Backend) ChatStream(ctx context.Context, model string, msgs []backend.Message) <-chan backend.StreamEvent {
	in, err := b.Detect(ctx)
	if err != nil {
		ch := make(chan backend.StreamEvent, 1)
		ch <- backend.StreamEvent{Err: err}
		close(ch)
		return ch
	}
	return in.ChatStream(ctx, model, msgs)
}

// DisplayName uses the found backend's rule, or the id as is.
func (b *Backend) DisplayName(id string) string {
	if in := b.current(); in != nil {
		return in.DisplayName(id)
	}
	return strings.TrimSpace(id)
}

// SameModel uses the found backend's rule, or exact comparison.
func (b *Backend) SameModel(x, y string) bool {
	if in := b.current(); in != nil {
		return in.SameModel(x, y)
	}
	return strings.TrimSpace(x) == strings.TrimSpace(y)
}

// Warm passes on to the found backend.
func (b *Backend) Warm(ctx context.Context, model string) error {
	if l, ok := b.current().(backend.Loader); ok {
		return l.Warm(ctx, model)
	}
	return backend.ErrNotOffered
}

// UnloadAll passes on to the found backend. Before the probe there is
// nothing this app loaded.
func (b *Backend) UnloadAll(ctx context.Context) (int, error) {
	if u, ok := b.current().(backend.Unloader); ok {
		return u.UnloadAll(ctx)
	}
	return 0, nil
}

// Configure passes on to the found backend.
func (b *Backend) Configure(ctx context.Context, req backend.ConfigureRequest) error {
	if c, ok := b.current().(backend.Configurer); ok {
		return c.Configure(ctx, req)
	}
	return backend.ErrNotOffered
}

// ConfigureCommand passes on to the found backend.
func (b *Backend) ConfigureCommand(req backend.ConfigureRequest) string {
	if c, ok := b.current().(backend.Configurer); ok {
		return c.ConfigureCommand(req)
	}
	return ""
}

// Configs passes on to the found backend.
func (b *Backend) Configs(ctx context.Context, model string) ([]backend.ModelConfig, error) {
	if c, ok := b.current().(backend.ContextReader); ok {
		return c.Configs(ctx, model)
	}
	return nil, backend.ErrNotOffered
}

// Running passes on to the found backend.
func (b *Backend) Running(ctx context.Context) ([]backend.Runner, error) {
	if r, ok := b.current().(backend.RunnerLister); ok {
		return r.Running(ctx)
	}
	return nil, backend.ErrNotOffered
}
