package backend

import (
	"context"
	"errors"
)

// ErrNotOffered is returned by a narrowed backend when a call needs a
// feature the wrapped backend does not implement.
var ErrNotOffered = errors.New("the backend does not offer this feature")

// Narrow returns b with the features in drop removed from Caps. Config uses
// it to turn off what the backend could do, such as unloading models on a
// shared server. The result still implements every optional interface, but
// callers only reach one through its capability, which is now off. The
// drop applies to whatever the backend reports later too, so a Detecting
// backend that finds more features on the server stays narrowed.
// With nothing to drop, b is returned unchanged.
func Narrow(b Backend, drop Caps) Backend {
	if b == nil {
		return nil
	}
	if n, ok := b.(*narrowed); ok {
		return &narrowed{Backend: n.Backend, drop: n.drop | drop}
	}
	if MaxCaps(b)&drop == 0 {
		return b
	}
	return &narrowed{Backend: b, drop: drop}
}

// Unwrap returns the backend behind Narrow, or b itself.
func Unwrap(b Backend) Backend {
	if n, ok := b.(*narrowed); ok {
		return n.Backend
	}
	return b
}

type narrowed struct {
	Backend
	drop Caps
}

func (n *narrowed) Caps() Caps { return n.Backend.Caps() &^ n.drop }

// MaxCaps is the wrapped backend's MaxCaps without the dropped features.
func (n *narrowed) MaxCaps() Caps { return MaxCaps(n.Backend) &^ n.drop }

func (n *narrowed) Warm(ctx context.Context, model string) error {
	if l, ok := n.Backend.(Loader); ok {
		return l.Warm(ctx, model)
	}
	return ErrNotOffered
}

func (n *narrowed) UnloadAll(ctx context.Context) (int, error) {
	if u, ok := n.Backend.(Unloader); ok {
		return u.UnloadAll(ctx)
	}
	return 0, ErrNotOffered
}

func (n *narrowed) Configure(ctx context.Context, req ConfigureRequest) error {
	if c, ok := n.Backend.(Configurer); ok {
		return c.Configure(ctx, req)
	}
	return ErrNotOffered
}

func (n *narrowed) ConfigureCommand(req ConfigureRequest) string {
	if c, ok := n.Backend.(Configurer); ok {
		return c.ConfigureCommand(req)
	}
	return ""
}

func (n *narrowed) Configs(ctx context.Context, model string) ([]ModelConfig, error) {
	if c, ok := n.Backend.(ContextReader); ok {
		return c.Configs(ctx, model)
	}
	return nil, ErrNotOffered
}

func (n *narrowed) Running(ctx context.Context) ([]Runner, error) {
	if r, ok := n.Backend.(RunnerLister); ok {
		return r.Running(ctx)
	}
	return nil, ErrNotOffered
}

func (n *narrowed) Pull(ctx context.Context, ref string, fn func(PullProgress)) error {
	if p, ok := n.Backend.(Puller); ok {
		return p.Pull(ctx, ref, fn)
	}
	return ErrNotOffered
}
