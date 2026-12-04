package netguard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
)

func rules(t *testing.T, entries ...string) []Rule {
	t.Helper()
	r, err := ParseRules(entries)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestParseMode(t *testing.T) {
	for in, want := range map[string]Mode{"": Off, "off": Off, "OFF": Off, "allowlist": Allowlist, " any ": Any} {
		got, err := ParseMode(in)
		if err != nil || got != want {
			t.Fatalf("%q: %q %v", in, got, err)
		}
	}
	if _, err := ParseMode("all"); err == nil {
		t.Fatal("bad mode accepted")
	}
}

func TestParseRules(t *testing.T) {
	r := rules(t, "LLM.example.com", "gpu.example.com:8080", "198.51.100.0/24", "192.0.2.7", "2001:db8::/32", "")
	got := []string{}
	for _, x := range r {
		got = append(got, x.String())
	}
	want := "llm.example.com gpu.example.com:8080 198.51.100.0/24 192.0.2.7/32 2001:db8::/32"
	if strings.Join(got, " ") != want {
		t.Fatalf("rules %q", got)
	}
	for _, bad := range []string{"198.51.100.0/40", "192.0.2.7:80", "user@host", "*.example.com"} {
		if _, err := ParseRules([]string{bad}); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestCheckURLShape(t *testing.T) {
	p := Policy{Mode: Any}
	for raw, want := range map[string]string{
		"ftp://llm.example.com":            "http:// or https://",
		"http://":                          "no host",
		"http://user:pw@llm.example.com":   "user name or password",
		"http://llm.example.com/v1?key=x":  "query",
		"http://llm.example.com/#frag":     "query string or fragment",
		"http://169.254.169.254/latest":    "never allowed",
		"http://[fe80::1]:8080":            "never allowed",
		"http://0.0.0.0:8080":              "never allowed",
		"http://224.0.0.1":                 "never allowed",
		"http://127.0.0.1:8080":            "internal",
		"http://10.1.2.3:8080":             "internal",
		"http://[::1]:8080":                "internal",
		"http://[::ffff:169.254.169.254]/": "never allowed",
	} {
		_, err := p.CheckURL(raw)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: error %v, want %q", raw, err, want)
		}
	}
	if _, err := p.CheckURL("https://llm.example.com/v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.CheckURL("http://203.0.113.10:8080"); err != nil {
		t.Fatal(err)
	}
}

func TestOffRefusesEverything(t *testing.T) {
	p := Policy{Mode: Off, Rules: rules(t, "llm.example.com")}
	if _, err := p.CheckURL("http://llm.example.com"); !errors.Is(err, ErrBlocked) {
		t.Fatalf("error %v", err)
	}
	if _, err := p.DialContext(context.Background(), "tcp", "203.0.113.10:80"); !errors.Is(err, ErrBlocked) {
		t.Fatalf("dial error %v", err)
	}
}

func TestAllowlistOnlyListedHosts(t *testing.T) {
	p := Policy{Mode: Allowlist, Rules: rules(t, "llm.example.com", "gpu.example.com:8080")}
	for raw, ok := range map[string]bool{
		"http://llm.example.com:1234": true,
		"https://LLM.example.com":     true,
		"http://gpu.example.com:8080": true,
		"http://gpu.example.com:9090": false,
		"http://other.example.com":    false,
		"http://203.0.113.10":         false,
	} {
		_, err := p.CheckURL(raw)
		if (err == nil) != ok {
			t.Fatalf("%s: error %v, want ok=%v", raw, err, ok)
		}
	}
}

func TestAllowlistCIDR(t *testing.T) {
	p := Policy{Mode: Allowlist, Rules: rules(t, "198.51.100.0/24", "192.0.2.0/28")}
	for raw, ok := range map[string]bool{
		"http://198.51.100.7:8080": true,
		"http://192.0.2.5:8080":    true,
		"http://192.0.2.20:8080":   false,
		"http://203.0.113.10":      false,
	} {
		_, err := p.CheckURL(raw)
		if (err == nil) != ok {
			t.Fatalf("%s: error %v, want ok=%v", raw, err, ok)
		}
	}
	// A host name passes the URL check while ranges are listed; its
	// address decides at dial time.
	if _, err := p.CheckURL("http://name.example.com"); err != nil {
		t.Fatal(err)
	}
}

func TestListingNeverOpensLinkLocalOrMetadata(t *testing.T) {
	p := Policy{Mode: Any, Rules: rules(t, "169.254.0.0/16", "100.100.100.200", "fd00:ec2::/64", "metadata.example.com")}
	for _, a := range []string{"169.254.169.254", "169.254.1.1", "100.100.100.200", "fd00:ec2::254", "fe80::1", "0.0.0.0", "::", "255.255.255.255", "239.1.2.3"} {
		if err := p.checkAddr(netip.MustParseAddr(a), true); !errors.Is(err, ErrBlocked) {
			t.Fatalf("%s allowed: %v", a, err)
		}
	}
}

func TestInternalRangesNeedAListing(t *testing.T) {
	open := Policy{Mode: Any}
	listed := Policy{Mode: Any, Rules: rules(t, "127.0.0.0/8", "192.168.0.0/16")}
	for _, a := range []string{"127.0.0.1", "192.168.1.5", "10.0.0.1", "172.17.0.2", "100.64.1.1", "::1", "fd12::1"} {
		if err := open.checkAddr(netip.MustParseAddr(a), false); !errors.Is(err, ErrBlocked) {
			t.Fatalf("%s allowed without a listing", a)
		}
	}
	for _, a := range []string{"127.0.0.1", "192.168.1.5"} {
		if err := listed.checkAddr(netip.MustParseAddr(a), false); err != nil {
			t.Fatalf("%s refused although listed: %v", a, err)
		}
	}
	if err := listed.checkAddr(netip.MustParseAddr("10.0.0.1"), false); err == nil {
		t.Fatal("unlisted private range allowed")
	}
	if err := open.checkAddr(netip.MustParseAddr("203.0.113.10"), false); err != nil {
		t.Fatalf("public address refused in any mode: %v", err)
	}
}

func TestNamedHostOpensItsInternalAddress(t *testing.T) {
	p := Policy{
		Mode:  Allowlist,
		Rules: rules(t, "llm.example.com"),
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("10.0.0.5")}, nil
		},
		Dial: func(context.Context, string, string) (net.Conn, error) {
			c, _ := net.Pipe()
			return c, nil
		},
	}
	conn, err := p.DialContext(context.Background(), "tcp", "llm.example.com:80")
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}

