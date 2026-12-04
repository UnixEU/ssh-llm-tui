package llamacpp

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
)

// llama-server answers errors as
//
//	{"error":{"code":400,"message":"...","type":"invalid_request_error"}}
//
// with these types and messages (build b12995):
//
//	400 exceed_context_size_error  "request (N tokens) exceeds the available context size (M tokens), try increasing it"
//	400 invalid_request_error      "model 'x' not found"            (router, unknown model)
//	400 invalid_request_error      "model is not loaded"            (router without autoload)
//	400 invalid_request_error      "model is not running"           (router unload)
//	400 invalid_request_error      "model is already running"       (router load)
//	404 not_found_error            "File Not Found"                 (route missing, or router load of an unknown model)
//	500 server_error               "model name=x failed to load"    (router, the child exited)
//	503 unavailable_error          "Loading model"                  (single, still starting)
//	503 unavailable_error          "no slot available"              (/slots?fail_on_no_slot)
//	401 authentication_error       "Invalid API Key"
//
// The reason a model failed to load (out of memory, unknown architecture
// or pre-tokenizer, a bad file) is only in the server's log. When an error
// text does carry it, the generic heuristics in package backend find it.
type errorBody struct {
	Error struct {
		Code         int    `json:"code"`
		Message      string `json:"message"`
		Type         string `json:"type"`
		NPromptToken int    `json:"n_prompt_tokens"`
		NCtx         int    `json:"n_ctx"`
	} `json:"error"`
}

var reUnknownModel = regexp.MustCompile(`(?i)model '([^']*)' not found|model is not found`)

func asHTTP(err error, he **backend.HTTPError) bool { return errors.As(err, he) }

// errorMessage is the JSON error message of an HTTP error, or "".
func errorMessage(err error) string {
	var he *backend.HTTPError
	if !asHTTP(err, &he) {
		return ""
	}
	return parseErrorBody(he.Body).Error.Message
}

func parseErrorBody(body string) errorBody {
	var b errorBody
	_ = json.Unmarshal([]byte(strings.TrimSpace(body)), &b)
	return b
}

// classify tags err as a llamacpp error and names the cause when the
// server's reply makes it certain. Anything else is left to the generic
// classifier. Already classified errors are returned unchanged.
func classify(err error) error {
	if err == nil {
		return nil
	}
	var ce *backend.ClassifiedError
	if errors.As(err, &ce) {
		return err
	}
	tag := func(cause backend.Cause, summary string) error {
		return &backend.ClassifiedError{Kind: kindName, Cause: cause, Summary: summary, Err: err}
	}
	var he *backend.HTTPError
	if !asHTTP(err, &he) {
		return tag(backend.CauseOther, "")
	}
	b := parseErrorBody(he.Body)
	msg := strings.ToLower(b.Error.Message)
	switch {
	case b.Error.Type == "exceed_context_size_error" || backend.ContextError(err):
		sum := "the conversation does not fit the server's context"
		if b.Error.NCtx > 0 && b.Error.NPromptToken > 0 {
			sum = fmt.Sprintf("the conversation (%d tokens) does not fit the server's context (%d tokens per slot)", b.Error.NPromptToken, b.Error.NCtx)
		}
		return tag(backend.CauseContext, sum)
	case he.Status == http.StatusBadRequest && reUnknownModel.MatchString(msg):
		return tag(backend.CauseModelNotFound, "the server does not know this model")
	case he.Status == http.StatusBadRequest && strings.Contains(msg, "model is not loaded"):
		return tag(backend.CauseNotLoaded, "the model is not loaded on the server, and the server does not load models on request")
	case strings.Contains(msg, "failed to load"):
		return tag(backend.CauseLoadFailed, "the server could not load the model")
	case he.Status == http.StatusServiceUnavailable && strings.Contains(msg, "no slot available"):
		return tag(backend.CauseNoSlot, "every slot on the server is busy")
	case he.Status == http.StatusServiceUnavailable && strings.Contains(msg, "loading"):
		return tag(backend.CauseLoading, "the server is still loading the model")
	}
	return tag(backend.CauseOther, "")
}
