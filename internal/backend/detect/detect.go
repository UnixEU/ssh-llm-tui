// Package detect finds out which kind of model server answers at a URL,
// for backends configured with type auto and for custom URLs. It only
// reads: every probe is a GET of a listing or status route.
//
// The order is:
//
//  1. GET /engines/v1/models answers with a model list and GET /engines/ps
//     answers: Docker Model Runner (dmr).
//  2. GET /props answers with llama-server settings (a role, build_info or
//     default_generation_settings): llama.cpp, router or single model.
//  3. GET {base}/models answers with an OpenAI model list, where base is
//     the URL when it ends in /v1 and the URL plus /v1 otherwise: openai.
//
// Anything else fails with the last status and the first line of its
// body, with the key removed.
package detect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/UnixEU/ssh-llm-tui/internal/backend/httpx"
	"github.com/UnixEU/ssh-llm-tui/internal/secret"
)

// Kinds a probe can find. They match the config type names.
const (
	KindDMR      = "dmr"
	KindLlamaCpp = "llamacpp"
	KindOpenAI   = "openai"
)

// DefaultTimeout bounds a whole probe when Options.Timeout is zero.
const DefaultTimeout = 5 * time.Second

// maxBody is how much of a probe answer is read.
const maxBody = 1 << 20

// Options configures Probe.
type Options struct {
	// URL is the address as configured or typed.
	URL string
	// APIKey is sent to llama.cpp and openai candidates. A dmr server
	// takes no key, so with a key set the dmr step is skipped.
	APIKey           secret.Secret
	AllowInsecureKey bool
	// HTTP is the client to probe with, such as a guarded one for a custom
	// URL. Nil uses a default transport.
	HTTP *http.Client
	// Timeout bounds the whole probe. Zero means DefaultTimeout.
	Timeout time.Duration
}

// Result is what a probe found. It never holds a response body.
type Result struct {
	// Kind is dmr, llamacpp or openai.
	Kind string
	// URL is the address to build the backend with.
	URL string
	// Detail is a short description, such as "llama.cpp router, build b1".
	Detail string
	// Models is the number of models listed, or -1 when not counted.
	Models int
}

// Error is a failed probe. Its text has the status and at most one line of
// the last body, never the key.
type Error struct {
	URL    string
	Status int
	Line   string
	Err    error
}

func (e *Error) Error() string {
	switch {
	case e.Err != nil:
		return fmt.Sprintf("no model server answered at %s: %v", e.URL, e.Err)
	case e.Status != 0 && e.Line != "":
		return fmt.Sprintf("no known model server at %s (HTTP %d: %s)", e.URL, e.Status, e.Line)
	case e.Status != 0:
		return fmt.Sprintf("no known model server at %s (HTTP %d)", e.URL, e.Status)
	case e.Line != "":
		return fmt.Sprintf("no known model server at %s (%s)", e.URL, e.Line)
	}
	return fmt.Sprintf("no known model server at %s", e.URL)
}

func (e *Error) Unwrap() error { return e.Err }

type prober struct {
	key   secret.Secret
	opts  Options
	last  *Error
	shown string
}

// Probe finds the server kind at opts.URL.
func Probe(ctx context.Context, opts Options) (Result, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(opts.URL), "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return Result{}, errors.New("the URL must be an absolute http(s) URL")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return Result{}, errors.New("the URL must not contain user info, a query or a fragment")
	}
	if opts.HTTP == nil {
		tr, err := httpx.NewTransport("", false)
		if err != nil {
			return Result{}, err
		}
		opts.HTTP = &http.Client{Transport: tr}
	}
	t := opts.Timeout
	if t <= 0 {
		t = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, t)
	defer cancel()

	shown := secret.RedactURL(u.String())
	p := &prober{key: opts.APIKey, opts: opts, shown: shown}
	origin := u.Scheme + "://" + u.Host
	path := strings.TrimRight(u.Path, "/")

	if !opts.APIKey.IsSet() {
		if r, ok := p.dmr(ctx, origin); ok {
			return r, nil
		}
	}
	if ctx.Err() != nil {
		return Result{}, p.fail(ctx)
	}
	lbase := origin + strings.TrimSuffix(path, "/v1")
	if r, ok := p.llamacpp(ctx, lbase); ok {
		return r, nil
	}
	if ctx.Err() != nil {
		return Result{}, p.fail(ctx)
	}
	obase := origin + path
	if !strings.HasSuffix(path, "/v1") {
		obase += "/v1"
	}
	if r, ok := p.openai(ctx, obase); ok {
		return r, nil
	}
	return Result{}, p.fail(ctx)
}

