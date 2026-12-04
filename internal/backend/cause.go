package backend

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"syscall"
)

// Cause is the classified reason a DMR or llama.cpp call failed.
type Cause int

const (
	// CauseOther is an unclassified error. The hint should still point at
	// the full text rather than guess.
	CauseOther Cause = iota
	CauseUnsupportedArch
	CauseUnsupportedTokenizer
	CauseOOM
	CauseBadModel
	CauseMissingBackend
	CauseTimeout
	CauseContext
	CauseBusy
	// CauseAuth is an API key the server rejected (HTTP 401 or 403).
	CauseAuth
	// CauseModelNotFound is a model the server does not know (HTTP 404).
	CauseModelNotFound
	// CauseEndpointNotFound is a route the server does not have (HTTP 404
	// on the model list or a body that does not name a model), which
	// usually means the backend URL is wrong.
	CauseEndpointNotFound
	// CauseRateLimit is HTTP 429.
	CauseRateLimit
	// CauseConnection is a server that could not be reached.
	CauseConnection
	// CauseTLS is a certificate or TLS handshake failure.
	CauseTLS
	// CauseRedirect is a redirect that was refused.
	CauseRedirect
	// CauseNotLoaded is a model the server knows but has not loaded, and
	// will not load for this request (llama.cpp router without autoload,
	// or a model it unloaded).
	CauseNotLoaded
	// CauseLoadFailed is a model the server tried to load and could not.
	// The reason is in the server's own log.
	CauseLoadFailed
	// CauseLoading is a server that is still loading its model (HTTP 503).
	CauseLoading
	// CauseNoSlot is a server whose every slot is busy.
	CauseNoSlot
)

// Report is a classified error, with the lines worth showing first.
type Report struct {
	Cause     Cause
	Arch      string
	Tokenizer string
	KeyLines  []string
	// Summary is a short cause, without a suggested fix.
	Summary string
	// Kind is the backend type that returned the error, such as
	// "llamacpp", when it tagged the error. Hints can then name the right
	// fix. Empty for untagged errors.
	Kind string
}

var (
	reArchQuoted  = regexp.MustCompile(`(?i)unknown model architecture:\s*'([^']+)'`)
	reArchDQuoted = regexp.MustCompile(`(?i)unknown model architecture:\s*"([^"]+)"`)
	reArchBare    = regexp.MustCompile(`(?i)unknown model architecture:\s*([A-Za-z0-9._+-]+)`)

	// Tokenizer patterns match a substring, not a line start. DMR verbose
	// output is sometimes cut at the front, e.g. "ama_model_load: ...".
	rePreTokQuoted  = regexp.MustCompile(`(?i)unknown pre-tokenizer type:\s*'([^']+)'`)
	rePreTokDQuoted = regexp.MustCompile(`(?i)unknown pre-tokenizer type:\s*"([^"]+)"`)
	rePreTokBare    = regexp.MustCompile(`(?i)unknown pre-tokenizer type:\s*([A-Za-z0-9._+-]+)`)
	reTokQuoted     = regexp.MustCompile(`(?i)unknown tokenizer:\s*'([^']+)'`)
	reTokDQuoted    = regexp.MustCompile(`(?i)unknown tokenizer:\s*"([^"]+)"`)
	reTokBare       = regexp.MustCompile(`(?i)unknown tokenizer:\s*([A-Za-z0-9._+-]+)`)
)

// prefixes that often start a llama.cpp log line, used to restore
// newlines when a body was flattened into one line.
var logPrefixes = []string{
	"llama_model_load:",
	"llama_model_loader:",
	"llama_init_from_model:",
	"llama_model_load_from_file:",
	"common_init_from_params:",
	"ggml_cuda_init:",
	"ggml_backend_cuda",
	"ggml_backend_hip",
	"ggml_backend_vk",
	"ggml_metal",
	"ggml_gallocr",
	"main:",
	"srv    ",
	"verbose output:",
	"Verbose output:",
}

