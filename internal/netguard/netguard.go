// Package netguard decides which hosts a user-supplied backend URL may
// reach. It is used for custom URLs only; admin-defined backends are
// trusted and do not go through it.
//
// The check runs twice. CheckURL looks at the URL before anything is sent.
// The dialer then checks every address the host name resolves to, at the
// moment of connecting, so a name that resolves to an allowed address once
// and to an internal one later (DNS rebinding) is still refused.
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// Mode is the backend_policy.custom_urls setting.
type Mode string

const (
	// Off refuses every custom URL. It is the default.
	Off Mode = "off"
	// Allowlist accepts only hosts or address ranges listed by the admin.
	Allowlist Mode = "allowlist"
	// Any accepts public hosts. Internal addresses still need a listing.
	Any Mode = "any"
)

// ParseMode reads a custom_urls value. Empty means Off.
func ParseMode(s string) (Mode, error) {
	switch Mode(strings.ToLower(strings.TrimSpace(s))) {
	case "", Off, "false", "no":
		return Off, nil
	case Allowlist:
		return Allowlist, nil
	case Any:
		return Any, nil
	}
	return Off, fmt.Errorf("custom_urls %q must be off, allowlist or any", s)
}

// ErrBlocked is wrapped by every refusal from this package.
var ErrBlocked = errors.New("blocked by backend_policy")

// Rule is one allow_hosts entry: a host name, a host name with a port, an
// IP address or a CIDR range.
type Rule struct {
	host   string // lower-case name, empty for an address rule
	port   string // empty means any port
	prefix netip.Prefix
}

// String is the entry as written, normalised.
func (r Rule) String() string {
	if r.host == "" {
		return r.prefix.String()
	}
	if r.port != "" {
		return net.JoinHostPort(r.host, r.port)
	}
	return r.host
}

// ParseRules reads allow_hosts entries.
func ParseRules(entries []string) ([]Rule, error) {
	var out []Rule
	for _, raw := range entries {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		r, err := parseRule(s)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

func parseRule(s string) (Rule, error) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return Rule{}, fmt.Errorf("allow_hosts entry %q is not a valid CIDR range", s)
		}
		return Rule{prefix: p.Masked()}, nil
	}
	if a, err := netip.ParseAddr(strings.Trim(s, "[]")); err == nil {
		a = a.Unmap()
		return Rule{prefix: netip.PrefixFrom(a, a.BitLen())}, nil
	}
	host, port := s, ""
	if h, p, err := net.SplitHostPort(s); err == nil {
		host, port = h, p
		if _, err := netip.ParseAddr(host); err == nil {
			return Rule{}, fmt.Errorf("allow_hosts entry %q: give an address without a port, or a CIDR range", s)
		}
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" || strings.ContainsAny(host, " @*?") {
		return Rule{}, fmt.Errorf("allow_hosts entry %q must be a host name, host:port, an address or a CIDR range", s)
	}
	return Rule{host: host, port: port}, nil
}

