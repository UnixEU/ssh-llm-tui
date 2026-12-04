package registry

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
)

// HealthTTL is how long a probe result is reused.
const HealthTTL = 30 * time.Second

// HealthState is the colour of the health dot.
type HealthState int

const (
	// HealthUnknown means no probe or call has finished yet.
	HealthUnknown HealthState = iota
	// HealthOK means the last probe or call succeeded.
	HealthOK
	// HealthDown means the last probe or call failed.
	HealthDown
)

// String is a short word for logs and tests.
func (s HealthState) String() string {
	switch s {
	case HealthOK:
		return "ok"
	case HealthDown:
		return "down"
	}
	return "unknown"
}

// Health is the last known state of a backend. It never holds a response
// body: Err is the error text, which the backends already trim.
type Health struct {
	State HealthState
	// Models is the number of models from the last list, -1 if unknown.
	Models int
	// Detail describes the server, such as "llama.cpp router, build b1".
	Detail string
	Err    string
	At     time.Time
}

type healthState struct {
	mu      sync.Mutex
	h       Health
	probing bool
	timeout time.Duration
	sem     chan struct{}
	now     func() time.Time
}

func (s *healthState) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// Health returns the last known state.
func (e *Entry) Health() Health {
	e.health.mu.Lock()
	defer e.health.mu.Unlock()
	h := e.health.h
	if h.At.IsZero() {
		h.Models = -1
	}
	return h
}

// Type is the backend kind now. For type auto it changes from "auto" to
// the kind found by the first successful probe.
func (e *Entry) Type() string {
	if e.Backend == nil {
		return e.Kind
	}
	return e.Backend.Kind()
}

// Describe is a short description of the server, from the backend when it
// can say more than its kind.
func (e *Entry) Describe() string { return Describe(e.Backend) }

// Describe names b's server: its own description when it has one, such as
// the llama.cpp mode and build, otherwise its kind.
func Describe(b backend.Backend) string {
	if b == nil {
		return ""
	}
	if d, ok := backend.Unwrap(b).(interface{ Describe() string }); ok {
		return d.Describe()
	}
	return b.Kind()
}

// Probe lists the backend's models to check that it answers, and records
// the result. A result younger than HealthTTL is reused unless force is
// set. Only one probe per backend runs at a time, and at most maxProbes
// across the server; a caller that would wait gets the last result.
func (e *Entry) Probe(ctx context.Context, force bool) Health {
	s := &e.health
	s.mu.Lock()
	fresh := !s.h.At.IsZero() && s.clock().Sub(s.h.At) < HealthTTL
	if (fresh && !force) || s.probing {
		h := s.h
		s.mu.Unlock()
		return h
	}
	s.probing = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.probing = false
		s.mu.Unlock()
	}()

	if s.sem != nil {
		select {
		case s.sem <- struct{}{}:
			defer func() { <-s.sem }()
		case <-ctx.Done():
			return e.Health()
		}
	}
	t := s.timeout
	if t <= 0 {
		t = 5 * time.Second
	}
	pctx, cancel := context.WithTimeout(ctx, t)
	defer cancel()
	models, err := e.Backend.ListModels(pctx)
	if err != nil && ctx.Err() != nil {
		// The caller went away; that says nothing about the server.
		return e.Health()
	}
	e.Observe(err, len(models))
	return e.Health()
}

// Observe records the outcome of a real call: a model list or a chat. A
// failure turns the dot red until the next success. models is the list
// length, or -1 to keep the last count. A cancelled call is ignored.
func (e *Entry) Observe(err error, models int) {
	if errors.Is(err, context.Canceled) {
		return
	}
	s := &e.health
	s.mu.Lock()
	defer s.mu.Unlock()
	h := Health{At: s.clock(), Models: s.h.Models, Detail: Describe(e.Backend)}
	if s.h.At.IsZero() {
		h.Models = -1
	}
	if err != nil {
		h.State = HealthDown
		h.Err = summarize(err)
	} else {
		h.State = HealthOK
		if models >= 0 {
			h.Models = models
		}
	}
	s.h = h
}

// summarize is a short cause for the picker, never a response body.
func summarize(err error) string {
	var he *backend.HTTPError
	if errors.As(err, &he) {
		// The status says enough; the body may be anything.
		return fmt.Sprintf("HTTP %d from %s", he.Status, he.Path)
	}
	if r := backend.Diagnose(err); r.Summary != "" {
		return r.Summary
	}
	msg := strings.Join(strings.Fields(err.Error()), " ")
	if len(msg) > 120 {
		msg = msg[:120] + "…"
	}
	return msg
}