// Diagnose classifies err and picks the lines a UI should lead with.
func Diagnose(err error) Report {
	if err == nil {
		return Report{}
	}
	if errors.Is(err, ErrRunnerBusy) {
		return Report{Cause: CauseBusy, Summary: "another session is using this model"}
	}
	var ce *ClassifiedError
	if errors.As(err, &ce) {
		return ce.report()
	}
	if r, ok := diagnoseTransport(err); ok {
		return r
	}
	r := DiagnoseText(err.Error())
	if r.Cause == CauseOther && isTimeout(err) {
		r.Cause = CauseTimeout
		r.Summary = "the runner timed out or was not ready"
	}
	if r.Cause == CauseOther {
		if r2, ok := diagnoseWeak(err); ok {
			return r2
		}
	}
	return r
}

// diagnoseTransport classifies errors that are certain from their type or
// status: a rejected key, a rate limit, a refused redirect, a TLS failure.
func diagnoseTransport(err error) (Report, bool) {
	var redirect *RedirectError
	if errors.As(err, &redirect) {
		return Report{Cause: CauseRedirect, Summary: "the server redirected the request"}, true
	}
	if tlsFailure(err) {
		return Report{Cause: CauseTLS, Summary: tlsSummary(err)}, true
	}
	var he *HTTPError
	if !errors.As(err, &he) {
		return Report{}, false
	}
	switch he.Status {
	case http.StatusUnauthorized:
		return Report{Cause: CauseAuth, Summary: "the server rejected the API key (HTTP 401)", KeyLines: bodyLines(he.Body)}, true
	case http.StatusForbidden:
		return Report{Cause: CauseAuth, Summary: "the server refused access (HTTP 403)", KeyLines: bodyLines(he.Body)}, true
	case http.StatusTooManyRequests:
		sum := "the server is rate limiting requests (HTTP 429)"
		if he.RetryAfter != "" {
			sum += ", retry after " + he.RetryAfter
		}
		return Report{Cause: CauseRateLimit, Summary: sum, KeyLines: bodyLines(he.Body)}, true
	}
	return Report{}, false
}

// diagnoseWeak classifies what the text heuristics could not: a 404 and an
// unreachable server.
func diagnoseWeak(err error) (Report, bool) {
	var he *HTTPError
	if errors.As(err, &he) && he.Status == http.StatusNotFound {
		if strings.HasPrefix(he.Op, "list") || !strings.Contains(strings.ToLower(he.Body), "model") {
			return Report{Cause: CauseEndpointNotFound, Summary: "the server has no such address (HTTP 404)", KeyLines: bodyLines(he.Body)}, true
		}
		return Report{Cause: CauseModelNotFound, Summary: "the server does not know this model (HTTP 404)", KeyLines: bodyLines(he.Body)}, true
	}
	if unreachable(err) {
		return Report{Cause: CauseConnection, Summary: "the server could not be reached"}, true
	}
	return Report{}, false
}

func bodyLines(body string) []string {
	msg := strings.TrimSpace(jsonErrorMessage(body))
	if msg == "" {
		msg = strings.TrimSpace(body)
	}
	if msg == "" {
		return nil
	}
	if len(msg) > 300 {
		msg = msg[:300] + "…"
	}
	return []string{msg}
}

func tlsFailure(err error) bool {
	var (
		unknown  x509.UnknownAuthorityError
		hostname x509.HostnameError
		invalid  x509.CertificateInvalidError
		verify   *tls.CertificateVerificationError
		record   tls.RecordHeaderError
	)
	return errors.As(err, &unknown) || errors.As(err, &hostname) || errors.As(err, &invalid) ||
		errors.As(err, &verify) || errors.As(err, &record) || answeredPlainHTTP(err)
}

// answeredPlainHTTP is net/http's error for an https URL whose server
// speaks plain http. It has no type to match.
func answeredPlainHTTP(err error) bool {
	return err != nil && strings.Contains(err.Error(), "server gave HTTP response to HTTPS client")
}

