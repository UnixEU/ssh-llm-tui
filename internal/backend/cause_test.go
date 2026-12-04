package backend

import (
	"context"
	"crypto/x509"
	"fmt"
	"net"
	"net/url"
	"strings"
	"syscall"
	"testing"
)

// qwen4expWarmBody is the shape of a DMR HTTP 500 when llama.cpp does not
// know the model architecture. The useful line is near the end; older TUI
// code flattened the body and cut it to a few hundred bytes, which left
// only a mid-filename fragment.
const qwen4expWarmBody = `unable to load runner: error waiting for runner to be ready: llama.cpp terminated unexpectedly: llama.cpp failed: failed to load model

Verbose output:
llama_model_loader: loaded meta data with 42 key-value pairs and 399 tensors from '/models/Qwen4-35B-A3B-UD-Q4_K_M-00001-of-00002.gguf' (version GGUF V3)
llama_model_loader: Dumping metadata keys/values. Note: KV overrides do not apply in this output.
llama_model_loader: - kv   0: general.architecture str              = qwen4exp
print_info: file format = GGUF V3 (latest)
llama_model_load: error loading model: unknown model architecture: 'qwen4exp'
llama_model_load: - no data loaded
llama_init_from_model: failed to load model
main: exiting due to model loading error
`

// qwen4PreTokBody is a DMR warm failure when llama.cpp does not know the
// model's pre-tokenizer. The useful line is cut at the front ("ama_model_load"
// instead of "llama_model_load"), so classification must match a substring.
const qwen4PreTokBody = `unable to load runner: error waiting for runner to be ready: llama.cpp terminated unexpectedly: llama.cpp failed: failed to load model

Verbose output:
ama_model_load: error loading model: error loading model vocabulary: unknown pre-tokenizer type: 'qwen4'
llama_model_load: - no data loaded
llama_init_from_model: failed to load model
main: exiting due to model loading error
`

func TestDiagnoseUnknownArchitecture(t *testing.T) {
	err := &HTTPError{
		Op:     "warm docker.io/ai/qwen4:35b-a3b-q4_K_M",
		Path:   "/engines/v1/chat/completions",
		Status: 500,
		Body:   qwen4expWarmBody,
	}
	r := Diagnose(err)
	if r.Cause != CauseUnsupportedArch {
		t.Fatalf("cause %v summary %q", r.Cause, r.Summary)
	}
	if r.Arch != "qwen4exp" {
		t.Fatalf("arch %q", r.Arch)
	}
	if !strings.Contains(r.Summary, "qwen4exp") {
		t.Fatalf("summary %q", r.Summary)
	}
	joined := strings.Join(r.KeyLines, "\n")
	if !strings.Contains(joined, "unknown model architecture: 'qwen4exp'") {
		t.Fatalf("key lines missing architecture:\n%s", joined)
	}
	// The error value itself must keep the architecture line, uncut.
	if !strings.Contains(err.Error(), "unknown model architecture: 'qwen4exp'") {
		t.Fatalf("Error() truncated:\n%s", err.Error())
	}
	if strings.Contains(err.Error(), "…") && !strings.Contains(err.Error(), "qwen4exp") {
		t.Fatal("cut the architecture name")
	}
}

func TestDiagnoseFlattenedUnknownArchitecture(t *testing.T) {
	// What the old clip() path stored: newlines replaced with spaces, and
	// a mid-body cut. Even then the architecture line must be found when
	// it is still present.
	flat := strings.Join(strings.Fields(qwen4expWarmBody), " ")
	r := DiagnoseText(flat)
	if r.Cause != CauseUnsupportedArch || r.Arch != "qwen4exp" {
		t.Fatalf("cause %v arch %q summary %q", r.Cause, r.Arch, r.Summary)
	}
}

