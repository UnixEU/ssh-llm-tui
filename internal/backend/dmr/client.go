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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
	"github.com/UnixEU/ssh-llm-tui/internal/backend/httpx"
)

const (
	pathModels = "/engines/v1/models"
	pathChat   = "/engines/v1/chat/completions"
	pathUnload = "/engines/unload"

	preloadHeader = "X-Preload-Only"
	userAgent     = "ssh-llm-tui/1.5.1"
)

// Client is a DMR HTTP client. It is safe for concurrent use.
type Client struct {
	hx             *httpx.Client
	requestTimeout time.Duration
	warmTimeout    time.Duration
}

// Options configures a Client.
type Options struct {
	BaseURL        string
	HTTP           *http.Client
	RequestTimeout time.Duration
	WarmTimeout    time.Duration
	// StreamUsage is the include_usage policy; the zero value is auto.
	StreamUsage httpx.UsageMode
	// CAFile and InsecureSkipVerify are the TLS settings for an https URL.
	CAFile             string
	InsecureSkipVerify bool
}

// New returns a client. BaseURL is the DMR origin, without a path prefix; a
// path on it is ignored.
func New(opts Options) (*Client, error) {
	u, err := url.Parse(strings.TrimSpace(opts.BaseURL))
	if err != nil {
		return nil, fmt.Errorf("dmr base url: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("dmr base url %q must be an absolute http(s) URL", opts.BaseURL)
	}
	hx, err := httpx.New(httpx.Options{
		BaseURL:            u.Scheme + "://" + u.Host,
		HTTP:               opts.HTTP,
		StreamUsage:        opts.StreamUsage,
		CAFile:             opts.CAFile,
		InsecureSkipVerify: opts.InsecureSkipVerify,
		UserAgent:          userAgent,
	})
	if err != nil {
		return nil, fmt.Errorf("dmr: %w", err)
	}
	return &Client{
		hx:             hx,
		requestTimeout: opts.RequestTimeout,
		warmTimeout:    opts.WarmTimeout,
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

	req, err := c.hx.NewRequest(ctx, http.MethodGet, pathModels, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.hx.Do(req)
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

	body, err := json.Marshal(httpx.ChatRequest{
		Model:    model,
		Messages: []backend.Message{},
	})
	if err != nil {
		return err
	}
	req, err := c.hx.NewRequest(ctx, http.MethodPost, pathChat, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(preloadHeader, "true")

	resp, err := c.hx.Do(req)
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
	req, err := c.hx.NewRequest(ctx, http.MethodPost, pathUnload, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.hx.Do(req)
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
	return c.hx.ChatStream(ctx, pathChat, model, messages)
}

func (c *Client) withTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return httpx.WithTimeout(ctx, d)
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

type unloadResponse struct {
	UnloadedRunners int `json:"unloaded_runners"`
}
