// Package backend defines what ssh-llm-tui needs from an inference server:
// a small core interface every backend implements, optional interfaces for
// features only some backends have, and a capability set that tells the UI
// which of them to offer. It also holds the types shared by all backends
// (models, chat messages, stream events, HTTP errors) and the classifier
// that turns load errors into a cause and a hint.
package backend

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Model is one model a backend can serve, as its model list reports it.
// ID is the backend's own reference and is passed unchanged to API calls.
type Model struct {
	ID            string
	OwnedBy       string
	Parameters    string
	Quantization  string
	Architecture  string
	Size          string
	ContextWindow int
	// State is what the server reports about the model when it differs by
	// model, such as "loaded" or "failed to load" on a llama.cpp router.
	// Empty when the backend does not say.
	State string
	// NoVision is true when the backend reports that the model takes no
	// images. False means it may, or that the backend does not say.
	NoVision bool
}

// Summary is a short second line for the picker.
func (m Model) Summary() string {
	parts := make([]string, 0, 6)
	if m.State != "" {
		parts = append(parts, m.State)
	}
	if m.Parameters != "" {
		parts = append(parts, m.Parameters)
	}
	if m.Quantization != "" {
		parts = append(parts, m.Quantization)
	}
	if m.Architecture != "" {
		parts = append(parts, m.Architecture)
	}
	if m.Size != "" {
		parts = append(parts, m.Size)
	}
	if m.ContextWindow > 0 {
		parts = append(parts, fmt.Sprintf("ctx %d", m.ContextWindow))
	}
	if len(parts) == 0 {
		return "local model"
	}
	return strings.Join(parts, " · ")
}

// Message is one chat turn. Reasoning is never sent back.
// Text-only messages marshal content as a JSON string. Parts marshal content
// as an OpenAI content array (text plus image_url).
type Message struct {
	Role    string        `json:"-"`
	Content string        `json:"-"`
	Parts   []ContentPart `json:"-"`
}

// ContentPart is one OpenAI-style content element.
type ContentPart struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *ImageURL `json:"image_url,omitempty"`
}

// ImageURL is a data URL the backend can decode.
type ImageURL struct {
	URL string `json:"url"`
}

// MarshalJSON keeps text-only content a JSON string.
func (m Message) MarshalJSON() ([]byte, error) {
	payload := struct {
		Role    string `json:"role"`
		Content any    `json:"content"`
	}{Role: m.Role, Content: m.Content}
	if len(m.Parts) > 0 {
		payload.Content = m.Parts
	}
	return json.Marshal(payload)
}

// ImagePart builds a data-URL image part.
func ImagePart(mime string, data []byte) ContentPart {
	return ContentPart{
		Type:     "image_url",
		ImageURL: &ImageURL{URL: "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)},
	}
}

// VisionRejected reports whether an error means this model cannot take images.
func VisionRejected(err error) bool {
	if err == nil {
		return false
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
		if httpErr.Status < 400 {
			return false
		}
	} else if !looksVisionText(err.Error()) {
		return false
	}
	return looksVisionText(err.Error())
}

func looksVisionText(s string) bool {
	s = strings.ToLower(s)
	for _, n := range []string{"image", "multimodal", "mmproj", "vision", "image_url"} {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

// ErrInterruptedReply indicates an EOF without a completion signal.
var ErrInterruptedReply = errors.New("reply interrupted before the backend reported completion")

// StreamEvent is one step of a streaming completion.
type StreamEvent struct {
	FinishReason string
	Content      string
	Reasoning    string
	// Usage is set on the event that carries the token counts, usually
	// the last chunk before [DONE].
	Usage *Usage
	Err   error
	Done  bool
}

// Usage is what the backend reports for one request. llama.cpp sends
// usage when stream_options.include_usage is set, and timings on the last
// chunk either way.
type Usage struct {
	PromptTokens     int
	CompletionTokens int
	CachedTokens     int
	// TokensPerSecond is the generation speed, 0 when unknown.
	TokensPerSecond float64
}

// Total is prompt plus completion tokens: the context in use after the reply.
func (u Usage) Total() int { return u.PromptTokens + u.CompletionTokens }

// ContextError reports whether err is the backend refusing a request that
// does not fit the loaded context (llama.cpp exceed_context_size_error).
func ContextError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "exceed_context_size") || strings.Contains(s, "exceeds the available context size") ||
		strings.Contains(s, "context length") && strings.Contains(s, "exceed")
}

// HTTPError is a non-2xx response from a backend.
type HTTPError struct {
	Op     string
	Path   string
	Status int
	Body   string
	// RetryAfter is the Retry-After header of a 429 or 503, as sent.
	RetryAfter string
}

func (e *HTTPError) Error() string {
	msg := fmt.Sprintf("%s %s: HTTP %d", e.Op, e.Path, e.Status)
	if e.Body != "" {
		msg += ": " + e.Body
	}
	return msg
}
