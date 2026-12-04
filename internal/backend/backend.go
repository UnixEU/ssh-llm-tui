package backend

import (
	"context"
	"strings"
)

// Backend is what every inference backend implements: listing models and
// streaming chat completions, plus how its model ids are shown and
// compared. Features only some backends have are optional interfaces
// (Loader, Unloader, Configurer, ContextReader, RunnerLister, Puller),
// offered only when Caps reports them. Use the ...Of helpers to get one.
type Backend interface {
	// Kind names the backend type, for example "dmr".
	Kind() string
	// Caps is the set of features this backend offers.
	Caps() Caps
	// ListModels returns the models the backend can serve. The slice is
	// never nil.
	ListModels(ctx context.Context) ([]Model, error)
	// ChatStream starts a streaming chat completion. Events are sent until
	// Done or Err, then the channel is closed. Cancelling ctx stops it.
	ChatStream(ctx context.Context, model string, messages []Message) <-chan StreamEvent
	// DisplayName is the model id as the TUI shows it. API calls keep the
	// full id.
	DisplayName(id string) string
	// SameModel reports whether two model ids name the same model.
	SameModel(a, b string) bool
}

// Loader loads a model into memory ahead of the first request (CapLoad).
type Loader interface {
	Warm(ctx context.Context, model string) error
}

// Unloader frees every loaded model that is not serving a request
// (CapUnload). It returns how many were unloaded.
type Unloader interface {
	UnloadAll(ctx context.Context) (int, error)
}

// Configurer sets a model's context size and runtime flags for its next
// load (CapConfigure). It returns ErrRunnerBusy when the model is serving
// a request and cannot change.
type Configurer interface {
	Configure(ctx context.Context, req ConfigureRequest) error
	// ConfigureCommand is an equivalent shell command for display, or ""
	// when there is none.
	ConfigureCommand(req ConfigureRequest) string
}

// ContextReader reports the runtime configurations the backend holds,
// filtered to model when it is not empty (CapReadCtx).
type ContextReader interface {
	Configs(ctx context.Context, model string) ([]ModelConfig, error)
}

// RunnerLister lists the models the backend has loaded (CapRunning).
type RunnerLister interface {
	Running(ctx context.Context) ([]Runner, error)
}

// Puller downloads a model into the backend's store (CapPull).
type Puller interface {
	Pull(ctx context.Context, ref string, fn func(PullProgress)) error
}

// Detecting is a backend whose features depend on what it finds on the
// server, such as a llama.cpp server in router or single-model mode. Its
// Caps may grow or shrink after a call to the server; MaxCaps is every
// feature it could report. Config narrows against MaxCaps.
type Detecting interface {
	MaxCaps() Caps
}

// MaxCaps is every feature b could offer: MaxCaps for a Detecting backend,
// Caps for any other. Zero for nil.
func MaxCaps(b Backend) Caps {
	if b == nil {
		return 0
	}
	if d, ok := b.(Detecting); ok {
		return d.MaxCaps()
	}
	return b.Caps()
}

// Caps is a set of backend features.
type Caps uint32

const (
	// CapChat streams chat completions.
	CapChat Caps = 1 << iota
	// CapListModels lists the models the backend can serve.
	CapListModels
	// CapLoad loads a model ahead of the first request (Loader).
	CapLoad
	// CapUnload frees loaded models (Unloader).
	CapUnload
	// CapConfigure sets context size and runtime flags (Configurer).
	CapConfigure
	// CapReadCtx reports the configured context size (ContextReader).
	CapReadCtx
	// CapRunning lists loaded models and whether they are busy (RunnerLister).
	CapRunning
	// CapPull downloads models (Puller).
	CapPull
	// CapLocalResources means the backend runs on the host of this
	// process, so the host's GPU and memory figures describe it and the
	// memory check before a load applies.
	CapLocalResources
)

var capNames = []struct {
	c    Caps
	name string
}{
	{CapChat, "chat"},
	{CapListModels, "list"},
	{CapLoad, "load"},
	{CapUnload, "unload"},
	{CapConfigure, "configure"},
	{CapReadCtx, "read-ctx"},
	{CapRunning, "running"},
	{CapPull, "pull"},
	{CapLocalResources, "local"},
}

// Has reports whether every feature in want is in c.
func (c Caps) Has(want Caps) bool { return c&want == want }

// String lists the features, for logs: "chat,list,load".
func (c Caps) String() string {
	var parts []string
	for _, n := range capNames {
		if c.Has(n.c) {
			parts = append(parts, n.name)
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ",")
}

// Has reports whether b is set and offers every feature in want.
func Has(b Backend, want Caps) bool {
	return b != nil && b.Caps().Has(want)
}

// optional returns b as T when b reports want and implements T.
func optional[T any](b Backend, want Caps) (T, bool) {
	var zero T
	if !Has(b, want) {
		return zero, false
	}
	v, ok := any(b).(T)
	if !ok {
		return zero, false
	}
	return v, true
}

// LoaderOf returns b's Loader when b offers CapLoad.
func LoaderOf(b Backend) (Loader, bool) { return optional[Loader](b, CapLoad) }

// UnloaderOf returns b's Unloader when b offers CapUnload.
func UnloaderOf(b Backend) (Unloader, bool) { return optional[Unloader](b, CapUnload) }

// ConfigurerOf returns b's Configurer when b offers CapConfigure.
func ConfigurerOf(b Backend) (Configurer, bool) { return optional[Configurer](b, CapConfigure) }

// ContextReaderOf returns b's ContextReader when b offers CapReadCtx.
func ContextReaderOf(b Backend) (ContextReader, bool) {
	return optional[ContextReader](b, CapReadCtx)
}

// RunnerListerOf returns b's RunnerLister when b offers CapRunning.
func RunnerListerOf(b Backend) (RunnerLister, bool) {
	return optional[RunnerLister](b, CapRunning)
}

// PullerOf returns b's Puller when b offers CapPull.
func PullerOf(b Backend) (Puller, bool) { return optional[Puller](b, CapPull) }

// DisplayName is b.DisplayName(id), or id unchanged when b is nil.
func DisplayName(b Backend, id string) string {
	if b == nil {
		return strings.TrimSpace(id)
	}
	return b.DisplayName(id)
}