func tlsSummary(err error) string {
	var record tls.RecordHeaderError
	if errors.As(err, &record) || answeredPlainHTTP(err) {
		return "the server did not answer TLS; the URL may need http:// instead of https://"
	}
	var unknown x509.UnknownAuthorityError
	if errors.As(err, &unknown) {
		return "the server's certificate is signed by an unknown authority"
	}
	var hostname x509.HostnameError
	if errors.As(err, &hostname) {
		return "the server's certificate does not match its host name"
	}
	return "the server's TLS certificate could not be verified"
}

// unreachable reports a failure to open a connection: no route, refused,
// reset, or a name that does not resolve.
func unreachable(err error) bool {
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return true
	}
	var op *net.OpError
	if errors.As(err, &op) && (op.Op == "dial" || op.Op == "read" || op.Op == "write") {
		return true
	}
	for _, e := range []error{syscall.ECONNREFUSED, syscall.ECONNRESET, syscall.EHOSTUNREACH, syscall.ENETUNREACH} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// DiagnoseText classifies a raw error or log body.
func DiagnoseText(s string) Report {
	s = strings.TrimSpace(s)
	if s == "" {
		return Report{}
	}
	plain := flattenForMatch(extractErrorText(s))
	r := Report{KeyLines: keyLines(s)}
	switch {
	case ContextError(errors.New(plain)):
		r.Cause = CauseContext
		r.Summary = "the request does not fit the loaded context"
	case archName(plain) != "":
		r.Cause = CauseUnsupportedArch
		r.Arch = archName(plain)
		r.Summary = "unknown model architecture '" + r.Arch + "'"
	case tokenizerType(plain) != "":
		r.Cause = CauseUnsupportedTokenizer
		r.Tokenizer = tokenizerType(plain)
		r.Summary = tokenizerSummary(plain, r.Tokenizer)
	case looksOOM(plain):
		r.Cause = CauseOOM
		r.Summary = "out of memory"
	case looksBadModel(plain):
		r.Cause = CauseBadModel
		r.Summary = "the model file is missing, unreadable, or not a valid GGUF"
	case looksMissingBackend(plain):
		r.Cause = CauseMissingBackend
		r.Summary = "the GPU backend is missing or the devices are not visible"
	case looksTimeout(plain):
		r.Cause = CauseTimeout
		r.Summary = "the runner timed out or was not ready"
	default:
		r.Cause = CauseOther
		if line := firstKeySummary(r.KeyLines); line != "" {
			r.Summary = line
		} else {
			r.Summary = oneSentence(plain)
		}
	}
	if len(r.KeyLines) == 0 {
		r.KeyLines = fallbackLines(s)
	}
	return r
}

func archName(s string) string {
	if m := reArchQuoted.FindStringSubmatch(s); len(m) == 2 {
		return m[1]
	}
	if m := reArchDQuoted.FindStringSubmatch(s); len(m) == 2 {
		return m[1]
	}
	if m := reArchBare.FindStringSubmatch(s); len(m) == 2 {
		return strings.Trim(m[1], ".,;:")
	}
	return ""
}

func tokenizerType(s string) string {
	for _, re := range []*regexp.Regexp{rePreTokQuoted, rePreTokDQuoted, reTokQuoted, reTokDQuoted, rePreTokBare, reTokBare} {
		if m := re.FindStringSubmatch(s); len(m) == 2 {
			return strings.Trim(m[1], ".,;:")
		}
	}
	return ""
}

func tokenizerSummary(s, name string) string {
	l := strings.ToLower(s)
	if strings.Contains(l, "pre-tokenizer") {
		return "unknown pre-tokenizer type '" + name + "'"
	}
	return "unknown tokenizer '" + name + "'"
}