// Policy is the backend_policy for custom URLs.
type Policy struct {
	Mode  Mode
	Rules []Rule
	// Resolve looks a host name up. Nil uses the system resolver. Tests
	// set it to simulate DNS answers, including rebinding.
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	// Dial connects to a checked address. Nil uses a net.Dialer.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// Enabled reports whether custom URLs are allowed at all.
func (p Policy) Enabled() bool { return p.Mode == Allowlist || p.Mode == Any }

// CheckURL validates a custom URL before it is used: http or https, a
// host, no user info, query or fragment, and a host the policy may allow.
// Address checks for host names happen when dialling.
func (p Policy) CheckURL(raw string) (*url.URL, error) {
	if !p.Enabled() {
		return nil, fmt.Errorf("custom URLs are off: %w", ErrBlocked)
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, errors.New("not a valid URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("the URL must start with http:// or https://")
	}
	if u.Hostname() == "" {
		return nil, errors.New("the URL has no host")
	}
	if u.User != nil {
		return nil, errors.New("the URL must not contain a user name or password")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("the URL must not contain a query string or fragment")
	}
	host, port := u.Hostname(), portOf(u)
	if a, err := netip.ParseAddr(host); err == nil {
		if err := p.checkAddr(a.Unmap(), false); err != nil {
			return nil, err
		}
		return u, nil
	}
	if p.Mode == Allowlist && !p.hostListed(host, port) && !p.hasRanges() {
		return nil, fmt.Errorf("%s is not in allow_hosts: %w", host, ErrBlocked)
	}
	return u, nil
}

func portOf(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func (p Policy) hostListed(host, port string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, r := range p.Rules {
		if r.host != "" && r.host == host && (r.port == "" || r.port == port) {
			return true
		}
	}
	return false
}

func (p Policy) hasRanges() bool {
	for _, r := range p.Rules {
		if r.host == "" {
			return true
		}
	}
	return false
}

func (p Policy) inRange(a netip.Addr) bool {
	for _, r := range p.Rules {
		if r.host == "" && r.prefix.Contains(a) {
			return true
		}
	}
	return false
}

// alwaysBlocked are ranges no listing opens: they reach the host itself,
// the cloud metadata service, or nothing a model server would use.
var alwaysBlocked = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"), // link-local, includes 169.254.169.254
	netip.MustParsePrefix("100.100.100.200/32"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"), // reserved and broadcast
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff00::/8"),
	netip.MustParsePrefix("fd00:ec2::254/128"),
	netip.MustParsePrefix("64:ff9b::/96"), // NAT64 can map to any IPv4 address
	netip.MustParsePrefix("2002::/16"),    // 6to4, same
}

// internal are ranges a custom URL reaches only when allow_hosts lists them
// (or names the host): loopback, private networks and container bridges.
var internal = []netip.Prefix{
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("fc00::/7"),
}

func contains(list []netip.Prefix, a netip.Addr) bool {
	for _, p := range list {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// AlwaysBlocked reports whether no policy lets a custom URL reach a.
func AlwaysBlocked(a netip.Addr) bool {
	a = a.Unmap()
	return !a.IsValid() || a.IsUnspecified() || a.IsMulticast() || a.IsLinkLocalUnicast() ||
		a.IsLinkLocalMulticast() || contains(alwaysBlocked, a)
}

// Internal reports whether a is loopback or a private range.
func Internal(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsLoopback() || a.IsPrivate() || contains(internal, a)
}

// checkAddr decides one resolved address. named says the URL's host name
// is listed in allow_hosts, which opens internal addresses for it.
func (p Policy) checkAddr(a netip.Addr, named bool) error {
	switch {
	case !p.Enabled():
		return fmt.Errorf("custom URLs are off: %w", ErrBlocked)
	case AlwaysBlocked(a):
		return fmt.Errorf("address %s is never allowed for a custom URL: %w", a, ErrBlocked)
	case named || p.inRange(a):
		return nil
	case Internal(a):
		return fmt.Errorf("address %s is internal and not in allow_hosts: %w", a, ErrBlocked)
	case p.Mode == Any:
		return nil
	}
	return fmt.Errorf("address %s is not in allow_hosts: %w", a, ErrBlocked)
}

// DialContext resolves the host, checks every address and connects to the
// first allowed one. The address is checked again on the socket itself.
func (p Policy) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	named := false
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{a.Unmap()}
	} else {
		named = p.hostListed(host, port)
		if p.Mode == Allowlist && !named && !p.hasRanges() {
			return nil, fmt.Errorf("%s is not in allow_hosts: %w", host, ErrBlocked)
		}
		addrs, err = p.resolve(ctx, host)
		if err != nil {
			return nil, err
		}
	}
	var lastErr error
	for _, a := range addrs {
		a = a.Unmap()
		if err := p.checkAddr(a, named); err != nil {
			lastErr = err
			continue
		}
		conn, err := p.dial(ctx, network, net.JoinHostPort(a.String(), port), named)
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("%s has no address", host)
	}
	return nil, lastErr
}

func (p Policy) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if p.Resolve != nil {
		return p.Resolve(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

func (p Policy) dial(ctx context.Context, network, addr string, named bool) (net.Conn, error) {
	if p.Dial != nil {
		return p.Dial(ctx, network, addr)
	}
	d := net.Dialer{
		Timeout: 10 * time.Second,
		// The socket's own address is checked last, so nothing between
		// the lookup and the connect can swap it.
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return fmt.Errorf("unexpected dial address: %w", ErrBlocked)
			}
			return p.checkAddr(ap.Addr().Unmap(), named)
		},
	}
	return d.DialContext(ctx, network, addr)
}

// Transport is an HTTP transport for custom URLs: guarded dials, and no
// proxy from the environment, which would hide the real destination.
func (p Policy) Transport() *http.Transport {
	return &http.Transport{
		Proxy:                  nil,
		DialContext:            p.DialContext,
		DisableCompression:     true,
		IdleConnTimeout:        90 * time.Second,
		TLSHandshakeTimeout:    10 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
	}
}

// Client is an HTTP client using Transport.
func (p Policy) Client() *http.Client { return &http.Client{Transport: p.Transport()} }
