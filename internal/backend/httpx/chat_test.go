package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
	"github.com/UnixEU/ssh-llm-tui/internal/secret"
)

func collect(t *testing.T, ch <-chan backend.StreamEvent) (text string, usage *backend.Usage, done bool, err error) {
	t.Helper()
	for ev := range ch {
		if ev.Err != nil {
			return text, usage, done, ev.Err
		}
		text += ev.Content
		if ev.Usage != nil {
			usage = ev.Usage
		}
		done = done || ev.Done
	}
	return
}

var msgs = []backend.Message{{Role: "user", Content: "hi"}}

func sse(w http.ResponseWriter, lines ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, l := range lines {
		_, _ = io.WriteString(w, "data: "+l+"\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
}

func TestStreamWithUsageChunk(t *testing.T) {
	var gotAuth, gotPath string
	var body ChatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&body)
		sse(w,
			`{"choices":[{"delta":{"content":"Hel"}}]}`,
			`{"choices":[{"delta":{"content":"lo"}}]}`,
			`{"choices":[],"usage":{"prompt_tokens":11,"completion_tokens":2}}`,
			`[DONE]`)
	}))
	defer srv.Close()
	c, _ := New(Options{BaseURL: srv.URL + "/v1", APIKey: secret.New(testKey)})
	text, usage, done, err := collect(t, c.ChatStream(context.Background(), "/chat/completions", "m1", msgs))
	if err != nil || text != "Hello" || !done {
		t.Fatalf("text %q done %v err %v", text, done, err)
	}
	if usage == nil || usage.PromptTokens != 11 || usage.CompletionTokens != 2 {
		t.Fatalf("usage %+v", usage)
	}
	if gotAuth != "Bearer "+testKey || gotPath != "/v1/chat/completions" {
		t.Fatalf("auth %q path %q", gotAuth, gotPath)
	}
	if !body.Stream || body.Model != "m1" || body.StreamOptions == nil || !body.StreamOptions.IncludeUsage {
		t.Fatalf("request %+v", body)
	}
}

func TestStreamWithoutUsageChunk(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sse(w, `{"choices":[{"delta":{"content":"ok"}}]}`, `[DONE]`)
	}))
	defer srv.Close()
	c, _ := New(Options{BaseURL: srv.URL})
	text, usage, done, err := collect(t, c.ChatStream(context.Background(), "/chat", "m", msgs))
	if err != nil || text != "ok" || !done || usage != nil {
		t.Fatalf("text %q usage %+v done %v err %v", text, usage, done, err)
	}
}

func TestStreamUsageModes(t *testing.T) {
	for _, tc := range []struct {
		mode UsageMode
		want bool
	}{{UsageAuto, true}, {UsageOn, true}, {UsageOff, false}} {
		var raw string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			raw = string(b)
			sse(w, `[DONE]`)
		}))
		c, _ := New(Options{BaseURL: srv.URL, StreamUsage: tc.mode})
		collect(t, c.ChatStream(context.Background(), "/chat", "m", msgs))
		srv.Close()
		if got := strings.Contains(raw, "include_usage"); got != tc.want {
			t.Errorf("mode %d: include_usage sent %v, want %v (%s)", tc.mode, got, tc.want, raw)
		}
	}
}

func TestAutoUsageRetriesOnceWithoutTheField(t *testing.T) {
	var mu sync.Mutex
	var withField, without int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(string(b), "stream_options") {
			withField++
			http.Error(w, `{"error":{"message":"Unknown parameter: 'stream_options'."}}`, http.StatusBadRequest)
			return
		}
		without++
		sse(w, `{"choices":[{"delta":{"content":"fine"}}]}`, `[DONE]`)
	}))
	defer srv.Close()
	c, _ := New(Options{BaseURL: srv.URL})
	for i := 0; i < 3; i++ {
		text, _, done, err := collect(t, c.ChatStream(context.Background(), "/chat", "m", msgs))
		if err != nil || text != "fine" || !done {
			t.Fatalf("call %d: text %q done %v err %v", i, text, done, err)
		}
	}
	if withField != 1 || without != 3 {
		t.Fatalf("with field %d, without %d (the field must be dropped for good after one rejection)", withField, without)
	}

	// On: no retry, the error surfaces.
	withField, without = 0, 0
	c, _ = New(Options{BaseURL: srv.URL, StreamUsage: UsageOn})
	_, _, _, err := collect(t, c.ChatStream(context.Background(), "/chat", "m", msgs))
	var he *backend.HTTPError
	if !asHTTP(err, &he) || he.Status != 400 || withField != 1 || without != 0 {
		t.Fatalf("err %v with %d without %d", err, withField, without)
	}
}

