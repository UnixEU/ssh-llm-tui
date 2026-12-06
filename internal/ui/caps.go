package ui

import (
	"errors"
	"strings"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
)

// errNoBackend is returned by every request when the session has no backend.
var errNoBackend = errors.New("no backend is configured")

// displayName is a model id as the backend shows it.
func (m *Model) displayName(id string) string {
	return backend.DisplayName(m.backend, id)
}

// sameModel reports whether two model ids name the same model. Without a
// backend the ids must match exactly, ignoring case.
func (m *Model) sameModel(a, b string) bool {
	if m.backend == nil {
		return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
	}
	return m.backend.SameModel(a, b)
}

// configures reports whether selecting a model goes through the setup flow
// (context and target pickers, memory check, runtime configuration). The
// config must ask for it and the backend must be able to apply it.
func (m *Model) configures() bool {
	if !m.cfg.ConfiguresBackend() {
		return false
	}
	return m.backend == nil || backend.Has(m.backend, backend.CapConfigure)
}

// localResources reports whether the backend runs on this host, so the host
// GPU and memory figures describe it. Without a backend the host is assumed.
func (m *Model) localResources() bool {
	return m.backend == nil || backend.Has(m.backend, backend.CapLocalResources)
}

// fitOn reports whether the memory check runs before a load.
func (m *Model) fitOn() bool {
	return m.cfg.FitOn() && m.localResources()
}

// backendLabel names the server in screen text.
func (m *Model) backendLabel() string {
	switch {
	case m.backend != nil && m.backend.Kind() == "dmr":
		return "Docker Model Runner"
	case m.backName != "":
		return m.backName
	default:
		return "the model server"
	}
}

// backendURL is the address shown when the model list fails.
func (m *Model) backendURL() string {
	if m.entry != nil {
		return m.entry.URL
	}
	if m.backName != "" {
		if b, ok := m.cfg.Backend(m.backName); ok {
			return b.URL
		}
	}
	return m.cfg.DefaultBackendConfig().URL
}

// canUnload reports whether the backend can free loaded models.
func (m *Model) canUnload() bool {
	return m.mayUnload() && backend.Has(m.backend, backend.CapUnload)
}

func (m *Model) mayUnload() bool { return m.account == nil || m.account.AllowUnload }
