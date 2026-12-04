package auto

import (
	"context"
	"errors"
	"testing"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
	"github.com/UnixEU/ssh-llm-tui/internal/backend/detect"
)

type inner struct{ caps backend.Caps }

func (i *inner) Kind() string       { return "llamacpp" }
func (i *inner) Caps() backend.Caps { return i.caps }
func (i *inner) ListModels(context.Context) ([]backend.Model, error) {
	return []backend.Model{{ID: "m"}}, nil
}
func (i *inner) ChatStream(context.Context, string, []backend.Message) <-chan backend.StreamEvent {
	ch := make(chan backend.StreamEvent, 1)
	ch <- backend.StreamEvent{Done: true}
	close(ch)
	return ch
}
func (i *inner) DisplayName(id string) string                      { return "shown-" + id }
func (i *inner) SameModel(a, b string) bool                        { return a == b }
func (i *inner) UnloadAll(context.Context) (int, error)            { return 3, nil }
func (i *inner) Warm(context.Context, string) error                { return nil }
func (i *inner) Describe() string                                  { return "llama.cpp router, build b1" }
func (i *inner) Running(context.Context) ([]backend.Runner, error) { return nil, nil }

func TestDetectsOnFirstUseAndRetriesAfterFailure(t *testing.T) {
	calls := 0
	fail := true
	b := New(func(context.Context) (detect.Result, error) {
		calls++
		if fail {
			return detect.Result{}, errors.New("connection refused")
		}
		return detect.Result{Kind: "llamacpp", URL: "http://127.0.0.1:1", Detail: "llama.cpp router"}, nil
	}, func(detect.Result) (backend.Backend, error) {
		return &inner{caps: backend.CapChat | backend.CapListModels | backend.CapUnload | backend.CapPull}, nil
	})
	if b.Kind() != Kind || b.Caps() != backend.CapChat|backend.CapListModels {
		t.Fatalf("before probe: %s %v", b.Kind(), b.Caps())
	}
	if _, ok := backend.UnloaderOf(b); ok {
		t.Fatal("unload offered before the probe")
	}
	if _, err := b.ListModels(context.Background()); err == nil {
		t.Fatal("list succeeded while the probe fails")
	}
	ev := <-b.ChatStream(context.Background(), "m", nil)
	if ev.Err == nil {
		t.Fatal("chat succeeded while the probe fails")
	}
	fail = false
	models, err := b.ListModels(context.Background())
	if err != nil || len(models) != 1 {
		t.Fatalf("list %v %v", models, err)
	}
	if b.Kind() != "llamacpp" || b.Describe() != "llama.cpp router, build b1" || b.DisplayName("x") != "shown-x" {
		t.Fatalf("after probe: %s %q %q", b.Kind(), b.Describe(), b.DisplayName("x"))
	}
	if b.Caps().Has(backend.CapPull) || !b.Caps().Has(backend.CapUnload) {
		t.Fatalf("caps %v", b.Caps())
	}
	if n, err := b.UnloadAll(context.Background()); n != 3 || err != nil {
		t.Fatalf("unload %d %v", n, err)
	}
	_, _ = b.ListModels(context.Background())
	if calls != 3 {
		t.Fatalf("probe ran %d times, want 3 (two failures, one success, then cached)", calls)
	}
	if r, ok := b.Found(); !ok || r.Kind != "llamacpp" {
		t.Fatalf("found %+v %v", r, ok)
	}
}

func TestNarrowAgainstMaxCaps(t *testing.T) {
	b := New(func(context.Context) (detect.Result, error) {
		return detect.Result{Kind: "llamacpp"}, nil
	}, func(detect.Result) (backend.Backend, error) {
		return &inner{caps: backend.CapChat | backend.CapListModels | backend.CapUnload}, nil
	})
	n := backend.Narrow(b, backend.CapUnload)
	_, _ = n.ListModels(context.Background())
	if n.Caps().Has(backend.CapUnload) {
		t.Fatal("narrowed unload came back after detection")
	}
	if !backend.MaxCaps(b).Has(backend.CapUnload) || backend.MaxCaps(b).Has(backend.CapPull) {
		t.Fatalf("max caps %v", backend.MaxCaps(b))
	}
}