func looksOOM(s string) bool {
	s = strings.ToLower(s)
	for _, n := range []string{
		"out of memory",
		"out_of_memory",
		"outofmemory",
		"not enough gpu memory",
		"not enough memory",
		"cudamalloc failed",
		"hipmalloc failed",
		"failed to allocate buffer",
		"failed to allocate host",
		"failed to allocate device",
		"cannot allocate memory",
		"std::bad_alloc",
		"vk::outofhostmemory",
		"vk::outofdevicememory",
		"vk_error_out_of_device_memory",
		"vk_error_out_of_host_memory",
		"hiperroroutofmemory",
		"hsa_status_error_out_of_resources",
		"cuda error: out of memory",
	} {
		if strings.Contains(s, n) {
			return true
		}
	}
	if strings.Contains(s, "failed to allocate") && (strings.Contains(s, "vram") ||
		strings.Contains(s, "gpu") || strings.Contains(s, "cuda") ||
		strings.Contains(s, "hip") || strings.Contains(s, "metal") ||
		strings.Contains(s, "kv cache") || strings.Contains(s, "buffer")) {
		return true
	}
	return false
}

func looksBadModel(s string) bool {
	s = strings.ToLower(s)
	// "failed to load model" is too broad: llama.cpp prints it for an
	// unknown architecture as well.
	for _, n := range []string{
		"no such file or directory",
		"file not found",
		"model not found",
		"failed to open",
		"failed to read the model",
		"failed to read model",
		"invalid magic",
		"bad magic",
		"invalid gguf",
		"not a valid gguf",
		"not a gguf",
		"unexpected eof",
		"unexpected end of file",
		"corrupt gguf",
		"gguf file is truncated",
		"failed to load gguf",
	} {
		if strings.Contains(s, n) {
			return true
		}
	}
	if strings.Contains(s, "corrupt") && strings.Contains(s, "gguf") {
		return true
	}
	return false
}

func looksMissingBackend(s string) bool {
	s = strings.ToLower(s)
	for _, n := range []string{
		"no cuda-capable device",
		"no cuda devices",
		"cuda driver not found",
		"cuda error: no kernel image",
		"gpu support was not compiled",
		"ggml_cuda_init: failed",
		"failed to initialize cuda",
		"failed to initialize hip",
		"failed to initialize vulkan",
		"no hip devices",
		"no rocm-capable",
		"no vulkan devices",
		"unable to find a suitable device",
		"cannot find a suitable device",
		"vk::initializationfailed",
		"error opening /dev/kfd",
		"hsa_status_error",
	} {
		if strings.Contains(s, n) {
			return true
		}
	}
	if (strings.Contains(s, "cuda error") || strings.Contains(s, "hip error") ||
		strings.Contains(s, "vk::") || strings.Contains(s, "vulkan error")) && !looksOOM(s) {
		return true
	}
	return false
}

func looksTimeout(s string) bool {
	s = strings.ToLower(s)
	for _, n := range []string{
		"context deadline exceeded",
		"i/o timeout",
		"client.timeout",
		"timed out",
		"timeout exceeded",
		"waiting for runner to be ready",
		"runner not ready",
		"error waiting for runner",
	} {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

func isTimeout(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	var errno syscall.Errno
	if errors.As(err, &errno) && errors.Is(errno, syscall.ETIMEDOUT) {
		return true
	}
	return looksTimeout(err.Error())
}

// extractErrorText prefers a JSON error message when the body is JSON,
// then the original text, so both forms can be classified.
func extractErrorText(s string) string {
	if msg := jsonErrorMessage(s); msg != "" && msg != s {
		return s + "\n" + msg
	}
	return s
}

func jsonErrorMessage(s string) string {
	s = strings.TrimSpace(s)
	// A body may start with a prose prefix and then a JSON object.
	if i := strings.Index(s, "{"); i >= 0 {
		s = s[i:]
	}
	if s == "" || s[0] != '{' {
		return ""
	}
	var payload struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	if json.Unmarshal([]byte(s), &payload) != nil {
		return ""
	}
	if payload.Message != "" {
		return payload.Message
	}
	var asString string
	if json.Unmarshal(payload.Error, &asString) == nil && strings.TrimSpace(asString) != "" {
		return asString
	}
	var obj struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	}
	if json.Unmarshal(payload.Error, &obj) == nil && obj.Message != "" {
		return obj.Message
	}
	return ""
}

func flattenForMatch(s string) string {
	s = strings.ReplaceAll(s, `\n`, "\n")
	s = strings.ReplaceAll(s, `\r`, "")
	return restoreLogLines(s)
}

func restoreLogLines(s string) string {
	if strings.Contains(s, "\n") {
		return s
	}
	out := s
	for _, p := range logPrefixes {
		out = strings.ReplaceAll(out, " "+p, "\n"+p)
	}
	return out
}

func keyLines(s string) []string {
	lines := splitLogLines(s)
	var out []string
	seen := map[string]bool{}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || seen[line] {
			continue
		}
		if !isKeyLine(line) {
			continue
		}
		seen[line] = true
		out = append(out, line)
		if len(out) == 8 {
			break
		}
	}
	return out
}