func TestDiagnoseDoesNotTreatLoadFailureAsOOM(t *testing.T) {
	r := DiagnoseText(qwen4expWarmBody)
	if r.Cause != CauseUnsupportedArch {
		t.Fatalf("cause %v, wanted architecture, not a memory hint", r.Cause)
	}
}

func TestDiagnoseUnknownPreTokenizer(t *testing.T) {
	err := &HTTPError{
		Op:     "warm docker.io/ai/qwen4:35b-a3b-q4_K_M",
		Path:   "/engines/v1/chat/completions",
		Status: 500,
		Body:   qwen4PreTokBody,
	}
	r := Diagnose(err)
	if r.Cause != CauseUnsupportedTokenizer {
		t.Fatalf("cause %v summary %q", r.Cause, r.Summary)
	}
	if r.Tokenizer != "qwen4" {
		t.Fatalf("tokenizer %q", r.Tokenizer)
	}
	if !strings.Contains(r.Summary, "pre-tokenizer") || !strings.Contains(r.Summary, "qwen4") {
		t.Fatalf("summary %q", r.Summary)
	}
	joined := strings.Join(r.KeyLines, "\n")
	if !strings.Contains(joined, "unknown pre-tokenizer type: 'qwen4'") {
		t.Fatalf("key lines missing pre-tokenizer:\n%s", joined)
	}
	// The line starts mid-word because DMR cut the prefix; still a key line.
	if !strings.Contains(joined, "ama_model_load:") && !strings.Contains(joined, "unknown pre-tokenizer type") {
		t.Fatalf("expected the cut verbose line in key lines:\n%s", joined)
	}
	if !strings.Contains(err.Error(), "unknown pre-tokenizer type: 'qwen4'") {
		t.Fatalf("Error() truncated:\n%s", err.Error())
	}
}

func TestDiagnoseUnknownTokenizerVariant(t *testing.T) {
	r := DiagnoseText("llama.cpp failed: unknown tokenizer: 'x'")
	if r.Cause != CauseUnsupportedTokenizer || r.Tokenizer != "x" {
		t.Fatalf("cause %v tokenizer %q summary %q", r.Cause, r.Tokenizer, r.Summary)
	}
	if !strings.Contains(r.Summary, "unknown tokenizer 'x'") {
		t.Fatalf("summary %q", r.Summary)
	}
}

func TestDiagnosePreTokenizerNotOOMOrBadFile(t *testing.T) {
	r := DiagnoseText(qwen4PreTokBody)
	if r.Cause != CauseUnsupportedTokenizer {
		t.Fatalf("cause %v, wanted tokenizer, not file or memory", r.Cause)
	}
}

func TestDiagnoseTimeoutDoesNotHidePreTokenizer(t *testing.T) {
	r := DiagnoseText(qwen4PreTokBody)
	if r.Cause != CauseUnsupportedTokenizer {
		t.Fatalf("cause %v, tokenizer must win over timeout", r.Cause)
	}
}

func TestDiagnoseOOM(t *testing.T) {
	cases := []string{
		"ggml_backend_cuda_buffer_type_alloc_buffer: allocating 12.50 MiB on device 0: cudaMalloc failed: out of memory",
		"not enough GPU memory to load the model (CUDA)\n\nVerbose output:\ncudaMalloc failed: out of memory",
		"ggml_metal_buffer_init: error: failed to allocate buffer, size = 2048.00 MiB",
		"hipMalloc failed: hipErrorOutOfMemory",
		"vk::OutOfDeviceMemory",
		"llama_kv_cache: failed to allocate KV cache buffer",
	}
	for _, c := range cases {
		r := DiagnoseText(c)
		if r.Cause != CauseOOM {
			t.Errorf("cause %v for %q", r.Cause, c)
		}
	}
}

