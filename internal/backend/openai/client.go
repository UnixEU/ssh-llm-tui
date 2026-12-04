// Package openai is the backend for any server that speaks the standard
// OpenAI-style HTTP API: GET {url}/models and POST {url}/chat/completions
// with a streamed reply. It offers chat and the model list, nothing else.
// The model is already loaded and configured on the server, so there is no
// load, unload, pull or context configuration, and the server's memory is
// not this host's.
package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
	"github.com/UnixEU/ssh-llm-tui/internal/backend/httpx"
	"github.com/UnixEU/ssh-llm-tui/internal/secret"
)

const (
	pathModels = "/models"
	pathChat   = "/chat/completions"

	userAgent = "ssh-llm-tui"

	maxList = 8 << 20
)

// Caps is the capability set of an openai backend.
const Caps = backend.CapChat | backend.CapListModels

// Options configures a Client.
type Options struct {
	// BaseURL is the API base, usually ending in /v1. /models and
	// /chat/completions are appended to it.
	BaseURL        string
	APIKey         secret.Secret
	RequestTimeout time.Duration
	// StreamUsage is the include_usage policy; the zero value is auto.
	StreamUsage httpx.UsageMode
	// ContextWindow is the context size shown in the gauge. The API cannot
	// report it, so zero means unknown.
	ContextWindow      int
	AllowInsecureKey   bool
	CAFile             string
	InsecureSkipVerify bool
	// HTTP replaces the default client, for tests.
	HTTP *http.Client
}

// Client is an openai backend. It is safe for concurrent use.
type Client struct {
	hx             *httpx.Client
	requestTimeout time.Duration
	contextWindow  int
}

// New returns a client. Errors never contain the key.
func New(opts Options) (*Client, error) {
	hx, err := httpx.New(httpx.Options{
		BaseURL:            opts.BaseURL,
		APIKey:             opts.APIKey,
		AllowInsecureKey:   opts.AllowInsecureKey,
		CAFile:             opts.CAFile,
		InsecureSkipVerify: opts.InsecureSkipVerify,
		StreamUsage:        opts.StreamUsage,
		UserAgent:          userAgent,
		HTTP:               opts.HTTP,
	})
	if err != nil {
		return nil, fmt.Errorf("openai: %w", err)
	}
	return &Client{hx: hx, requestTimeout: opts.RequestTimeout, contextWindow: opts.ContextWindow}, nil
}

// Kind names the backend type.
func (c *Client) Kind() string { return "openai" }

// Caps reports chat and the model list.
func (c *Client) Caps() backend.Caps { return Caps }

// DisplayName is the model id as the server lists it.
func (c *Client) DisplayName(id string) string { return strings.TrimSpace(id) }

// SameModel reports whether two ids are the same. Ids are case sensitive.
func (c *Client) SameModel(a, b string) bool {
	return strings.TrimSpace(a) == strings.TrimSpace(b)
}

type modelList struct {
	Data []struct {
		ID      string `json:"id"`
		OwnedBy string `json:"owned_by"`
	} `json:"data"`
}

// ListModels returns the models the server offers, sorted by id. The slice
// is never nil.
func (c *Client) ListModels(ctx context.Context) ([]backend.Model, error) {
	ctx, cancel := httpx.WithTimeout(ctx, c.requestTimeout)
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
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxList))
	if err != nil {
		return nil, fmt.Errorf("list models: read body: %w", err)
	}
	if !httpx.OK(resp) {
		return nil, c.hx.StatusError("list models", pathModels, resp, body)
	}
	var payload modelList
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("list models: the reply is not an OpenAI model list; check that the url is the API base, usually ending in /v1")
	}
	models := make([]backend.Model, 0, len(payload.Data))
	for _, item := range payload.Data {
		if strings.TrimSpace(item.ID) == "" {
			continue
		}
		models = append(models, backend.Model{ID: item.ID, OwnedBy: item.OwnedBy, ContextWindow: c.contextWindow})
	}
	sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
	return models, nil
}

// ChatStream starts a streaming chat completion. Events are sent until Done
// or Err, then the channel is closed. Cancelling ctx stops the stream.
func (c *Client) ChatStream(ctx context.Context, model string, messages []backend.Message) <-chan backend.StreamEvent {
	return c.hx.ChatStream(ctx, pathChat, model, messages)
}

// URL is the base address, without user info or query, for messages.
func (c *Client) URL() string { return c.hx.URL() }