func TestOtherBadRequestsAreNotRetried(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.Error(w, `{"error":{"message":"messages is required"}}`, http.StatusBadRequest)
	}))
	defer srv.Close()
	c, _ := New(Options{BaseURL: srv.URL})
	_, _, _, err := collect(t, c.ChatStream(context.Background(), "/chat", "m", msgs))
	var he *backend.HTTPError
	if !asHTTP(err, &he) || he.Status != 400 || calls != 1 {
		t.Fatalf("err %v calls %d", err, calls)
	}
}

func asHTTP(err error, target **backend.HTTPError) bool {
	for err != nil {
		if he, ok := err.(*backend.HTTPError); ok {
			*target = he
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func TestNonStreamingJSONReply(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"whole"}}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`)
	}))
	defer srv.Close()
	c, _ := New(Options{BaseURL: srv.URL})
	text, usage, done, err := collect(t, c.ChatStream(context.Background(), "/chat", "m", msgs))
	if err != nil || text != "whole" || !done || usage == nil || usage.PromptTokens != 3 {
		t.Fatalf("text %q usage %+v done %v err %v", text, usage, done, err)
	}
}

func TestStreamErrorEventHasTheKeyRemoved(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sse(w, `{"error":{"message":"bad key `+testKey+`"}}`)
	}))
	defer srv.Close()
	c, _ := New(Options{BaseURL: srv.URL, APIKey: secret.New(testKey)})
	_, _, _, err := collect(t, c.ChatStream(context.Background(), "/chat", "m", msgs))
	if err == nil || strings.Contains(err.Error(), testKey) || !strings.Contains(err.Error(), secret.Mask) {
		t.Fatalf("error %v", err)
	}
}

func TestStatusClasses(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		cause  backend.Cause
	}{
		{401, `{"error":{"message":"bad key"}}`, backend.CauseAuth},
		{403, `forbidden`, backend.CauseAuth},
		{429, `{"error":{"message":"slow down"}}`, backend.CauseRateLimit},
		{404, `{"error":{"message":"The model 'x' does not exist"}}`, backend.CauseModelNotFound},
		{404, `page not found`, backend.CauseEndpointNotFound},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "9")
			http.Error(w, tc.body, tc.status)
		}))
		c, _ := New(Options{BaseURL: srv.URL})
		_, _, _, err := collect(t, c.ChatStream(context.Background(), "/chat", "m", msgs))
		srv.Close()
		r := backend.Diagnose(err)
		if r.Cause != tc.cause {
			t.Errorf("status %d: cause %v, want %v (%v)", tc.status, r.Cause, tc.cause, err)
		}
		if tc.status == 429 && !strings.Contains(r.Summary, "retry after 9") {
			t.Errorf("summary %q", r.Summary)
		}
	}
}

func TestConnectionRefusedIsDiagnosed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()
	c, _ := New(Options{BaseURL: url})
	_, _, _, err := collect(t, c.ChatStream(context.Background(), "/chat", "m", msgs))
	if r := backend.Diagnose(err); r.Cause != backend.CauseConnection {
		t.Fatalf("cause %v (%v)", r.Cause, err)
	}
}

func TestParseUsageMode(t *testing.T) {
	for in, want := range map[string]UsageMode{"": UsageAuto, "AUTO": UsageAuto, " on ": UsageOn, "off": UsageOff} {
		if got, err := ParseUsageMode(in); err != nil || got != want {
			t.Errorf("%q: %v %v", in, got, err)
		}
	}
	if _, err := ParseUsageMode("maybe"); err == nil {
		t.Fatal("bad mode accepted")
	}
}

func TestStreamCompletionAtEOF(t *testing.T) {
	for _, tc := range []struct {
		name string
		tail []string
	}{
		{name: "explicit sentinel", tail: []string{`[DONE]`}},
		{name: "provider finish with usage", tail: []string{`{"choices":[{"delta":{},"finish_reason":"stop"}]}`, `{"choices":[],"usage":{"prompt_tokens":4,"completion_tokens":2}}`}},
		{name: "interrupted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := append([]string{`{"choices":[{"delta":{"content":"partial"},"finish_reason":null}]}`}, tc.tail...)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				sse(w, lines...)
			}))
			defer srv.Close()
			c, err := New(Options{BaseURL: srv.URL})
			if err != nil {
				t.Fatal(err)
			}
			text, usage, done, err := collect(t, c.ChatStream(context.Background(), "/chat", "model", msgs))
			if text != "partial" {
				t.Fatalf("partial text = %q", text)
			}
			if len(tc.tail) == 0 {
				if !errors.Is(err, backend.ErrInterruptedReply) || done {
					t.Fatalf("interrupted stream: done=%v err=%v", done, err)
				}
			} else if err != nil || !done {
				t.Fatalf("completed stream: done=%v err=%v", done, err)
			}
			if len(tc.tail) == 2 && (usage == nil || usage.PromptTokens != 4) {
				t.Fatalf("final usage = %+v", usage)
			}
		})
	}
}
