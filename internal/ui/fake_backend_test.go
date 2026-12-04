package ui

import (
	"context"
	"errors"
	"sync"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
	"github.com/UnixEU/ssh-llm-tui/internal/backend/dmr"
)

// errFakeOffline is what fakeBackend returns for every request.
var errFakeOffline = errors.New("fake backend: offline")

// fakeBackend is a backend for UI tests. It names models like DMR, offers
// only the capabilities in caps, records every call, and fails every
// request, so a test sees which features the UI tried to use.
type fakeBackend struct {
	caps backend.Caps
	kind string

	mu    sync.Mutex
	calls []string
}

// newFakeBackend offers caps. Zero caps means only chat and the model list.
func newFakeBackend(caps backend.Caps) *fakeBackend {
	return &fakeBackend{caps: caps | backend.CapChat | backend.CapListModels}
}

func (f *fakeBackend) record(call string) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
}

// called lists the recorded calls.
func (f *fakeBackend) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeBackend) Kind() string {
	if f.kind != "" {
		return f.kind
	}
	return "fake"
}
func (f *fakeBackend) Caps() backend.Caps { return f.caps }

func (f *fakeBackend) ListModels(context.Context) ([]backend.Model, error) {
	f.record("list")
	return []backend.Model{}, errFakeOffline
}

func (f *fakeBackend) ChatStream(context.Context, string, []backend.Message) <-chan backend.StreamEvent {
	f.record("chat")
	ch := make(chan backend.StreamEvent, 1)
	ch <- backend.StreamEvent{Err: errFakeOffline}
	close(ch)
	return ch
}

func (f *fakeBackend) DisplayName(id string) string { return dmr.DisplayName(id) }
func (f *fakeBackend) SameModel(a, b string) bool   { return dmr.SameModel(a, b) }

func (f *fakeBackend) Warm(context.Context, string) error {
	f.record("warm")
	return errFakeOffline
}

func (f *fakeBackend) UnloadAll(context.Context) (int, error) {
	f.record("unload")
	return 0, errFakeOffline
}

func (f *fakeBackend) Configure(context.Context, backend.ConfigureRequest) error {
	f.record("configure")
	return errFakeOffline
}

func (f *fakeBackend) ConfigureCommand(req backend.ConfigureRequest) string {
	return (&dmr.Client{}).ConfigureCommand(req)
}

func (f *fakeBackend) Configs(context.Context, string) ([]backend.ModelConfig, error) {
	f.record("configs")
	return nil, errFakeOffline
}

func (f *fakeBackend) Running(context.Context) ([]backend.Runner, error) {
	f.record("running")
	return nil, errFakeOffline
}

func (f *fakeBackend) Pull(context.Context, string, func(backend.PullProgress)) error {
	f.record("pull")
	return errFakeOffline
}

var (
	_ backend.Backend       = (*fakeBackend)(nil)
	_ backend.Loader        = (*fakeBackend)(nil)
	_ backend.Unloader      = (*fakeBackend)(nil)
	_ backend.Configurer    = (*fakeBackend)(nil)
	_ backend.ContextReader = (*fakeBackend)(nil)
	_ backend.RunnerLister  = (*fakeBackend)(nil)
	_ backend.Puller        = (*fakeBackend)(nil)
)
