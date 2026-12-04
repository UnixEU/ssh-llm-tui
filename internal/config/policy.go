package config

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/UnixEU/ssh-llm-tui/internal/netguard"
)

// Probe timeout bounds.
const (
	defaultProbeTimeout = 5 * time.Second
	maxProbeTimeout     = time.Minute
)

// BackendPolicy controls what users may add next to the admin backends.
type BackendPolicy struct {
	// CustomURLs is off (default), allowlist or any. With allowlist or any
	// a user may add a model server URL for their own session. A custom
	// URL never carries a key. Env: ALLOW_CUSTOM_URLS.
	CustomURLs string `yaml:"custom_urls"`
	// AllowHosts are host, host:port, address or CIDR entries. With
	// allowlist only these are reachable; with any they open loopback and
	// private addresses, which are refused otherwise. Env:
	// CUSTOM_URL_ALLOW_HOSTS (comma separated, replaces the list).
	AllowHosts []string `yaml:"allow_hosts"`
	// ProbeTimeout bounds the health probe and the type auto probe.
	ProbeTimeout Duration `yaml:"probe_timeout"`

	// Mode and Rules are the parsed values. Set by Load.
	Mode  netguard.Mode   `yaml:"-"`
	Rules []netguard.Rule `yaml:"-"`
}

// Policy returns the custom URL policy for the dial guard.
func (p BackendPolicy) Policy() netguard.Policy {
	return netguard.Policy{Mode: p.Mode, Rules: p.Rules}
}

// CustomOn reports whether users may add custom URLs.
func (p BackendPolicy) CustomOn() bool { return p.Policy().Enabled() }

// Timeout is ProbeTimeout, or the default when unset.
func (p BackendPolicy) Timeout() time.Duration {
	if d := p.ProbeTimeout.Duration(); d > 0 {
		return d
	}
	return defaultProbeTimeout
}

// resolvePolicy applies the environment and checks backend_policy. It runs
// after the server settings are validated, since it depends on auth_mode.
func (c *Config) resolvePolicy(getenv func(string) string) error {
	p := &c.BackendPolicy
	if v, ok := lookup(getenv, "ALLOW_CUSTOM_URLS"); ok {
		p.CustomURLs = v
	}
	if v, ok := lookup(getenv, "CUSTOM_URL_ALLOW_HOSTS"); ok {
		p.AllowHosts = strings.Split(v, ",")
	}
	mode, err := netguard.ParseMode(p.CustomURLs)
	if err != nil {
		return fmt.Errorf("backend_policy: %w", err)
	}
	p.Mode = mode
	p.CustomURLs = string(mode)
	rules, err := netguard.ParseRules(p.AllowHosts)
	if err != nil {
		return fmt.Errorf("backend_policy: %w", err)
	}
	p.Rules = rules
	if p.ProbeTimeout < 0 || p.ProbeTimeout.Duration() > maxProbeTimeout {
		return fmt.Errorf("backend_policy: probe_timeout must be between 0 and %s", maxProbeTimeout)
	}
	switch mode {
	case netguard.Allowlist:
		if len(rules) == 0 {
			return errors.New("backend_policy: custom_urls allowlist needs at least one allow_hosts entry (or CUSTOM_URL_ALLOW_HOSTS)")
		}
	case netguard.Any:
		// Anyone who can connect could make this server send requests
		// to any public host. Refused without authentication.
		if c.Server.AuthMode == "open" {
			return errors.New("backend_policy: custom_urls any is refused while auth_mode is open; use allowlist, or auth_mode keys")
		}
	case netguard.Off:
		if len(rules) > 0 {
			c.Warnings = append(c.Warnings, "backend_policy.allow_hosts is ignored while custom_urls is off")
		}
	}
	return nil
}
