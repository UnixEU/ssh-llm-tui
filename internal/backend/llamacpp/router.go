package llamacpp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
	"github.com/UnixEU/ssh-llm-tui/internal/backend/httpx"
)

// routerModels is GET /models on a router.
func (c *Client) routerModels(ctx context.Context) ([]modelEntry, error) {
	var list struct {
		Data []modelEntry `json:"data"`
	}
	if err := c.getJSON(ctx, "list models", pathModels, &list); err != nil {
		return nil, err
	}
	return list.Data, nil
}

// find returns the router entry for model, by id or alias.
func (c *Client) find(ctx context.Context, model string) (modelEntry, bool, error) {
	entries, err := c.routerModels(ctx)
	if err != nil {
		return modelEntry{}, false, err
	}
	for _, e := range entries {
		if e.names(model) {
			return e, true, nil
		}
	}
	return modelEntry{}, false, nil
}

// Warm loads model on a router and waits until it is ready. A model that
// is already running is not loaded again and is not counted as this app's.
// A single-model server has its model loaded already, so Warm returns nil.
func (c *Client) Warm(ctx context.Context, model string) error {
	if c.Mode() != ModeRouter {
		return nil
	}
	ctx, cancel := httpx.WithTimeout(ctx, c.warmTimeout)
	defer cancel()
	_, err := c.postJSON(ctx, "load model", pathLoad, map[string]string{"model": model})
	switch {
	case err == nil:
		c.own(model, true)
	case alreadyRunning(err):
		// Someone else loaded it; it is not ours to unload.
	case isStatus(err, http.StatusNotFound):
		return notFound(model, err)
	default:
		return err
	}
	return c.waitLoaded(ctx, model)
}

// waitLoaded polls GET /models until model is loaded, or reports why not.
func (c *Client) waitLoaded(ctx context.Context, model string) error {
	t := time.NewTicker(c.poll)
	defer t.Stop()
	state := statusLoading
	timedOut := func() error {
		if errors.Is(ctx.Err(), context.Canceled) {
			return ctx.Err()
		}
		return &backend.ClassifiedError{
			Kind: kindName, Cause: backend.CauseTimeout,
			Summary: "the model did not finish loading in time",
			Err:     fmt.Errorf("load model: %q is still %s: %w", model, state, ctx.Err()),
		}
	}
	for {
		e, ok, err := c.find(ctx, model)
		if err != nil {
			if ctx.Err() != nil {
				return timedOut()
			}
			return err
		}
		if s := e.state(); s != "" {
			state = s
		}
		if !ok {
			return notFound(model, fmt.Errorf("load model: the router no longer lists %q", model))
		}
		switch {
		case e.state() == statusLoaded || e.state() == statusSleeping:
			return nil
		case e.failed():
			c.own(model, false)
			return &backend.ClassifiedError{
				Kind: kindName, Cause: backend.CauseLoadFailed,
				Summary: "the server could not load the model",
				Err:     fmt.Errorf("load model: llama.cpp could not load %q (exit code %d); the reason is in the server's log", model, e.Status.ExitCode),
			}
		case e.state() == statusUnloaded:
			c.own(model, false)
			return &backend.ClassifiedError{
				Kind: kindName, Cause: backend.CauseLoadFailed,
				Summary: "the server unloaded the model before it was ready",
				Err:     fmt.Errorf("load model: %q was unloaded before it finished loading, for example to make room for another model", model),
			}
		}
		select {
		case <-ctx.Done():
			return timedOut()
		case <-t.C:
		}
	}
}

// UnloadAll unloads the router models this app loaded and that are idle.
// Models loaded by anyone else are left alone. It returns how many were
// unloaded.
func (c *Client) UnloadAll(ctx context.Context) (int, error) {
	if c.Mode() != ModeRouter {
		return 0, nil
	}
	mine := c.ownedModels()
	if len(mine) == 0 {
		return 0, nil
	}
	ctx, cancel := httpx.WithTimeout(ctx, c.requestTimeout)
	defer cancel()
	entries, err := c.routerModels(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, model := range mine {
		e, ok := entryFor(entries, model)
		if !ok || !e.running() {
			c.own(model, false)
			continue
		}
		if c.busy(ctx, model) {
			continue
		}
		_, err := c.postJSON(ctx, "unload model", pathUnload, map[string]string{"model": model})
		switch {
		case err == nil:
			n++
			c.own(model, false)
		case notRunning(err):
			c.own(model, false)
		default:
			errs = append(errs, err)
		}
	}
	return n, errors.Join(errs...)
}

// Running lists the router models that have a child process: loaded,
// loading or sleeping. InUse comes from the child's /slots when the server
// offers it.
func (c *Client) Running(ctx context.Context) ([]backend.Runner, error) {
	if c.Mode() != ModeRouter {
		return []backend.Runner{}, nil
	}
	ctx, cancel := httpx.WithTimeout(ctx, c.requestTimeout)
	defer cancel()
	entries, err := c.routerModels(ctx)
	if err != nil {
		return nil, err
	}
	out := []backend.Runner{}
	for _, e := range entries {
		if !e.running() {
			continue
		}
		r := backend.Runner{Backend: backendLabel, Model: e.ID, Mode: e.state(), Loading: e.state() == statusLoading}
		if e.state() == statusLoaded {
			r.InUse = c.busy(ctx, e.ID)
		}
		out = append(out, r)
	}
	return out, nil
}

// busy reports whether a slot of model's child is processing a request.
// Unknown (no /slots, or an error) counts as idle.
func (c *Client) busy(ctx context.Context, model string) bool {
	var slots []struct {
		IsProcessing bool `json:"is_processing"`
	}
	route := pathSlots + "?" + url.Values{"model": {model}, "autoload": {"false"}}.Encode()
	if err := c.getJSON(ctx, "read slots", route, &slots); err != nil {
		return false
	}
	for _, s := range slots {
		if s.IsProcessing {
			return true
		}
	}
	return false
}

func entryFor(entries []modelEntry, model string) (modelEntry, bool) {
	for _, e := range entries {
		if e.names(model) {
			return e, true
		}
	}
	return modelEntry{}, false
}

func (c *Client) own(model string, yes bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if yes {
		c.owned[model] = true
	} else {
		delete(c.owned, model)
	}
}

func (c *Client) ownedModels() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, 0, len(c.owned))
	for m := range c.owned {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

func isStatus(err error, status int) bool {
	var he *backend.HTTPError
	return asHTTP(err, &he) && he.Status == status
}

func alreadyRunning(err error) bool {
	return isStatus(err, http.StatusBadRequest) && strings.Contains(strings.ToLower(errorMessage(err)), "already running")
}

func notRunning(err error) bool {
	return isStatus(err, http.StatusBadRequest) && strings.Contains(strings.ToLower(errorMessage(err)), "not running")
}

func notFound(model string, err error) error {
	return &backend.ClassifiedError{
		Kind: kindName, Cause: backend.CauseModelNotFound,
		Summary: fmt.Sprintf("the server does not know the model %q", model),
		Err:     err,
	}
}
