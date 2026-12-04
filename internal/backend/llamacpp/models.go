package llamacpp

import (
	"fmt"
	"strings"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
)

// modelEntry is one item of GET /v1/models (single) or GET /models
// (router). The router adds status, aliases and context_length, and merges
// the child's own entry, with meta, once the model is loaded.
type modelEntry struct {
	ID            string        `json:"id"`
	Aliases       []string      `json:"aliases"`
	OwnedBy       string        `json:"owned_by"`
	Status        *routerStatus `json:"status"`
	ContextLength int           `json:"context_length"`
	Meta          *modelMeta    `json:"meta"`
	Architecture  *modalities   `json:"architecture"`
}

// routerStatus is a router model's state. Value is one of downloading,
// incomplete, downloaded, unloaded, loading, loaded or sleeping. Failed
// and ExitCode are set when the last load ended with an error.
type routerStatus struct {
	Value    string `json:"value"`
	Failed   bool   `json:"failed"`
	ExitCode int    `json:"exit_code"`
}

type modelMeta struct {
	NCtx      int     `json:"n_ctx"`
	NCtxTrain int     `json:"n_ctx_train"`
	NParams   float64 `json:"n_params"`
	Size      float64 `json:"size"`
	FType     string  `json:"ftype"`
}

type modalities struct {
	Input []string `json:"input_modalities"`
}

func (m *modalities) takesImages() bool {
	for _, in := range m.Input {
		if strings.EqualFold(in, "image") {
			return true
		}
	}
	return false
}

// names reports whether id is this entry's id or one of its aliases.
func (e modelEntry) names(id string) bool {
	id = strings.TrimSpace(id)
	if e.ID == id {
		return true
	}
	for _, a := range e.Aliases {
		if a == id {
			return true
		}
	}
	return false
}

func (e modelEntry) state() string {
	if e.Status == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(e.Status.Value))
}

// running is loaded, loading or sleeping: a child process exists.
func (e modelEntry) running() bool {
	switch e.state() {
	case statusLoaded, statusLoading, statusSleeping:
		return true
	}
	return false
}

func (e modelEntry) failed() bool {
	return e.Status != nil && e.Status.Failed && e.state() == statusUnloaded
}

// base is the fields both modes share.
func (e modelEntry) base() backend.Model {
	m := backend.Model{ID: e.ID, OwnedBy: e.OwnedBy, ContextWindow: e.ContextLength}
	if e.Meta != nil {
		m.Parameters = formatCount(e.Meta.NParams)
		m.Quantization = strings.TrimSpace(e.Meta.FType)
		m.Size = formatBytes(e.Meta.Size)
		if m.ContextWindow == 0 {
			m.ContextWindow = e.Meta.NCtxTrain
		}
	}
	return m
}

// model is a router entry for the list. Downloads that are not finished
// cannot be used and are left out.
func (e modelEntry) model() (backend.Model, bool) {
	if strings.TrimSpace(e.ID) == "" {
		return backend.Model{}, false
	}
	switch e.state() {
	case "downloading", "incomplete":
		return backend.Model{}, false
	}
	m := e.base()
	// ContextWindow stays the trained maximum here: a router child may
	// load less, and Configs reads the real size once it is loaded.
	switch {
	case e.failed():
		m.State = "failed to load"
	case e.state() == statusLoaded, e.state() == statusLoading, e.state() == statusSleeping:
		m.State = e.state()
	}
	// The router fills architecture from the GGUF; it is exact once the
	// child has loaded and a guess before.
	if e.running() && e.state() != statusLoading && e.Architecture != nil {
		m.NoVision = !e.Architecture.takesImages()
	}
	return m, true
}

func formatCount(n float64) string {
	switch {
	case n <= 0:
		return ""
	case n >= 1e9:
		return trimFloat(n/1e9) + "B"
	case n >= 1e6:
		return trimFloat(n/1e6) + "M"
	case n >= 1e3:
		return trimFloat(n/1e3) + "K"
	default:
		return fmt.Sprintf("%.0f", n)
	}
}

func formatBytes(n float64) string {
	const unit = 1024
	if n <= 0 {
		return ""
	}
	if n < unit {
		return fmt.Sprintf("%.0f B", n)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB"}
	v := n / unit
	i := 0
	for v >= unit && i < len(units)-1 {
		v /= unit
		i++
	}
	return trimFloat(v) + " " + units[i]
}

func trimFloat(v float64) string {
	s := fmt.Sprintf("%.1f", v)
	return strings.TrimSuffix(s, ".0")
}
