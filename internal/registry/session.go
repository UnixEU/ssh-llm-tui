package registry

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
	"github.com/UnixEU/ssh-llm-tui/internal/backend/detect"
	"github.com/UnixEU/ssh-llm-tui/internal/config"
	"github.com/UnixEU/ssh-llm-tui/internal/fit"
	"github.com/UnixEU/ssh-llm-tui/internal/gpu"
	"github.com/UnixEU/ssh-llm-tui/internal/netguard"
	"github.com/UnixEU/ssh-llm-tui/internal/secret"
	"github.com/UnixEU/ssh-llm-tui/internal/session"
)

// MaxCustom is how many custom URLs one session may hold.
const MaxCustom = 4

// Custom URL types a user may pick. Auto is the default.
var CustomTypes = []string{config.TypeAuto, config.TypeDMR, config.TypeLlamaCpp, config.TypeOpenAI}

// ErrCustomOff is returned when the policy does not allow custom URLs.
var ErrCustomOff = errors.New("custom URLs are turned off on this server")

// Session is one SSH session's view of the registry: the backend it is
// bound to and the custom URLs it added. Binding moves the session from
// one backend's session count to the other's, so the last session to
// leave a backend unloads it, and only when its manage_lifecycle allows.
// Custom URLs live in memory and end with the session.
type Session struct {
	r *Registry

	mu     sync.Mutex
	cur    *Entry
	custom []*Entry
	seq    int
	closed bool
}

// NewSession starts a session on the default backend.
func (r *Registry) NewSession() *Session {
	s := &Session{r: r, cur: r.def}
	r.def.Tracker.Enter()
	return s
}

// Policy is the custom URL policy, with test hooks from Options.
func (r *Registry) Policy() netguard.Policy {
	p := r.cfg.BackendPolicy.Policy()
	if r.opts.Guard != nil {
		p = r.opts.Guard(p)
	}
	return p
}

// CustomOn reports whether users may add custom URLs.
func (s *Session) CustomOn() bool { return s.r.Policy().Enabled() }

// Current is the backend the session uses.
func (s *Session) Current() *Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur
}

// Entries lists the admin backends, then this session's custom URLs.
func (s *Session) Entries() []*Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.r.All()
	return append(out, s.custom...)
}

// Bind moves the session to e, which must be an admin backend or one of
// this session's custom URLs. The old backend's count drops, which unloads
// it in the background only when this was its last session and it may
// unload.
func (s *Session) Bind(e *Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("the session has ended")
	}
	if !s.owns(e) {
		return fmt.Errorf("backend %q is not available to this session", e.Name)
	}
	if e == s.cur {
		return nil
	}
	e.Tracker.Enter()
	s.cur.Tracker.Leave()
	s.cur = e
	return nil
}

func (s *Session) owns(e *Entry) bool {
	if e == nil {
		return false
	}
	if g, ok := s.r.Get(e.Name); ok && g == e {
		return true
	}
	for _, c := range s.custom {
		if c == e {
			return true
		}
	}
	return false
}

// Close ends the session: it leaves the bound backend and drops the custom
// URLs. Safe to call more than once.
func (s *Session) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	s.cur.Tracker.Leave()
	s.custom = nil
}

// AddCustom checks raw against the policy, probes it and adds it to this
// session. typ is auto (or empty), dmr, llamacpp or openai. The session is
// not moved to it; call Bind after showing the result.
func (s *Session) AddCustom(ctx context.Context, raw, typ string) (*Entry, error) {
	s.mu.Lock()
	full := len(s.custom) >= MaxCustom
	s.seq++
	name := fmt.Sprintf("custom-%d", s.seq)
	s.mu.Unlock()
	if full {
		return nil, fmt.Errorf("a session holds at most %d custom URLs; remove one first", MaxCustom)
	}
	e, err := s.r.newCustom(ctx, name, raw, typ)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("the session has ended")
	}
	s.custom = append(s.custom, e)
	return e, nil
}