func fallbackLines(s string) []string {
	lines := splitLogLines(s)
	var useful []string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		useful = append(useful, line)
	}
	if len(useful) == 0 {
		return nil
	}
	// The first line is often the HTTP wrapper; the last few are llama.cpp.
	if len(useful) > 6 {
		head := useful[0]
		tail := useful[len(useful)-5:]
		if head != tail[0] {
			return append([]string{head}, tail...)
		}
		return tail
	}
	return useful
}

func splitLogLines(s string) []string {
	s = flattenForMatch(s)
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Split(s, "\n")
}

func isKeyLine(line string) bool {
	l := strings.ToLower(strings.TrimSpace(line))
	if l == "" || l == "verbose output:" || l == "verbose output" {
		return false
	}
	for _, n := range []string{
		"error loading model",
		"unknown model architecture",
		"unknown pre-tokenizer",
		"unknown tokenizer",
		"error loading model vocabulary",
		"failed to load",
		"failed to allocate",
		"failed to open",
		"failed to read",
		"failed to initialize",
		"out of memory",
		"cuda error",
		"hip error",
		"vk::",
		"vulkan error",
		"no such file",
		"invalid magic",
		"not a valid gguf",
		"exiting due to model loading error",
		"gpu support was not compiled",
		"waiting for runner",
	} {
		if strings.Contains(l, n) {
			return true
		}
	}
	// llama.cpp E-level lines: "E name | ..." or "lvl_error" or a
	// leading " E " severity marker.
	if strings.HasPrefix(l, "e ") || strings.Contains(l, " e ") ||
		strings.Contains(l, "lvl_error") || strings.HasPrefix(l, "[e]") ||
		strings.Contains(l, " [e] ") {
		return true
	}
	return false
}

func firstKeySummary(lines []string) string {
	for _, line := range lines {
		// Prefer the llama.cpp cause over a generic "failed to load model".
		l := strings.ToLower(line)
		if strings.Contains(l, "unknown model architecture") ||
			strings.Contains(l, "unknown pre-tokenizer") ||
			strings.Contains(l, "unknown tokenizer") ||
			strings.Contains(l, "error loading model vocabulary") ||
			strings.Contains(l, "error loading model") ||
			strings.Contains(l, "out of memory") ||
			strings.Contains(l, "cuda error") ||
			strings.Contains(l, "hip error") {
			return oneSentence(line)
		}
	}
	if len(lines) > 0 {
		return oneSentence(lines[0])
	}
	return ""
}

func oneSentence(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return ""
	}
	// Drop a leading HTTP wrapper when a later clause is more useful.
	if i := strings.LastIndex(s, ": "); i >= 0 && i+2 < len(s) {
		rest := strings.TrimSpace(s[i+2:])
		if len(rest) >= 12 && len(rest) < 200 {
			s = rest
		}
	}
	if len(s) > 200 {
		s = s[:200]
		if i := strings.LastIndex(s, " "); i > 120 {
			s = s[:i]
		}
		s += "…"
	}
	return s
}
