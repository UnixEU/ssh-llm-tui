package httpx

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
)

// UsageMode decides whether chat requests ask for token counts
// (stream_options.include_usage).
type UsageMode int

const (
	// UsageAuto asks for usage, and stops asking after a server rejects
	// the field with a 400 that names it.
	UsageAuto UsageMode = iota
	// UsageOn always asks.
	UsageOn
	// UsageOff never asks.
	UsageOff
)

// ParseUsageMode reads "auto", "on" or "off". Empty is auto.
func ParseUsageMode(s string) (UsageMode, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "auto":
		return UsageAuto, nil
	case "on":
		return UsageOn, nil
	case "off":
		return UsageOff, nil
	}
	return UsageAuto, fmt.Errorf("stream_usage %q must be auto, on or off", s)
}

// ChatRequest is the body of a chat completions call.
type ChatRequest struct {
	Model         string            `json:"model"`
	Messages      []backend.Message `json:"messages"`
	Stream        bool              `json:"stream,omitempty"`
	StreamOptions *StreamOptions    `json:"stream_options,omitempty"`
}

// StreamOptions is the stream_options object.
type StreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// ChatStream starts a streaming chat completion at path. Events are sent
// until Done or Err, then the channel is closed. The call does not block on
// the network. Cancelling ctx stops the stream.
func (c *Client) ChatStream(ctx context.Context, path, model string, messages []backend.Message) <-chan backend.StreamEvent {
	out := make(chan backend.StreamEvent)
	go func() {
		defer close(out)
		c.stream(ctx, path, model, messages, out)
	}()
	return out
}

func (c *Client) wantUsage() bool {
	switch c.usage {
	case UsageOff:
		return false
	case UsageOn:
		return true
	}
	return !c.usageLocked.Load()
}

func (c *Client) stream(ctx context.Context, path, model string, messages []backend.Message, out chan<- backend.StreamEvent) {
	resp, err := c.openStream(ctx, path, model, messages, c.wantUsage())
	if err != nil {
		send(ctx, out, backend.StreamEvent{Err: err})
		return
	}
	defer resp.Body.Close()
	if !OK(resp) {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if c.usage == UsageAuto && c.wantUsage() && resp.StatusCode == http.StatusBadRequest && namesUsageField(b) {
			// The server does not know include_usage. Ask once without
			// it, and stay without it for this backend.
			c.usageLocked.Store(true)
			resp, err = c.openStream(ctx, path, model, messages, false)
			if err != nil {
				send(ctx, out, backend.StreamEvent{Err: err})
				return
			}
			defer resp.Body.Close()
			if OK(resp) {
				c.readStream(ctx, resp.Body, out)
				return
			}
			b, _ = io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		}
		send(ctx, out, backend.StreamEvent{Err: c.StatusError("chat", path, resp, b)})
		return
	}
	c.readStream(ctx, resp.Body, out)
}

func (c *Client) openStream(ctx context.Context, path, model string, messages []backend.Message, usage bool) (*http.Response, error) {
	creq := ChatRequest{Model: model, Messages: messages, Stream: true}
	if usage {
		creq.StreamOptions = &StreamOptions{IncludeUsage: true}
	}
	body, err := json.Marshal(creq)
	if err != nil {
		return nil, err
	}
	req, err := c.NewRequest(ctx, http.MethodPost, path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("chat: %w", err)
	}
	return resp, nil
}

// namesUsageField reports whether a 400 body complains about the usage
// option, as opposed to some other bad request.
func namesUsageField(body []byte) bool {
	s := strings.ToLower(string(body))
	return strings.Contains(s, "stream_options") || strings.Contains(s, "include_usage")
}

func (c *Client) readStream(ctx context.Context, body io.Reader, out chan<- backend.StreamEvent) {
	reader := bufio.NewReader(body)
	peek, err := reader.Peek(1)
	if err != nil {
		if errors.Is(err, io.EOF) {
			send(ctx, out, backend.StreamEvent{Err: backend.ErrInterruptedReply})
			return
		}
		send(ctx, out, backend.StreamEvent{Err: c.scrub(fmt.Errorf("chat: read: %w", err))})
		return
	}
	if peek[0] == '{' {
		raw, err := io.ReadAll(io.LimitReader(reader, 8<<20))
		if err != nil {
			send(ctx, out, backend.StreamEvent{Err: c.scrub(fmt.Errorf("chat: read: %w", err))})
			return
		}
		ev, err := eventFromJSON(raw)
		if err != nil {
			send(ctx, out, backend.StreamEvent{Err: err})
			return
		}
		if ev.Err != nil {
			send(ctx, out, backend.StreamEvent{Err: c.scrub(ev.Err)})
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
	finished := false
	for sc.Scan() {
		if ctx.Err() != nil {
			send(ctx, out, backend.StreamEvent{Err: ctx.Err()})
			return
		}
		line := strings.TrimSpace(strings.TrimRight(sc.Text(), "\r"))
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
			send(ctx, out, backend.StreamEvent{Err: c.scrub(ev.Err)})
			return
		}
		finished = finished || ev.FinishReason != ""
		if ev.Content == "" && ev.Reasoning == "" && ev.Usage == nil {
			continue
		}
		if !send(ctx, out, ev) {
			return
		}
	}
	if err := sc.Err(); err != nil {
		send(ctx, out, backend.StreamEvent{Err: c.scrub(fmt.Errorf("chat: stream: %w", err))})
		return
	}
	if !finished {
		send(ctx, out, backend.StreamEvent{Err: backend.ErrInterruptedReply})
		return
	}
	send(ctx, out, backend.StreamEvent{Done: true})
}

func send(ctx context.Context, out chan<- backend.StreamEvent, ev backend.StreamEvent) bool {
	select {
	case <-ctx.Done():
		return false
	case out <- ev:
		return true
	}
}
