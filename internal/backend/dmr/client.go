// Package dmr is the Docker Model Runner backend. It talks to DMR over HTTP
// and implements every optional interface of package backend.
//
// The client is written against DMR v1.2.9 (image docker/model-runner, CUDA),
// whose routes are registered under InferencePrefix "/engines":
//
//   - GET  /engines/v1/models
//     OpenAI model list. Documented at
//     https://docs.docker.com/ai/model-runner/api-reference/
//   - POST /engines/v1/chat/completions
//     OpenAI chat completions, including stream:true.
//     Header X-Preload-Only: true loads the model into memory and returns
//     before inference. That is what the docker model CLI uses to warm a
//     model (cmd/cli/desktop/desktop.go Preload). The server handles it in
//     pkg/inference/scheduling/http_handler.go (tag v1.2.9).
//   - POST /engines/unload
//     Body {"all":true} stops unused runners.
//     https://github.com/docker/model-runner/blob/v1.2.9/pkg/inference/scheduling/http_handler.go
//     https://github.com/docker/model-runner/blob/v1.2.9/pkg/inference/api.go
//
// POST /models/load is not a warm call. In v1.2.9 it imports a model from a
// tar stream (docker model load). This client does not call it.
//
// Unload skips runners that are inside an inference request. DMR's loader
// only evicts runners whose reference count is zero.
package dmr

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
)

const (
	pathModels = "/engines/v1/models"
	pathChat   = "/engines/v1/chat/completions"
	pathUnload = "/engines/unload"

	preloadHeader = "X-Preload-Only"
	userAgent     = "ssh-llm-tui/1.4.5"
)

// Client is a DMR HTTP client. It is safe for concurrent use.
type Client struct {
	baseURL        string
	http           *http.Client
	requestTimeout time.Duration
	warmTimeout    time.Duration
	noUsage        bool
}

// Options configures a Client.
type Options struct {
	BaseURL        string
	HTTP           *http.Client
	RequestTimeout time.Duration
	WarmTimeout    time.Duration
	// NoUsage leaves stream_options out of chat requests, for backends
	// that reject the field.
	NoUsage bool
}

// New returns a client. baseURL is the DMR origin, without a path prefix.
func New(opts Options) (*Client, error) {
	base := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	u, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("dmr base url: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("dmr base url %q must be an absolute http(s) URL", opts.BaseURL)
	}
	hc := opts.HTTP
	if hc == nil {
		hc = &http.Client{
			Transport: &http.Transport{
				Proxy:               http.ProxyFromEnvironment,
				DisableCompression:  true,
				IdleConnTimeout:     90 * time.Second,
				TLSHandshakeTimeout: 10 * time.Second,
				ForceAttemptHTTP2:   false,
			},
		}
	}
	return &Client{
		baseURL:        base,
		http:           hc,
		requestTimeout: opts.RequestTimeout,
		warmTimeout:    opts.WarmTimeout,
		noUsage:        opts.NoUsage,
	}, nil
}

// Kind names the backend type.
func (c *Client) Kind() string { return "dmr" }

// Caps reports what DMR supports: everything the app knows how to use.
func (c *Client) Caps() backend.Caps { return Caps }

// Caps is the capability set of a DMR backend. CapLocalResources is the
// default; config narrows it when the runner is on another host.
const Caps = backend.CapChat | backend.CapListModels | backend.CapLoad | backend.CapUnload |
	backend.CapConfigure | backend.CapReadCtx | backend.CapRunning | backend.CapPull |
	backend.CapLocalResources

// DisplayName is the id shown in the TUI. DMR lists models as
// "docker.io/ai/gpt-oss:20b"; the picker shows "ai/gpt-oss:20b".
// API calls still use the full id unchanged.
func (c *Client) DisplayName(id string) string { return DisplayName(id) }

// SameModel reports whether two DMR model references name the same model,
// ignoring the default registry prefix.
func (c *Client) SameModel(a, b string) bool { return SameModel(a, b) }