func (p *prober) fail(ctx context.Context) error {
	if p.last != nil {
		return p.last
	}
	return &Error{URL: p.shown, Err: ctx.Err()}
}

// get fetches base+path. It returns the body of a 2xx answer; any other
// outcome is remembered for the final error.
func (p *prober) get(ctx context.Context, base, path string) ([]byte, bool) {
	hx, err := httpx.New(httpx.Options{
		BaseURL:          base,
		APIKey:           p.key,
		AllowInsecureKey: p.opts.AllowInsecureKey,
		HTTP:             p.opts.HTTP,
		UserAgent:        "ssh-llm-tui-probe",
	})
	if err != nil {
		p.last = &Error{URL: p.shown, Err: err}
		return nil, false
	}
	req, err := hx.NewRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		p.last = &Error{URL: p.shown, Err: err}
		return nil, false
	}
	req.Header.Set("Accept", "application/json")
	resp, err := hx.Do(req)
	if err != nil {
		// httpx has already taken the key out of the text.
		p.last = &Error{URL: p.shown, Err: unwrapURL(err)}
		return nil, false
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if !httpx.OK(resp) {
		he := hx.StatusError("probe", path, resp, body)
		p.last = &Error{URL: p.shown, Status: he.Status, Line: firstLine(he.Body)}
		return nil, false
	}
	return body, true
}

// unwrapURL drops net/http's "Get <url>:" prefix and keeps the cause,
// such as a dial guard refusal, for errors.Is.
func unwrapURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return ue.Err
	}
	return err
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}

type modelList struct {
	Object string            `json:"object"`
	Data   []json.RawMessage `json:"data"`
}

func listOf(body []byte) (modelList, bool) {
	var l modelList
	if err := json.Unmarshal(body, &l); err != nil || l.Data == nil {
		return l, false
	}
	return l, true
}

func (p *prober) dmr(ctx context.Context, origin string) (Result, bool) {
	body, ok := p.get(ctx, origin, "/engines/v1/models")
	if !ok {
		return Result{}, false
	}
	l, ok := listOf(body)
	if !ok {
		return Result{}, false
	}
	if _, ok := p.get(ctx, origin, "/engines/ps"); !ok {
		return Result{}, false
	}
	return Result{Kind: KindDMR, URL: origin, Detail: "Docker Model Runner", Models: len(l.Data)}, true
}

type props struct {
	Role      *string          `json:"role"`
	BuildInfo *string          `json:"build_info"`
	GenSt     *json.RawMessage `json:"default_generation_settings"`
	ModelPath string           `json:"model_path"`
	Slots     int              `json:"total_slots"`
}

type routerEntry struct {
	Status *struct {
		Value string `json:"value"`
	} `json:"status"`
}

func (p *prober) llamacpp(ctx context.Context, base string) (Result, bool) {
	body, ok := p.get(ctx, base, "/props")
	if !ok {
		return Result{}, false
	}
	var pr props
	if json.Unmarshal(body, &pr) != nil || (pr.Role == nil && pr.BuildInfo == nil && pr.GenSt == nil) {
		return Result{}, false
	}
	r := Result{Kind: KindLlamaCpp, URL: base, Models: -1}
	router := pr.Role != nil && *pr.Role == "router"
	if body, ok := p.get(ctx, base, "/models"); ok {
		if l, ok := listOf(body); ok {
			r.Models = len(l.Data)
			for _, raw := range l.Data {
				var e routerEntry
				if json.Unmarshal(raw, &e) == nil && e.Status != nil && e.Status.Value != "" {
					router = true
					break
				}
			}
		}
	}
	if pr.Role == nil && pr.ModelPath == "none" && pr.Slots == 0 {
		router = true
	}
	r.Detail = "llama.cpp single model"
	if router {
		r.Detail = "llama.cpp router"
	}
	if pr.BuildInfo != nil && strings.TrimSpace(*pr.BuildInfo) != "" {
		r.Detail += ", build " + firstLine(*pr.BuildInfo)
	}
	return r, true
}

func (p *prober) openai(ctx context.Context, base string) (Result, bool) {
	body, ok := p.get(ctx, base, "/models")
	if !ok {
		return Result{}, false
	}
	l, ok := listOf(body)
	if !ok {
		p.last = &Error{URL: p.shown, Line: "the model list is not an OpenAI-style list"}
		return Result{}, false
	}
	return Result{Kind: KindOpenAI, URL: base, Detail: "OpenAI-compatible", Models: len(l.Data)}, true
}