func TestDiagnoseBadModel(t *testing.T) {
	cases := []string{
		"failed to open '/models/missing.gguf': No such file or directory",
		"error loading model: invalid magic",
		"failed to read the model file: unexpected EOF",
		"HTTP 404: model not found",
		"corrupt GGUF header",
	}
	for _, c := range cases {
		r := DiagnoseText(c)
		if r.Cause != CauseBadModel {
			t.Errorf("cause %v for %q", r.Cause, c)
		}
	}
}

func TestDiagnoseMissingBackend(t *testing.T) {
	cases := []string{
		"CUDA error: no CUDA-capable device is detected",
		"ggml_cuda_init: failed to initialize CUDA",
		"no HIP devices found",
		"vk::InitializationFailed",
		"GPU support was not compiled into this build",
		"error opening /dev/kfd",
	}
	for _, c := range cases {
		r := DiagnoseText(c)
		if r.Cause != CauseMissingBackend {
			t.Errorf("cause %v for %q", r.Cause, c)
		}
	}
}

func TestDiagnoseTimeout(t *testing.T) {
	r := Diagnose(fmt.Errorf("warm ai/demo: %w", context.DeadlineExceeded))
	if r.Cause != CauseTimeout {
		t.Fatalf("deadline cause %v", r.Cause)
	}
	r = DiagnoseText("error waiting for runner to be ready")
	if r.Cause != CauseTimeout {
		t.Fatalf("ready cause %v", r.Cause)
	}
}

func TestDiagnoseTimeoutDoesNotHideArchitecture(t *testing.T) {
	// The same payload mentions "waiting for runner to be ready".
	r := DiagnoseText(qwen4expWarmBody)
	if r.Cause != CauseUnsupportedArch {
		t.Fatalf("cause %v, architecture must win over timeout", r.Cause)
	}
}

func TestDiagnoseBusy(t *testing.T) {
	err := fmt.Errorf("%w: runner already active", ErrRunnerBusy)
	r := Diagnose(err)
	if r.Cause != CauseBusy {
		t.Fatalf("cause %v", r.Cause)
	}
}

func TestDiagnoseContext(t *testing.T) {
	err := &HTTPError{Op: "chat", Status: 400, Body: `{"error":{"code":400,"message":"request (9000 tokens) exceeds the available context size (8192 tokens)","type":"exceed_context_size_error"}}`}
	r := Diagnose(err)
	if r.Cause != CauseContext {
		t.Fatalf("cause %v summary %q", r.Cause, r.Summary)
	}
}

func TestDiagnoseOtherKeepsKeyLine(t *testing.T) {
	body := "llama.cpp failed: unexpected backend panic\nllama_decode: failed to decode batch"
	r := DiagnoseText(body)
	if r.Cause != CauseOther {
		t.Fatalf("cause %v", r.Cause)
	}
	if !strings.Contains(strings.Join(r.KeyLines, "\n"), "failed to decode") &&
		!strings.Contains(r.Summary, "failed") {
		t.Fatalf("summary %q lines %q", r.Summary, r.KeyLines)
	}
}

func TestErrorBodyKeepsNewlinesAndTail(t *testing.T) {
	body := ErrorBody([]byte(qwen4expWarmBody))
	if !strings.Contains(body, "\n") {
		t.Fatal("newlines were flattened")
	}
	if !strings.Contains(body, "unknown model architecture: 'qwen4exp'") {
		t.Fatalf("cut the useful line:\n%s", body)
	}
	if strings.Contains(body, "…") && !strings.Contains(body, "qwen4exp") {
		t.Fatal("ellipsis hid the architecture")
	}

	var long strings.Builder
	for i := 0; i < 2000; i++ {
		long.WriteString(fmt.Sprintf("info line %d: loading shard padding\n", i))
	}
	long.WriteString("llama_model_load: error loading model: unknown model architecture: 'qwen4exp'\n")
	clipped := ErrorBody([]byte(long.String()))
	if len(clipped) > MaxErrorBody+len("…[earlier output omitted]\n")+80 {
		t.Fatalf("body too large: %d", len(clipped))
	}
	if !strings.HasPrefix(clipped, "…[earlier output omitted]\n") {
		t.Fatalf("wanted a tail prefix, got %q", clipped[:min(80, len(clipped))])
	}
	if !strings.Contains(clipped, "unknown model architecture: 'qwen4exp'") {
		t.Fatal("tail dropped the last meaningful line")
	}
	if strings.Contains(clipped, "info line 0:") {
		t.Fatal("kept the start of a huge log instead of the tail")
	}
}

