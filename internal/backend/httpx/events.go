package httpx

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
)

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
		ev.FinishReason = string(chunk.Choices[0].FinishReason)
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
		FinishReason looseString `json:"finish_reason"`
		Delta        struct {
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
