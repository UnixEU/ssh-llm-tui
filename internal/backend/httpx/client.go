// Package httpx is the HTTP client shared by the backends. It sets the
// Authorization header from a loaded secret, verifies TLS (with an optional
// extra CA), refuses to send a key over plain http to a host that is not
// loopback, and never follows a redirect that could carry a key to another
// place. Error values and bodies pass through a redactor so a key cannot
// reach a log line or the screen.
package httpx

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/UnixEU/ssh-llm-tui/internal/backend"
	"github.com/UnixEU/ssh-llm-tui/internal/secret"
)

// maxRedirects bounds same-origin redirects when no key is set.
const maxRedirects = 5

// Options configures a Client.
type Options struct {
	// BaseURL is the server address. Request paths are appended to its
	// path. It must not contain user info, a query or a fragment.
	BaseURL string
	// APIKey is sent as a bearer token. Empty means no Authorization header.
	APIKey secret.Secret
	// AllowInsecureKey lets a key go over plain http to a host that is not
	// loopback. Off by default.
	AllowInsecureKey bool
	// CAFile is a PEM bundle added to the system roots.
	CAFile string
	// InsecureSkipVerify turns certificate checks off.
	InsecureSkipVerify bool
	// StreamUsage is the include_usage policy for chat requests.
	StreamUsage UsageMode
	// UserAgent is sent on every request.
	UserAgent string
	// HTTP replaces the default client, for tests. The redirect rule is
	// applied to a copy of it.
	HTTP *http.Client
}

// Client is an HTTP client for one backend. It is safe for concurrent use.
type Client struct {
	base        *url.URL
	http        *http.Client
	key         secret.Secret
	ua          string
	usage       UsageMode
	usageLocked atomic.Bool // set when a server rejected include_usage
}

// New returns a client, or an error that never contains the key.
func New(opts Options) (*Client, error) {
	raw := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("base url is not a valid URL")
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("base url %q must be an absolute http(s) URL", secret.RedactURL(opts.BaseURL))
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("base url must not contain user info, a query or a fragment")
	}
	if opts.APIKey.IsSet() && u.Scheme == "http" && !IsLoopback(u.Hostname()) && !opts.AllowInsecureKey {
		return nil, fmt.Errorf("refusing to send an API key over plain http to %s; use https, or set allow_insecure_key: true", u.Host)
	}
	c := &Client{base: u, key: opts.APIKey, ua: opts.UserAgent, usage: opts.StreamUsage}
	hc := opts.HTTP
	if hc == nil {
		tr, err := transport(opts.CAFile, opts.InsecureSkipVerify)
		if err != nil {
			return nil, err
		}
		hc = &http.Client{Transport: tr}
	} else {
		cp := *hc
		hc = &cp
	}
	hc.CheckRedirect = c.checkRedirect
	c.http = hc
	return c, nil
}

// NewTransport is the transport New builds when Options.HTTP is nil:
// proxy from the environment, the system roots plus caFile, and
// certificate checks off only when insecure is set.
func NewTransport(caFile string, insecure bool) (*http.Transport, error) {
	return transport(caFile, insecure)
}

func transport(caFile string, insecure bool) (*http.Transport, error) {
	tr := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DisableCompression:  true,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		ForceAttemptHTTP2:   false,
	}
	if caFile == "" && !insecure {
		return tr, nil
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: insecure} //nolint:gosec // admin opt-in, flagged at startup
	if caFile != "" {
		pool, err := LoadCAPool(caFile)
		if err != nil {
			return nil, err
		}
		cfg.RootCAs = pool
	}
	tr.TLSClientConfig = cfg
	return tr, nil
}

// LoadCAPool returns the system roots plus the certificates in a PEM file.
func LoadCAPool(path string) (*x509.CertPool, error) {
	pem, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("ca_file: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("ca_file %s holds no PEM certificate", path)
	}
	return pool, nil
}

// IsLoopback reports whether host is localhost or a loopback address.
func IsLoopback(host string) bool {
	host = strings.Trim(strings.ToLower(host), "[]")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// checkRedirect follows a redirect only inside the same origin and only
// when the request carries no key. Anything else is an error, so an
// Authorization header is never forwarded.
func (c *Client) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return errors.New("too many redirects")
	}
	prev := via[len(via)-1]
	if !sameOrigin(prev.URL, req.URL) {
		return &backend.RedirectError{Host: backend.RedirectHost(req.URL)}
	}
	if c.key.IsSet() {
		return &backend.RedirectError{Host: backend.RedirectHost(req.URL), Keyed: true}
	}
	req.Header.Del("Authorization")
	return nil
}

func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

// String describes the client without anything secret. Format makes every
// verb, including %+v and %#v, print it, since fmt cannot call a method on
// an unexported field and would otherwise show the key's characters.
func (c *Client) String() string {
	return "httpx.Client(" + c.URL() + ", key " + keyState(c.key) + ")"
}

// Format implements fmt.Formatter.
func (c *Client) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, c.String()) }

// URL is the base address with no user info or query, for messages.
func (c *Client) URL() string { return secret.RedactURL(c.base.String()) }

// HasKey reports whether requests carry an API key.
func (c *Client) HasKey() bool { return c.key.IsSet() }

// NewRequest builds a request for path (which may carry a query) under the
// base URL and sets the
// User-Agent and, when a key is set, the Authorization header.
func (c *Client) NewRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	ref, err := url.Parse(path)
	if err != nil {
		return nil, errors.New("request path is not valid")
	}
	u := *c.base
	u.Path = strings.TrimRight(u.Path, "/") + "/" + strings.TrimLeft(ref.Path, "/")
	u.RawPath = ""
	u.RawQuery = ref.RawQuery
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, c.scrub(err)
	}
	if c.ua != "" {
		req.Header.Set("User-Agent", c.ua)
	}
	if c.key.IsSet() {
		req.Header.Set("Authorization", "Bearer "+c.key.Reveal())
	}
	return req, nil
}

// Do sends req. A returned error never contains the key.
func (c *Client) Do(req *http.Request) (*http.Response, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, c.scrub(err)
	}
	return resp, nil
}

// StatusError is the error for a non-2xx response. The body is trimmed and
// the key removed from it, since some servers echo the key they rejected.
func (c *Client) StatusError(op, path string, resp *http.Response, body []byte) *backend.HTTPError {
	return &backend.HTTPError{
		Op:         op,
		Path:       path,
		Status:     resp.StatusCode,
		Body:       secret.Redact(backend.ErrorBody(body), c.key),
		RetryAfter: strings.TrimSpace(resp.Header.Get("Retry-After")),
	}
}

// OK reports whether resp has a 2xx status.
func OK(resp *http.Response) bool { return resp.StatusCode >= 200 && resp.StatusCode < 300 }

// WithTimeout is context.WithTimeout, or no limit when d is not positive.
func WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}

// scrubbed keeps the original error for errors.Is and errors.As while its
// text has the key removed.
type scrubbed struct {
	err error
	msg string
}

func (s *scrubbed) Error() string { return s.msg }
func (s *scrubbed) Unwrap() error { return s.err }

func (c *Client) scrub(err error) error {
	if err == nil || !c.key.IsSet() {
		return err
	}
	msg := err.Error()
	if clean := secret.Redact(msg, c.key); clean != msg {
		return &scrubbed{err: err, msg: clean}
	}
	return err
}

func keyState(k secret.Secret) string {
	if k.IsSet() {
		return secret.Mask
	}
	return "none"
}
