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
	if !m.cfg.ConfiguresDMR() {
		return false
	}
	return m.backend == nil || backend.Has(m.backend, backend.CapConfigure)
}

// canUnload reports whether the backend can free loaded models.
func (m *Model) canUnload() bool {
	return backend.Has(m.backend, backend.CapUnload)
}
