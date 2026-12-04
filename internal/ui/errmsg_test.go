package ui

import (
	"crypto/x509"
	"net"
	"net/url"
	"strings"
	"syscall"
	"testing"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
	tea "github.com/charmbracelet/bubbletea"
)

// qwen4expWarmBody is the DMR HTTP 500 body from a load of a model whose
// architecture the runner's llama.cpp does not know. It is generic fixture
// text; the useful line is near the end.
const qwen4expWarmBody = `unable to load runner: error waiting for runner to be ready: llama.cpp terminated unexpectedly: llama.cpp failed: failed to load model

Verbose output:
llama_model_loader: loaded meta data with 42 key-value pairs and 399 tensors from '/models/Qwen4-35B-A3B-UD-Q4_K_M-00001-of-00002.gguf' (version GGUF V3)
llama_model_loader: Dumping metadata keys/values. Note: KV overrides do not apply in this output.
llama_model_load: error loading model: unknown model architecture: 'qwen4exp'
llama_model_load: - no data loaded
llama_init_from_model: failed to load model
main: exiting due to model loading error
`

const qwen4PreTokBody = `unable to load runner: error waiting for runner to be ready: llama.cpp terminated unexpectedly: llama.cpp failed: failed to load model

Verbose output:
ama_model_load: error loading model: error loading model vocabulary: unknown pre-tokenizer type: 'qwen4'
llama_model_load: - no data loaded
llama_init_from_model: failed to load model
main: exiting due to model loading error
`

func TestFormatErrorUnknownArchitecture(t *testing.T) {
	err := &backend.HTTPError{
		Op:     "warm docker.io/ai/qwen4:35b-a3b-q4_K_M",
		Path:   "/engines/v1/chat/completions",
		Status: 500,
		Body:   qwen4expWarmBody,
	}
	display, detail := formatError(err, errLoad)
	for _, want := range []string{
		"Loading failed:",
		"unknown model architecture 'qwen4exp'",
		"llama.cpp is too old for qwen4exp",
		"Update the Model Runner image",
		"unknown model architecture: 'qwen4exp'",
		fullErrorHint,
	} {
		if !strings.Contains(display, want) {
			t.Fatalf("display missing %q:\n%s", want, display)
		}
	}
	if strings.Contains(display, "Try a smaller context") {
		t.Fatalf("wrong memory hint for an architecture error:\n%s", display)
	}
	if strings.Contains(display, "…") && !strings.Contains(display, "qwen4exp") {
		t.Fatalf("truncated the architecture name:\n%s", display)
	}
	if !strings.Contains(detail, "unknown model architecture: 'qwen4exp'") {
		t.Fatalf("detail missing architecture line:\n%s", detail)
	}
	if !strings.Contains(detail, "\n") {
		t.Fatal("detail lost newlines")
	}
}

func TestFormatErrorUnknownPreTokenizer(t *testing.T) {
	err := &backend.HTTPError{
		Op:     "warm docker.io/ai/qwen4:35b-a3b-q4_K_M",
		Path:   "/engines/v1/chat/completions",
		Status: 500,
		Body:   qwen4PreTokBody,
	}
	display, detail := formatError(err, errLoad)
	for _, want := range []string{
		"Loading failed:",
		"unknown pre-tokenizer type 'qwen4'",
		"llama.cpp is too old for qwen4",
		"Update the Model Runner image",
		"unknown pre-tokenizer type: 'qwen4'",
	} {
		if !strings.Contains(display, want) {
			t.Fatalf("display missing %q:\n%s", want, display)
		}
	}
	if strings.Contains(display, "Try a smaller context") || strings.Contains(display, "Re-pull the model") {
		t.Fatalf("wrong file or memory hint:\n%s", display)
	}
	if !strings.Contains(detail, "ama_model_load:") {
		t.Fatalf("detail dropped the cut verbose line:\n%s", detail)
	}
}

func TestFormatErrorOOMKeepsMemoryHint(t *testing.T) {
	err := &backend.HTTPError{Op: "warm ai/demo", Path: "/engines/v1/chat/completions", Status: 500, Body: "cudaMalloc failed: out of memory"}
	display, _ := formatError(err, errLoad)
	if !strings.Contains(display, "out of memory") {
		t.Fatalf("display %q", display)
	}
	if !strings.Contains(display, "Try a smaller context, another target, or a smaller model.") {
		t.Fatalf("missing memory hint:\n%s", display)
	}
}

