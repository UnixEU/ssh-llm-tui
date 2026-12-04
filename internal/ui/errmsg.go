package ui

import (
	"strings"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
)

// errKind selects the leading label and where the full text is offered.
type errKind int

const (
	errGeneric errKind = iota
	errLoad
	errUnload
	errList
	errChat
	errCompress
	errPull
)

const fullErrorHint = "Press e to see the full error."

// formatError returns a wrapped, classified message for the screen and the
// complete text for the full-error view. Neither string is hard-truncated.
func formatError(err error, kind errKind) (display, detail string) {
	if err == nil {
		return "", ""
	}
	detail = strings.TrimSpace(err.Error())
	r := backend.Diagnose(err)
	if r.Cause == backend.CauseBusy && kind == errLoad {
		// applyError handles the busy case with session-specific wording.
		return "", detail
	}
	var b strings.Builder
	if label := kindLabel(kind); label != "" {
		b.WriteString(label)
		if r.Summary != "" {
			b.WriteString(r.Summary)
			if !strings.HasSuffix(r.Summary, ".") {
				b.WriteString(".")
			}
		} else {
			b.WriteString(strings.TrimRight(oneSentence(detail), "."))
			b.WriteString(".")
		}
	} else if r.Summary != "" {
		b.WriteString(capitalize(r.Summary))
		if !strings.HasSuffix(r.Summary, ".") {
			b.WriteString(".")
		}
	}
	if hint := hintFor(r); hint != "" {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(hint)
	}
	for _, line := range r.KeyLines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.Contains(b.String(), line) {
			continue
		}
		b.WriteString("\n")
		b.WriteString(line)
	}
	if kindOffersFullView(kind) && detail != "" && !isShortDetail(detail, b.String()) {
		b.WriteString("\n")
		b.WriteString(fullErrorHint)
	}
	display = strings.TrimSpace(b.String())
	if display == "" {
		display = detail
	}
	return display, detail
}

func kindLabel(kind errKind) string {
	switch kind {
	case errLoad:
		return "Loading failed: "
	case errUnload:
		return "Unload failed: "
	case errCompress:
		return "Compress failed: "
	case errPull:
		return "Download failed: "
	default:
		return ""
	}
}

func kindOffersFullView(kind errKind) bool {
	switch kind {
	case errLoad, errUnload, errList, errChat, errCompress, errPull, errGeneric:
		return true
	default:
		return true
	}
}

func oldRunnerHint(name, fallback string) string {
	if name == "" {
		name = fallback
	}
	return "The runner's llama.cpp is too old for " + name + ". Update the Model Runner image, or wait for a newer one."
}

func hintFor(r backend.Report) string {
	if r.Kind == "llamacpp" {
		if hint, ok := llamaCppHint(r); ok {
			return hint
		}
	}
	switch r.Cause {
	case backend.CauseUnsupportedArch:
		return oldRunnerHint(r.Arch, "this architecture")
	case backend.CauseUnsupportedTokenizer:
		return oldRunnerHint(r.Tokenizer, "this tokenizer")
	case backend.CauseOOM:
		return "Try a smaller context, another target, or a smaller model."
	case backend.CauseBadModel:
		return "Re-pull the model."
	case backend.CauseMissingBackend:
		return "Check the Model Runner image variant (CUDA, ROCm, or Vulkan) and that the GPU devices are passed through."
	case backend.CauseTimeout:
		return "The runner is busy or slow to start. Try again, or check its logs."
	case backend.CauseContext:
		return "ctrl+x to compress or reset, or ctrl+o for a larger context."
	case backend.CauseBusy:
		return ""
	case backend.CauseAuth:
		return "Check this backend's API key (api_key_env or api_key_file) and that the key may use this model."
	case backend.CauseModelNotFound:
		return "Press r on the model list to refresh it, then pick the model again."
	case backend.CauseEndpointNotFound:
		return "Check the backend's url. For an OpenAI-style server it is the API base, usually ending in /v1."
	case backend.CauseRateLimit:
		return "Wait a moment and try again."
	case backend.CauseConnection:
		return "Check that the server is running and that the backend's url is right."
	case backend.CauseTLS:
		return "Add the server's certificate authority with tls.ca_file, or fix the host name in the url. tls.insecure_skip_verify turns the check off and is not advised."
	case backend.CauseRedirect:
		return "Set the backend's url to the address the server redirects to."
	case backend.CauseNotLoaded:
		return "Press ctrl+n and pick the model again to load it."
	case backend.CauseLoadFailed:
		return "The server's log has the reason."
	case backend.CauseLoading:
		return "Wait until the server has loaded the model, then try again."
	case backend.CauseNoSlot:
		return "Wait for a running reply to finish, then try again."
	default:
		return "See the full error for details. If it looks like memory pressure, try a smaller context, another target, or a smaller model."
	}
}

// llamaCppHint is the fix for a llama.cpp server, where context, memory
// and the build are set on the server, not in this app.
func llamaCppHint(r backend.Report) (string, bool) {
	switch r.Cause {
	case backend.CauseUnsupportedArch, backend.CauseUnsupportedTokenizer:
		name := r.Arch
		if name == "" {
			name = r.Tokenizer
		}
		if name == "" {
			name = "this model"
		}
		return "This llama.cpp build is too old for " + name + ". Update llama.cpp (llama-server) on the server.", true
	case backend.CauseOOM:
		return "The server ran out of memory. Lower its context size (--ctx-size) or GPU layers, or use a smaller model or quantization.", true
	case backend.CauseBadModel:
		return "Check the GGUF file on the server; it may be incomplete or damaged.", true
	case backend.CauseContext:
		return "ctrl+x to compress or reset. The context is set on the server: --ctx-size divided by --parallel slots.", true
	case backend.CauseLoadFailed:
		return "The server's log has the reason. Common ones: not enough memory, or an architecture or pre-tokenizer this llama.cpp build does not know yet (update llama.cpp).", true
	case backend.CauseNotLoaded:
		return "The server does not load models on request, or it unloaded this one. Press ctrl+n and pick the model again to load it.", true
	case backend.CauseNoSlot:
		return "Every slot is serving another request. Wait for one to finish, or start the server with more slots (--parallel).", true
	case backend.CauseEndpointNotFound:
		return "Check the backend's url: it is the address llama-server answers on, such as http://host:8080, and type llamacpp needs llama-server itself.", true
	case backend.CauseTimeout:
		return "The model is large or the server is busy. Try again, raise the backend's warm_timeout, or check the server's log.", true
	}
	return "", false
}

func isShortDetail(detail, display string) bool {
	d := strings.TrimSpace(detail)
	if len(d) < 160 && strings.Count(d, "\n") <= 1 {
		return strings.Contains(display, d) || strings.Contains(d, strings.TrimSpace(display))
	}
	return false
}

func capitalize(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	r := []rune(s)
	if r[0] >= 'a' && r[0] <= 'z' {
		r[0] = r[0] - 'a' + 'A'
	}
	return string(r)
}

func oneSentence(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func (m *Model) clearErr() {
	m.errText = ""
	m.errDetail = ""
}

func (m *Model) setErr(err error, kind errKind) {
	if err == nil {
		m.clearErr()
		return
	}
	m.errText, m.errDetail = formatError(err, kind)
}

func (m *Model) hasErrDetail() bool {
	return strings.TrimSpace(m.errDetail) != ""
}

func errorSummary(err error) string {
	if err == nil {
		return ""
	}
	r := backend.Diagnose(err)
	if r.Summary != "" {
		return capitalize(r.Summary)
	}
	return strings.Join(strings.Fields(err.Error()), " ")
}