// DisplayName strips the default registry prefix from a DMR model id.
func DisplayName(id string) string {
	id = strings.TrimSpace(id)
	for _, prefix := range []string{"docker.io/", "index.docker.io/"} {
		if strings.HasPrefix(id, prefix) {
			return strings.TrimPrefix(id, prefix)
		}
	}
	return id
}

// SameModel reports whether two DMR model references name the same model,
// ignoring the default registry prefix.
func SameModel(a, b string) bool {
	return strings.EqualFold(DisplayName(a), DisplayName(b))
}

// ListModels returns models already pulled into DMR. The slice is empty when
// DMR has no models. It is never nil.
func (c *Client) ListModels(ctx context.Context) ([]backend.Model, error) {
	ctx, cancel := c.withTimeout(ctx, c.requestTimeout)
	defer cancel()

	req, err := c.newRequest(ctx, http.MethodGet, pathModels, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("list models: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("list models: read body: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &backend.HTTPError{Op: "list models", Path: pathModels, Status: resp.StatusCode, Body: backend.ErrorBody(body)}
	}

	var payload openAIList
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("list models: decode: %w", err)
	}
	models := make([]backend.Model, 0, len(payload.Data))
	for _, item := range payload.Data {
		if strings.TrimSpace(item.ID) == "" {
			continue
		}
		m := backend.Model{ID: item.ID, OwnedBy: item.OwnedBy}
		if item.DMR != nil {
			m.Parameters = string(item.DMR.Parameters)
			m.Quantization = string(item.DMR.Quantization)
			m.Architecture = string(item.DMR.Architecture)
			m.Size = string(item.DMR.Size)
			if item.DMR.ContextWindow != nil {
				m.ContextWindow = int(*item.DMR.ContextWindow)
			}
		}
		models = append(models, m)
	}
	sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
	return models, nil
}

