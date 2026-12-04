package dmr

import (
	"testing"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
)

var (
	_ backend.Backend       = (*Client)(nil)
	_ backend.Loader        = (*Client)(nil)
	_ backend.Unloader      = (*Client)(nil)
	_ backend.Configurer    = (*Client)(nil)
	_ backend.ContextReader = (*Client)(nil)
	_ backend.RunnerLister  = (*Client)(nil)
	_ backend.Puller        = (*Client)(nil)
)

func TestClientOffersEveryCapability(t *testing.T) {
	c := testClient(t, "http://127.0.0.1:1")
	if c.Kind() != "dmr" {
		t.Fatalf("kind %q", c.Kind())
	}
	if got := c.Caps().String(); got != "chat,list,load,unload,configure,read-ctx,running,pull,local" {
		t.Fatalf("caps %s", got)
	}
	var be backend.Backend = c
	for name, ok := range map[string]bool{
		"loader":   func() bool { _, ok := backend.LoaderOf(be); return ok }(),
		"unloader": func() bool { _, ok := backend.UnloaderOf(be); return ok }(),
		"config":   func() bool { _, ok := backend.ConfigurerOf(be); return ok }(),
		"ctx":      func() bool { _, ok := backend.ContextReaderOf(be); return ok }(),
		"running":  func() bool { _, ok := backend.RunnerListerOf(be); return ok }(),
		"puller":   func() bool { _, ok := backend.PullerOf(be); return ok }(),
	} {
		if !ok {
			t.Fatalf("%s not offered", name)
		}
	}
}
