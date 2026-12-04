package backend

import (
	"context"
	"testing"
)

// chatOnly implements only the core interface.
type chatOnly struct{ caps Caps }

func (c chatOnly) Kind() string                              { return "chat-only" }
func (c chatOnly) Caps() Caps                                { return c.caps }
func (chatOnly) ListModels(context.Context) ([]Model, error) { return nil, nil }
func (chatOnly) ChatStream(context.Context, string, []Message) <-chan StreamEvent {
	ch := make(chan StreamEvent)
	close(ch)
	return ch
}
func (chatOnly) DisplayName(id string) string { return "name:" + id }
func (chatOnly) SameModel(a, b string) bool   { return a == b }

// loader implements Loader on top of the core interface.
type loader struct{ chatOnly }

func (loader) Warm(context.Context, string) error { return nil }

func TestCapsHasAndString(t *testing.T) {
	c := CapChat | CapLoad
	if !c.Has(CapChat) || !c.Has(CapChat|CapLoad) || c.Has(CapUnload) || c.Has(CapChat|CapUnload) {
		t.Fatalf("Has wrong for %v", c)
	}
	if got := c.String(); got != "chat,load" {
		t.Fatalf("String %q", got)
	}
	if got := Caps(0).String(); got != "none" {
		t.Fatalf("zero String %q", got)
	}
	all := CapChat | CapListModels | CapLoad | CapUnload | CapConfigure | CapReadCtx | CapRunning | CapPull | CapLocalResources
	if got := all.String(); got != "chat,list,load,unload,configure,read-ctx,running,pull,local" {
		t.Fatalf("all String %q", got)
	}
}

func TestOptionalNeedsCapAndInterface(t *testing.T) {
	if Has(nil, CapChat) {
		t.Fatal("nil backend has caps")
	}
	if _, ok := LoaderOf(nil); ok {
		t.Fatal("nil backend loads")
	}
	// Reports the cap but does not implement the interface.
	if _, ok := LoaderOf(chatOnly{caps: CapChat | CapLoad}); ok {
		t.Fatal("loader without Warm")
	}
	// Implements the interface but does not report the cap.
	if _, ok := LoaderOf(loader{chatOnly{caps: CapChat}}); ok {
		t.Fatal("loader without CapLoad")
	}
	if _, ok := LoaderOf(loader{chatOnly{caps: CapChat | CapLoad}}); !ok {
		t.Fatal("loader with cap and interface not found")
	}
	b := chatOnly{caps: CapChat | CapUnload | CapConfigure | CapReadCtx | CapRunning | CapPull}
	if _, ok := UnloaderOf(b); ok {
		t.Fatal("UnloaderOf")
	}
	if _, ok := ConfigurerOf(b); ok {
		t.Fatal("ConfigurerOf")
	}
	if _, ok := ContextReaderOf(b); ok {
		t.Fatal("ContextReaderOf")
	}
	if _, ok := RunnerListerOf(b); ok {
		t.Fatal("RunnerListerOf")
	}
	if _, ok := PullerOf(b); ok {
		t.Fatal("PullerOf")
	}
}

func TestDisplayNameHelper(t *testing.T) {
	if got := DisplayName(nil, "  a/b  "); got != "a/b" {
		t.Fatalf("nil %q", got)
	}
	if got := DisplayName(chatOnly{}, "a"); got != "name:a" {
		t.Fatalf("backend %q", got)
	}
}

func TestNarrowRemovesCapsAndKeepsOptionalInterfaces(t *testing.T) {
	full := loaderUnloader{loader{chatOnly{caps: CapChat | CapLoad | CapUnload | CapLocalResources}}}
	if got := Narrow(full, 0); got != Backend(full) {
		t.Fatal("Narrow with nothing to drop must return the backend itself")
	}
	if got := Narrow(full, CapPull); got != Backend(full) {
		t.Fatal("dropping a feature the backend lacks must return the backend itself")
	}
	n := Narrow(full, CapUnload|CapLocalResources)
	if n.Caps().Has(CapUnload) || n.Caps().Has(CapLocalResources) || !n.Caps().Has(CapLoad) {
		t.Fatalf("caps %v", n.Caps())
	}
	if n.Kind() != "chat-only" || n.DisplayName("a") != "name:a" {
		t.Fatal("core methods must pass through")
	}
	if _, ok := UnloaderOf(n); ok {
		t.Fatal("unload reachable after Narrow")
	}
	l, ok := LoaderOf(n)
	if !ok {
		t.Fatal("load lost after Narrow")
	}
	if err := l.Warm(context.Background(), "m"); err != nil {
		t.Fatal(err)
	}
	if Unwrap(n) != Backend(full) || Unwrap(full) != Backend(full) {
		t.Fatal("Unwrap")
	}
	// Narrowing twice only ever removes.
	if nn := Narrow(n, CapLoad); nn.Caps().Has(CapLoad) || Unwrap(nn) != Backend(full) {
		t.Fatalf("double narrow: %v", nn.Caps())
	}
}

func TestNarrowedCallsWithoutImplementationFail(t *testing.T) {
	n := Narrow(chatOnly{caps: CapChat | CapLoad}, CapLoad).(*narrowed)
	ctx := context.Background()
	if err := n.Warm(ctx, "m"); err != ErrNotOffered {
		t.Fatalf("Warm %v", err)
	}
	if _, err := n.UnloadAll(ctx); err != ErrNotOffered {
		t.Fatalf("UnloadAll %v", err)
	}
	if err := n.Configure(ctx, ConfigureRequest{}); err != ErrNotOffered {
		t.Fatalf("Configure %v", err)
	}
	if n.ConfigureCommand(ConfigureRequest{}) != "" {
		t.Fatal("ConfigureCommand")
	}
	if _, err := n.Configs(ctx, "m"); err != ErrNotOffered {
		t.Fatalf("Configs %v", err)
	}
	if _, err := n.Running(ctx); err != ErrNotOffered {
		t.Fatalf("Running %v", err)
	}
	if err := n.Pull(ctx, "m", nil); err != ErrNotOffered {
		t.Fatalf("Pull %v", err)
	}
}

// loaderUnloader adds Unloader to loader.
type loaderUnloader struct{ loader }

func (loaderUnloader) UnloadAll(context.Context) (int, error) { return 1, nil }