// Warm loads model into the inference runner and returns when DMR says the
// runner is ready. It does not generate text.
func (c *Client) Warm(ctx context.Context, model string) error {
	ctx, cancel := c.withTimeout(ctx, c.warmTimeout)
	defer cancel()

	body, err := json.Marshal(chatRequest{
		Model:    model,
		Messages: []backend.Message{},
	})
	if err != nil {
		return err
	}
	req, err := c.newRequest(ctx, http.MethodPost, pathChat, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(preloadHeader, "true")

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("warm %s: %w", model, err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &backend.HTTPError{Op: "warm " + model, Path: pathChat, Status: resp.StatusCode, Body: backend.ErrorBody(respBody)}
	}
	return nil
}

// UnloadAll asks DMR to stop every runner that is not currently in a request.
// The returned count is unloaded_runners from the JSON body.
func (c *Client) UnloadAll(ctx context.Context) (int, error) {
	ctx, cancel := c.withTimeout(ctx, c.requestTimeout)
	defer cancel()

	body := []byte(`{"all":true}`)
	req, err := c.newRequest(ctx, http.MethodPost, pathUnload, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("unload: %w", err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return 0, fmt.Errorf("unload: read body: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, &backend.HTTPError{Op: "unload", Path: pathUnload, Status: resp.StatusCode, Body: backend.ErrorBody(respBody)}
	}
	if len(bytes.TrimSpace(respBody)) == 0 {
		return 0, nil
	}
	var parsed unloadResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return 0, fmt.Errorf("unload: decode: %w", err)
	}
	return parsed.UnloadedRunners, nil
}

// ChatStream starts a streaming chat completion. Events are sent until Done
// or Err, then the channel is closed. The call itself does not block on the
// network. Cancelling ctx stops the stream.
func (c *Client) ChatStream(ctx context.Context, model string, messages []backend.Message) <-chan backend.StreamEvent {
	out := make(chan backend.StreamEvent)
	go func() {
		defer close(out)
		c.stream(ctx, model, messages, out)
	}()
	return out
}

func (c *Client) stream(ctx context.Context, model string, messages []backend.Message, out chan<- backend.StreamEvent) {
	creq := chatRequest{
		Model:    model,
		Messages: messages,
		Stream:   true,
	}
	if !c.noUsage {
		creq.StreamOptions = &streamOptions{IncludeUsage: true}
	}
	body, err := json.Marshal(creq)
	if err != nil {
		send(ctx, out, backend.StreamEvent{Err: err})
		return
	}
	req, err := c.newRequest(ctx, http.MethodPost, pathChat, bytes.NewReader(body))
	if err != nil {
		send(ctx, out, backend.StreamEvent{Err: err})
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")

	resp, err := c.http.Do(req)
	if err != nil {
		send(ctx, out, backend.StreamEvent{Err: fmt.Errorf("chat: %w", err)})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		send(ctx, out, backend.StreamEvent{Err: &backend.HTTPError{Op: "chat", Path: pathChat, Status: resp.StatusCode, Body: backend.ErrorBody(b)}})
		return
	}

	reader := bufio.NewReader(resp.Body)
	peek, err := reader.Peek(1)
	if err != nil {
		if errors.Is(err, io.EOF) {
			send(ctx, out, backend.StreamEvent{Done: true})
			return
		}
		send(ctx, out, backend.StreamEvent{Err: fmt.Errorf("chat: read: %w", err)})
		return
	}
	if peek[0] == '{' {
		raw, err := io.ReadAll(io.LimitReader(reader, 8<<20))
		if err != nil {
			send(ctx, out, backend.StreamEvent{Err: fmt.Errorf("chat: read: %w", err)})
			return
		}
		ev, err := eventFromJSON(raw)
		if err != nil {
			send(ctx, out, backend.StreamEvent{Err: err})
			return
		}
		if ev.Content != "" || ev.Reasoning != "" || ev.Usage != nil {
			if !send(ctx, out, ev) {
				return
			}
		}
		send(ctx, out, backend.StreamEvent{Done: true})
		return
	}

	sc := bufio.NewScanner(reader)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		if ctx.Err() != nil {
			send(ctx, out, backend.StreamEvent{Err: ctx.Err()})
			return
		}
		line := strings.TrimRight(sc.Text(), "\r")
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ":") || strings.HasPrefix(line, "event:") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			send(ctx, out, backend.StreamEvent{Done: true})
			return
		}
		ev, err := eventFromJSON([]byte(data))
		if err != nil {
			send(ctx, out, backend.StreamEvent{Err: fmt.Errorf("chat: decode chunk: %w", err)})
			return
		}
		if ev.Err != nil {
			send(ctx, out, ev)
			return
		}
		if ev.Content == "" && ev.Reasoning == "" && ev.Usage == nil {
			continue
		}
		if !send(ctx, out, ev) {
			return
		}
	}
	if err := sc.Err(); err != nil {
		send(ctx, out, backend.StreamEvent{Err: fmt.Errorf("chat: stream: %w", err)})
		return
	}
	send(ctx, out, backend.StreamEvent{Done: true})
}

func eventFromJSON(raw []byte) (backend.StreamEvent, error) {
	var chunk streamChunk
	if err := json.Unmarshal(raw, &chunk); err != nil {
		return backend.StreamEvent{}, err
	}
	if chunk.Error != nil && chunk.Error.Message != "" {
		return backend.StreamEvent{Err: errors.New(chunk.Error.Message)}, nil
	}
	ev := backend.StreamEvent{Usage: chunk.usage()}
	if len(chunk.Choices) > 0 {
		delta := chunk.Choices[0].Delta
		msg := chunk.Choices[0].Message
		ev.Content = firstText(string(delta.Content), string(msg.Content))
		// gpt-oss (and some llama.cpp builds) stream chain-of-thought in
		// reasoning or reasoning_content. Either may be null, a string, or
		// some other JSON type. Non-strings are ignored so a chunk cannot
		// abort the reply.
		ev.Reasoning = firstText(
			string(delta.Reasoning),
			string(delta.ReasoningContent),
			string(msg.Reasoning),
			string(msg.ReasoningContent),
		)
	}
	return ev, nil
}