func TestFormatErrorHints(t *testing.T) {
	cases := []struct {
		body, want string
	}{
		{"failed to open '/models/x.gguf': No such file or directory", "Re-pull the model."},
		{"CUDA error: no CUDA-capable device is detected", "Check the Model Runner image variant"},
		{"context deadline exceeded", "Try again, or check its logs."},
		{"something unexpected exploded in the runner", "See the full error for details."},
	}
	for _, c := range cases {
		display, _ := formatError(&backend.HTTPError{Op: "warm ai/demo", Path: "/x", Status: 500, Body: c.body}, errLoad)
		if !strings.Contains(display, c.want) {
			t.Errorf("body %q: display %q, want %q", c.body, display, c.want)
		}
	}
}

func TestFullErrorViewRoundTrip(t *testing.T) {
	m := fitModel(t, map[string]string{"CONTEXT_SELECT": "off", "TARGET_SELECT": "off"}, nil)
	probe(m, denseModel(), nil, 16)
	err := &backend.HTTPError{
		Op:     "warm docker.io/ai/qwen4:35b-a3b-q4_K_M",
		Path:   "/engines/v1/chat/completions",
		Status: 500,
		Body:   qwen4expWarmBody,
	}
	_, cmd := m.Update(applyMsg{gen: m.gen, model: m.fit.model, err: err})
	if cmd != nil {
		t.Fatalf("unexpected cmd %v", cmd)
	}
	if m.screen != screenFit {
		t.Fatalf("screen %v", m.screen)
	}
	if !strings.Contains(m.fit.errText, "qwen4exp") || strings.Contains(m.fit.errText, "Try a smaller context") {
		t.Fatalf("fit error %q", m.fit.errText)
	}
	view := m.View()
	if !strings.Contains(view, "unknown model architecture 'qwen4exp'") {
		t.Fatalf("fit view missing summary:\n%s", view)
	}
	if !strings.Contains(view, fullErrorHint) {
		t.Fatalf("fit view missing e hint:\n%s", view)
	}
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("e")})
	if cmd != nil || m.screen != screenErrDetail {
		t.Fatalf("e opened screen %v cmd %v", m.screen, cmd)
	}
	view = m.View()
	if !strings.Contains(view, "unknown model architecture: 'qwen4exp'") {
		t.Fatalf("full error view missing architecture line:\n%s", view)
	}
	if !strings.Contains(view, "Qwen4-35B-A3B-UD-Q4_K") || !strings.Contains(view, "00001-of-00002.gguf") {
		t.Fatalf("full error view truncated the body:\n%s", view)
	}
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if cmd != nil || m.screen != screenFit {
		t.Fatalf("esc returned to %v", m.screen)
	}
}

func TestOneLineDoesNotTruncate(t *testing.T) {
	long := strings.Repeat("error-detail-", 40) + "qwen4exp-end"
	got := oneLine(&backend.HTTPError{Op: "warm", Path: "/x", Status: 500, Body: long})
	if !strings.Contains(got, "qwen4exp-end") {
		t.Fatalf("oneLine cut the tail: %s", got)
	}
	if strings.Contains(got, "…") {
		t.Fatalf("oneLine added an ellipsis: %s", got)
	}
}

func TestFormatErrorExplainsServerErrors(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want []string
	}{
		{&backend.HTTPError{Op: "chat", Status: 401, Body: `{"error":{"message":"bad key"}}`}, []string{"rejected the API key", "api_key_env or api_key_file"}},
		{&backend.HTTPError{Op: "chat", Status: 429, RetryAfter: "12"}, []string{"rate limiting", "retry after 12", "try again"}},
		{&backend.HTTPError{Op: "list models", Status: 404}, []string{"no such address", "ending in /v1"}},
		{&backend.HTTPError{Op: "chat", Status: 404, Body: "The model `x` does not exist"}, []string{"does not know this model", "refresh"}},
		{&url.Error{Op: "Get", URL: "https://a.example", Err: x509.UnknownAuthorityError{}}, []string{"unknown authority", "tls.ca_file"}},
		{&url.Error{Op: "Get", URL: "http://a.example", Err: &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}}, []string{"could not be reached", "url is right"}},
		{&url.Error{Op: "Get", URL: "http://a.example", Err: &backend.RedirectError{Host: "b.example"}}, []string{"redirected", "url to the address"}},
	} {
		display, _ := formatError(tc.err, errChat)
		for _, w := range tc.want {
			if !strings.Contains(display, w) {
				t.Errorf("%v: %q missing %q", tc.err, display, w)
			}
		}
	}
}