func TestWarmErrorKeepsArchitectureLine(t *testing.T) {
	// Integration-style: the body stored on HTTPError must be the full
	// payload, not a 400-character flatten.
	body := ErrorBody([]byte(qwen4expWarmBody))
	err := &HTTPError{Op: "warm docker.io/ai/qwen4:35b-a3b-q4_K_M", Path: "/engines/v1/chat/completions", Status: 500, Body: body}
	if !strings.Contains(err.Error(), "unknown model architecture: 'qwen4exp'") {
		t.Fatalf("HTTPError truncated:\n%s", err.Error())
	}
	if !strings.Contains(err.Body, "\n") {
		t.Fatal("Body lost newlines")
	}
}

func TestDiagnoseTransportClasses(t *testing.T) {
	refused := &url.Error{Op: "Get", URL: "http://a.example", Err: &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}}
	dns := &url.Error{Op: "Get", URL: "http://a.example", Err: &net.DNSError{Err: "no such host", Name: "a.example"}}
	tlsErr := &url.Error{Op: "Get", URL: "https://a.example", Err: x509.UnknownAuthorityError{}}
	host := &url.Error{Op: "Get", URL: "https://a.example", Err: x509.HostnameError{Host: "a.example", Certificate: &x509.Certificate{}}}
	for _, tc := range []struct {
		name  string
		err   error
		cause Cause
		want  string
	}{
		{"401", &HTTPError{Op: "chat", Status: 401, Body: `{"error":{"message":"bad key"}}`}, CauseAuth, "rejected the API key"},
		{"403", &HTTPError{Op: "chat", Status: 403}, CauseAuth, "refused access"},
		{"429", &HTTPError{Op: "chat", Status: 429, RetryAfter: "30"}, CauseRateLimit, "retry after 30"},
		{"404 model", &HTTPError{Op: "chat", Status: 404, Body: "The model `x` does not exist"}, CauseModelNotFound, "does not know this model"},
		{"404 list", &HTTPError{Op: "list models", Status: 404, Body: "model list"}, CauseEndpointNotFound, "no such address"},
		{"refused", fmt.Errorf("list models: %w", refused), CauseConnection, "could not be reached"},
		{"dns", dns, CauseConnection, "could not be reached"},
		{"tls authority", tlsErr, CauseTLS, "unknown authority"},
		{"tls name", host, CauseTLS, "does not match"},
		{"redirect", &url.Error{Op: "Get", URL: "http://a.example", Err: &RedirectError{Host: "b.example"}}, CauseRedirect, "redirected"},
		{"wrapped 401", fmt.Errorf("chat: %w", &HTTPError{Status: 401}), CauseAuth, "rejected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Diagnose(tc.err)
			if r.Cause != tc.cause || !strings.Contains(r.Summary, tc.want) {
				t.Fatalf("cause %v summary %q", r.Cause, r.Summary)
			}
		})
	}
	// llama.cpp log text is still recognised on an HTTP 500, and a
	// timeout stays a timeout.
	if r := Diagnose(&HTTPError{Op: "warm", Status: 500, Body: "unknown model architecture: 'x'"}); r.Cause != CauseUnsupportedArch {
		t.Fatalf("cause %v", r.Cause)
	}
	if r := Diagnose(context.DeadlineExceeded); r.Cause != CauseTimeout {
		t.Fatalf("cause %v", r.Cause)
	}
}