func firstText(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func send(ctx context.Context, out chan<- backend.StreamEvent, ev backend.StreamEvent) bool {
	select {
	case <-ctx.Done():
		return false
	case out <- ev:
		return true
	}
}

func (c *Client) newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	u, err := url.Parse(c.baseURL)
	if err != nil {
		return nil, err
	}
	ref := &url.URL{Path: path}
	req, err := http.NewRequestWithContext(ctx, method, u.ResolveReference(ref).String(), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	return req, nil
}

func (c *Client) withTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}

type openAIList struct {
	Object string        `json:"object"`
	Data   []openAIModel `json:"data"`
}

type openAIModel struct {
	ID      string   `json:"id"`
	OwnedBy string   `json:"owned_by"`
	DMR     *dmrMeta `json:"dmr"`
}

type dmrMeta struct {
	ContextWindow *float64   `json:"context_window"`
	Architecture  flexString `json:"architecture"`
	Parameters    flexString `json:"parameters"`
	Quantization  flexString `json:"quantization"`
	Size          flexString `json:"size"`
}

type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return nil
	}
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = flexString(s)
		return nil
	}
	*f = flexString(strings.TrimSpace(string(b)))
	return nil
}

type chatRequest struct {
	Model         string            `json:"model"`
	Messages      []backend.Message `json:"messages"`
	Stream        bool              `json:"stream,omitempty"`
	StreamOptions *streamOptions    `json:"stream_options,omitempty"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type unloadResponse struct {
	UnloadedRunners int `json:"unloaded_runners"`
}

// looseString decodes a JSON string. Null and non-strings become empty
// instead of failing the decode, so an odd delta cannot break the stream.
type looseString string

func (s *looseString) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		return nil
	}
	if b[0] != '"' {
		return nil
	}
	var v string
	if err := json.Unmarshal(b, &v); err != nil {
		return nil
	}
	*s = looseString(v)
	return nil
}

type streamChunk struct {
	Choices []struct {
		Delta struct {
			Content          looseString `json:"content"`
			Reasoning        looseString `json:"reasoning"`
			ReasoningContent looseString `json:"reasoning_content"`
		} `json:"delta"`
		Message struct {
			Content          looseString `json:"content"`
			Reasoning        looseString `json:"reasoning"`
			ReasoningContent looseString `json:"reasoning_content"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
	Usage *struct {
		PromptTokens        int `json:"prompt_tokens"`
		CompletionTokens    int `json:"completion_tokens"`
		PromptTokensDetails *struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	// Timings is llama.cpp's own report on the last chunk.
	Timings *struct {
		PromptN            int     `json:"prompt_n"`
		CacheN             int     `json:"cache_n"`
		PredictedN         int     `json:"predicted_n"`
		PredictedPerSecond float64 `json:"predicted_per_second"`
	} `json:"timings"`
}

// usage merges usage and timings. Usage wins for the counts; timings fill
// in when usage is missing and always give the speed.
func (c streamChunk) usage() *backend.Usage {
	if c.Usage == nil && c.Timings == nil {
		return nil
	}
	var u backend.Usage
	if c.Usage != nil {
		u.PromptTokens = c.Usage.PromptTokens
		u.CompletionTokens = c.Usage.CompletionTokens
		if c.Usage.PromptTokensDetails != nil {
			u.CachedTokens = c.Usage.PromptTokensDetails.CachedTokens
		}
	}
	if t := c.Timings; t != nil {
		if c.Usage == nil {
			u.PromptTokens = t.PromptN + t.CacheN
			u.CompletionTokens = t.PredictedN
			u.CachedTokens = t.CacheN
		}
		u.TokensPerSecond = t.PredictedPerSecond
	}
	if u.PromptTokens == 0 && u.CompletionTokens == 0 {
		return nil
	}
	return &u
}