// ReplaceCustom probes a new URL or type for a custom entry and swaps it
// in, keeping its place. A session bound to the old entry moves to the new
// one.
func (s *Session) ReplaceCustom(ctx context.Context, old *Entry, raw, typ string) (*Entry, error) {
	if old == nil || !old.Custom || !s.ownsLocked(old) {
		return nil, errors.New("only custom URLs can be edited")
	}
	e, err := s.r.newCustom(ctx, old.Name, raw, typ)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, c := range s.custom {
		if c != old {
			continue
		}
		s.custom[i] = e
		if s.cur == old {
			e.Tracker.Enter()
			old.Tracker.Leave()
			s.cur = e
		}
		return e, nil
	}
	return nil, errors.New("the custom URL was removed")
}

func (s *Session) ownsLocked(e *Entry) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.owns(e)
}

// RemoveCustom drops a custom entry. A session bound to it moves back to
// the default backend first.
func (s *Session) RemoveCustom(e *Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e == nil || !e.Custom {
		return errors.New("only custom URLs can be removed")
	}
	for i, c := range s.custom {
		if c != e {
			continue
		}
		if s.cur == e {
			s.r.def.Tracker.Enter()
			e.Tracker.Leave()
			s.cur = s.r.def
		}
		s.custom = append(s.custom[:i], s.custom[i+1:]...)
		return nil
	}
	return errors.New("the custom URL was already removed")
}

// newCustom builds a keyless backend for a user URL. Every request goes
// through the dial guard, ignores proxy variables and may not be
// redirected to another host. The probe runs before it is returned.
func (r *Registry) newCustom(ctx context.Context, name, raw, typ string) (*Entry, error) {
	pol := r.Policy()
	if !pol.Enabled() {
		return nil, ErrCustomOff
	}
	typ = strings.ToLower(strings.TrimSpace(typ))
	if typ == "" {
		typ = config.TypeAuto
	}
	known := false
	for _, t := range CustomTypes {
		known = known || t == typ
	}
	if !known {
		return nil, fmt.Errorf("type %q must be one of %s", typ, strings.Join(CustomTypes, ", "))
	}
	u, err := pol.CheckURL(raw)
	if err != nil {
		return nil, err
	}
	hc := pol.Client()
	select {
	case r.probes <- struct{}{}:
		defer func() { <-r.probes }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	timeout := r.cfg.BackendPolicy.Timeout()
	clean := strings.TrimRight(u.String(), "/")
	found := detect.Result{Kind: typ, URL: clean, Models: -1}
	if typ == config.TypeAuto {
		found, err = detect.Probe(ctx, detect.Options{URL: clean, HTTP: hc, Timeout: timeout})
		if err != nil {
			return nil, err
		}
	}
	req, warm := customTimeouts(r.cfg)
	bc := config.Backend{
		Name:           name,
		Type:           found.Kind,
		URL:            found.URL,
		RequestTimeout: req,
		WarmTimeout:    warm,
	}
	be, err := makeKind(found.Kind, bc, r.cfg, hc)
	if err != nil {
		return nil, err
	}
	// Nothing a custom URL does may unload models other people use, read
	// this host's memory figures, or pull.
	be = backend.Narrow(be, backend.CapUnload|backend.CapLocalResources|backend.CapPull)
	e := &Entry{
		Name:     name,
		Kind:     found.Kind,
		URL:      secret.RedactURL(found.URL),
		Backend:  be,
		Gate:     gpu.New(),
		Resolver: fit.NewResolver(nil),
		Custom:   true,
		health:   healthState{timeout: timeout},
	}
	e.Tracker = session.New(session.Options{Gate: e.Gate, Log: r.opts.Log})
	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	models, err := be.ListModels(pctx)
	if err != nil {
		return nil, fmt.Errorf("%s answered as %s, but the model list failed: %w", e.URL, found.Kind, err)
	}
	e.Observe(nil, len(models))
	if r.opts.Log != nil {
		r.opts.Log.Printf("session added %s (%s) at %s", name, found.Kind, u.Host)
	}
	return e, nil
}

// customTimeouts are the request and warm timeouts of a custom URL: the
// dmr.* values, or fixed ones when those are unset.
func customTimeouts(cfg config.Config) (config.Duration, config.Duration) {
	req, warm := cfg.DMR.RequestTimeout, cfg.DMR.WarmTimeout
	if req <= 0 {
		req = config.Duration(60 * time.Second)
	}
	if warm <= 0 {
		warm = config.Duration(10 * time.Minute)
	}
	return req, warm
}