// TestDNSRebindingIsCaught: the name resolves to a public address when it
// is first checked and to the metadata address on the next lookup. Every
// dial checks the address it is about to use, so the second is refused.
func TestDNSRebindingIsCaught(t *testing.T) {
	var lookups atomic.Int32
	var dialed []string
	p := Policy{
		Mode: Any,
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			if lookups.Add(1) == 1 {
				return []netip.Addr{netip.MustParseAddr("203.0.113.10")}, nil
			}
			return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
		},
		Dial: func(_ context.Context, _, addr string) (net.Conn, error) {
			dialed = append(dialed, addr)
			c, _ := net.Pipe()
			return c, nil
		},
	}
	if _, err := p.CheckURL("http://rebind.example.com"); err != nil {
		t.Fatal(err)
	}
	conn, err := p.DialContext(context.Background(), "tcp", "rebind.example.com:80")
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	_, err = p.DialContext(context.Background(), "tcp", "rebind.example.com:80")
	if !errors.Is(err, ErrBlocked) || !strings.Contains(err.Error(), "169.254.169.254") {
		t.Fatalf("rebound dial: %v", err)
	}
	if len(dialed) != 1 || dialed[0] != "203.0.113.10:80" {
		t.Fatalf("dialed %v", dialed)
	}
}

func TestRebindingToLoopbackIsCaught(t *testing.T) {
	p := Policy{
		Mode: Any,
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("::1")}, nil
		},
	}
	if _, err := p.DialContext(context.Background(), "tcp", "sneaky.example.com:80"); !errors.Is(err, ErrBlocked) {
		t.Fatalf("error %v", err)
	}
}

// TestSocketAddressIsChecked uses the real dialer, so the Control hook
// sees the socket's address.
func TestSocketAddressIsChecked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	blocked := Policy{Mode: Any}
	if _, err := blocked.Client().Get(srv.URL); err == nil || !errors.Is(err, ErrBlocked) {
		t.Fatalf("loopback reached without a listing: %v", err)
	}
	allowed := Policy{Mode: Allowlist, Rules: rules(t, "127.0.0.1")}
	resp, err := allowed.Client().Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	// The hook on the socket refuses even when the lookup step is skipped.
	addr := strings.TrimPrefix(srv.URL, "http://")
	if _, err := blocked.dial(context.Background(), "tcp", addr, false); !errors.Is(err, ErrBlocked) {
		t.Fatalf("socket hook let loopback through: %v", err)
	}
	conn, err := allowed.dial(context.Background(), "tcp", addr, false)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	err = allowed.checkAddr(netip.MustParseAddr("127.0.0.2"), false)
	if err == nil {
		t.Fatal("a /32 listing opened its neighbour")
	}
}

func TestTransportIgnoresProxyVariables(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://proxy.example.com:3128")
	t.Setenv("HTTPS_PROXY", "http://proxy.example.com:3128")
	tr := Policy{Mode: Any}.Transport()
	if tr.Proxy != nil {
		t.Fatal("custom URL transport uses a proxy")
	}
}

func TestAllowlistDialRefusesUnlistedName(t *testing.T) {
	p := Policy{
		Mode:  Allowlist,
		Rules: rules(t, "llm.example.com"),
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			t.Fatal("an unlisted name was looked up")
			return nil, nil
		},
	}
	if _, err := p.DialContext(context.Background(), "tcp", "other.example.com:80"); !errors.Is(err, ErrBlocked) {
		t.Fatalf("error %v", err)
	}
}
