package config

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/UnixEU/ssh-llm-tui/internal/backend/httpx"
	"github.com/UnixEU/ssh-llm-tui/internal/secret"
	"gopkg.in/yaml.v3"
)

// Backend types. auto probes the server and becomes one of the others.
const (
	TypeDMR      = "dmr"
	TypeLlamaCpp = "llamacpp"
	TypeOpenAI   = "openai"
	TypeAuto     = "auto"
)

// knownTypes are accepted by the parser so that a config written for a
// later release fails with a clear message instead of a vague one.
var knownTypes = []string{TypeDMR, TypeLlamaCpp, TypeOpenAI, TypeAuto}

// supportedTypes are the types this release can build.
var supportedTypes = map[string]bool{TypeDMR: true, TypeLlamaCpp: true, TypeOpenAI: true, TypeAuto: true}

// LegacyBackendName is the name of the backend built from dmr.base_url and
// the DMR_* variables when the file has no backends list.
const LegacyBackendName = "default"

// Backend is one model server the admin made available. The list is the
// only place backends are defined; users cannot add to it.
type Backend struct {
	// Name is unique and is what DEFAULT_BACKEND refers to.
	Name string `yaml:"name"`
	// Type is dmr, llamacpp, openai or auto. auto probes the server on
	// first use and picks one of the others.
	Type string `yaml:"type"`
	// URL is the server's address. dmr takes an origin; llamacpp takes the
	// address llama-server answers on (a trailing /v1 is dropped, a
	// reverse-proxy prefix is kept); openai takes the base up to /v1. It
	// may not carry user info or a query.
	URL string `yaml:"url"`
	// Default marks the backend a new session starts on.
	Default bool `yaml:"default"`
	// APIKeyEnv names the environment variable that holds the key.
	// APIKeyFile is the path of a file that holds it, such as a Docker
	// secret. At most one is set. The key itself is never written in the
	// config: an inline key is a load error.
	APIKeyEnv  string `yaml:"api_key_env"`
	APIKeyFile string `yaml:"api_key_file"`
	// ManageLifecycle lets this app unload models on the server when the
	// last session ends or a user changes model. Default: true for dmr,
	// false otherwise, since the server may be shared with other clients.
	ManageLifecycle *bool `yaml:"manage_lifecycle"`
	// LocalResources says the server runs on the host of this process, so
	// the GPU panel and the memory check apply. Default: true for the
	// backend built from dmr.*, false for one listed here.
	LocalResources *bool `yaml:"local_resources"`
	// RequestTimeout and WarmTimeout default to the dmr.* values.
	RequestTimeout Duration `yaml:"request_timeout"`
	WarmTimeout    Duration `yaml:"warm_timeout"`
	// StreamUsage is auto, on or off: whether chat requests ask the server
	// for token counts (stream_options.include_usage). Auto asks and stops
	// asking after the server rejects the field. Default: chat.context_usage
	// off means off, otherwise auto.
	StreamUsage string `yaml:"stream_usage"`
	// ContextWindow is the context size, in tokens, shown in the gauge
	// when the server cannot report it: always for openai, and for a
	// llamacpp router model that is not loaded. Not for dmr. 0 means
	// unknown.
	ContextWindow int                      `yaml:"context_window"`
	Models        map[string]ModelOverride `yaml:"models"`
	// TLS sets how an https URL is verified.
	TLS BackendTLS `yaml:"tls"`
	// AllowInsecureKey lets the API key go over plain http to a host that
	// is not loopback. Off by default; the key is then refused at startup.
	AllowInsecureKey bool `yaml:"allow_insecure_key"`

	// APIKey is read from APIKeyEnv or APIKeyFile by Load. It prints as ***.
	APIKey secret.Secret `yaml:"-"`
}

// ModelOverride applies to the exact model ID advertised by a backend.
type ModelOverride struct {
	ContextWindow int   `yaml:"context_window"`
	Vision        *bool `yaml:"vision"`
}

// BackendTLS is the TLS section of a backend.
type BackendTLS struct {
	// CAFile is a PEM bundle trusted in addition to the system roots.
	CAFile string `yaml:"ca_file"`
	// InsecureSkipVerify turns certificate checks off. Not advised.
	InsecureSkipVerify bool `yaml:"insecure_skip_verify"`
}

// Manages reports whether this app may unload models on the server.
func (b Backend) Manages() bool {
	if b.ManageLifecycle != nil {
		return *b.ManageLifecycle
	}
	return b.Type == TypeDMR
}

// Local reports whether the server runs on this host.
func (b Backend) Local() bool { return b.LocalResources != nil && *b.LocalResources }

// HasKey reports whether the backend has an API key.
func (b Backend) HasKey() bool { return b.APIKey.IsSet() }

// backendFields are the keys an entry may hold.
var backendFields = map[string]bool{
	"name": true, "type": true, "url": true, "default": true,
	"api_key_env": true, "api_key_file": true,
	"manage_lifecycle": true, "local_resources": true,
	"request_timeout": true, "warm_timeout": true,
	"stream_usage": true, "context_window": true, "tls": true,
	"allow_insecure_key": true, "models": true,
}

// inlineKeyFields are field names an admin might use to write a key into
// the file. They are refused, and only the field name is reported.
var inlineKeyFields = map[string]bool{
	"api_key": true, "apikey": true, "api-key": true, "key": true,
	"token": true, "access_token": true, "secret": true, "password": true,
	"authorization": true, "bearer": true,
}

// UnmarshalYAML rejects unknown fields and inline keys. The error names the
// field and line, never a value.
func (b *Backend) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: a backend entry must be a mapping", n.Line)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		name := strings.ToLower(k.Value)
		switch {
		case inlineKeyFields[name]:
			return fmt.Errorf("line %d: field %q would put an API key in the config file; use api_key_env or api_key_file", k.Line, k.Value)
		case !backendFields[k.Value]:
			return fmt.Errorf("line %d: unknown backend field %q", k.Line, k.Value)
		}
	}
	type plain Backend
	if err := n.Decode((*plain)(b)); err != nil {
		return scrubDecodeError(err)
	}
	return nil
}

var quotedValue = regexp.MustCompile("`[^`]*`")

// scrubDecodeError removes the offending value from a YAML type error.
// The decoder quotes it, and a mistyped field could be a key.
func scrubDecodeError(err error) error {
	var te *yaml.TypeError
	if !errors.As(err, &te) {
		return err
	}
	msgs := make([]string, len(te.Errors))
	for i, m := range te.Errors {
		msgs[i] = quotedValue.ReplaceAllString(m, "`…`")
	}
	return &yaml.TypeError{Errors: msgs}
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,39}$`)

// Backend returns the backend called name.
func (c Config) Backend(name string) (Backend, bool) {
	for _, b := range c.Backends {
		if strings.EqualFold(b.Name, name) {
			return b, true
		}
	}
	return Backend{}, false
}

// DefaultBackendConfig returns the backend a new session starts on.
func (c Config) DefaultBackendConfig() Backend {
	b, _ := c.Backend(c.DefaultBackend)
	return b
}

// dmrEnvVars are the legacy variables for the dmr.* block.
var dmrEnvVars = []string{"DMR_BASE_URL", "DMR_REQUEST_TIMEOUT", "DMR_WARM_TIMEOUT"}

// resolveBackends turns the file's list, or the legacy dmr.* block, into
// the final Backends and DefaultBackend, validates it, and reads the keys.
// legacyInFile and legacyEnv say whether dmr.* or DMR_* were set while a
// list is also present; that only produces a warning. can lists the types
// that may be built.
func (c *Config) resolveBackends(getenv func(string) string, legacyInFile bool, can map[string]bool) error {
	listed := len(c.Backends) > 0
	if !listed {
		t, local := true, true
		c.Backends = []Backend{{
			Name:            LegacyBackendName,
			Type:            TypeDMR,
			URL:             c.DMR.BaseURL,
			Default:         true,
			ManageLifecycle: &t,
			LocalResources:  &local,
			RequestTimeout:  c.DMR.RequestTimeout,
			WarmTimeout:     c.DMR.WarmTimeout,
		}}
	}
	if err := c.checkBackends(can, listed); err != nil {
		return err
	}
	if err := c.pickDefault(getenv); err != nil {
		return err
	}
	if listed {
		c.applyLegacyToDefault(getenv, legacyInFile)
	}
	for i := range c.Backends {
		b := &c.Backends[i]
		if err := b.readKey(getenv); err != nil {
			return fmt.Errorf("backends[%d] %q: %w", i, b.Name, err)
		}
	}
	return nil
}

func (c *Config) checkBackends(can map[string]bool, listed bool) error {
	// An entry without timeouts gets the shipped defaults, so the legacy
	// dmr.* values and DMR_* variables only ever reach the default backend.
	base := c.DMR
	if listed {
		if def, err := parse(defaultYAML()); err == nil {
			base = def.DMR
		}
	}
	seen := map[string]bool{}
	for i := range c.Backends {
		b := &c.Backends[i]
		b.Name = strings.TrimSpace(b.Name)
		b.Type = strings.ToLower(strings.TrimSpace(b.Type))
		b.URL = strings.TrimRight(strings.TrimSpace(b.URL), "/")
		b.APIKeyEnv = strings.TrimSpace(b.APIKeyEnv)
		b.APIKeyFile = strings.TrimSpace(b.APIKeyFile)
		where := fmt.Sprintf("backends[%d]", i)
		if b.Name != "" {
			where += fmt.Sprintf(" %q", b.Name)
		}
		if !nameRe.MatchString(b.Name) {
			return fmt.Errorf("%s: name must be 1-40 letters, digits, dot, dash or underscore, starting with a letter or digit", where)
		}
		key := strings.ToLower(b.Name)
		if seen[key] {
			return fmt.Errorf("%s: the name is used twice", where)
		}
		seen[key] = true

		known := false
		for _, t := range knownTypes {
			known = known || b.Type == t
		}
		if !known {
			return fmt.Errorf("%s: type %q must be one of %s", where, b.Type, strings.Join(knownTypes, ", "))
		}
		if err := checkBackendURL(b.URL); err != nil {
			return fmt.Errorf("%s: url: %w", where, err)
		}
		if b.APIKeyEnv != "" && b.APIKeyFile != "" {
			return fmt.Errorf("%s: set api_key_env or api_key_file, not both", where)
		}
		if b.RequestTimeout <= 0 {
			b.RequestTimeout = base.RequestTimeout
		}
		if b.WarmTimeout <= 0 {
			b.WarmTimeout = base.WarmTimeout
		}
		if b.RequestTimeout <= 0 || b.WarmTimeout <= 0 {
			return fmt.Errorf("%s: request_timeout and warm_timeout must be above zero", where)
		}
		if b.Type == TypeDMR && (b.APIKeyEnv != "" || b.APIKeyFile != "") {
			return fmt.Errorf("%s: type dmr does not send an API key; remove api_key_env and api_key_file", where)
		}
		if err := c.checkBackendOptions(b, where); err != nil {
			return err
		}
		if !can[b.Type] {
			return fmt.Errorf("%s: type %q is not supported yet (available: %s)", where, b.Type, strings.Join(availableTypes(can), ", "))
		}
	}
	return nil
}

func availableTypes(can map[string]bool) []string {
	var out []string
	for _, t := range knownTypes {
		if can[t] {
			out = append(out, t)
		}
	}
	return out
}

// checkBackendURL accepts an http or https URL with a host and nothing
// that could carry a credential. The error never repeats the URL.
func checkBackendURL(raw string) error {
	if raw == "" {
		return errors.New("is empty")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("is not a valid URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("must start with http:// or https://")
	}
	if u.Host == "" || u.Hostname() == "" {
		return errors.New("is missing a host")
	}
	if u.User != nil {
		return errors.New("must not contain a user name or password; use api_key_env or api_key_file")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return errors.New("must not contain a query string or fragment")
	}
	return nil
}

// pickDefault sets DefaultBackend from DEFAULT_BACKEND, the entry marked
// default, or the only entry.
func (c *Config) pickDefault(getenv func(string) string) error {
	want, fromEnv := lookup(getenv, "DEFAULT_BACKEND")
	marked := ""
	for _, b := range c.Backends {
		if !b.Default {
			continue
		}
		if marked != "" {
			return fmt.Errorf("backends %q and %q are both marked default; exactly one may be", marked, b.Name)
		}
		marked = b.Name
	}
	switch {
	case fromEnv:
		b, ok := c.Backend(want)
		if !ok {
			return fmt.Errorf("DEFAULT_BACKEND %q is not a configured backend (have: %s)", want, strings.Join(c.backendNames(), ", "))
		}
		c.DefaultBackend = b.Name
	case marked != "":
		c.DefaultBackend = marked
	case len(c.Backends) == 1:
		c.DefaultBackend = c.Backends[0].Name
	default:
		return errors.New("several backends are configured; mark one with default: true or set DEFAULT_BACKEND")
	}
	for i := range c.Backends {
		c.Backends[i].Default = strings.EqualFold(c.Backends[i].Name, c.DefaultBackend)
	}
	return nil
}

func (c Config) backendNames() []string {
	out := make([]string, 0, len(c.Backends))
	for _, b := range c.Backends {
		out = append(out, b.Name)
	}
	return out
}

// applyLegacyToDefault handles dmr.* and DMR_* next to a backends list:
// the DMR_* variables override the default backend when it is a dmr one,
// and either way the admin is told that dmr.* is legacy.
func (c *Config) applyLegacyToDefault(getenv func(string) string, inFile bool) {
	var set []string
	for _, name := range dmrEnvVars {
		if _, ok := lookup(getenv, name); ok {
			set = append(set, name)
		}
	}
	if !inFile && len(set) == 0 {
		return
	}
	i := c.defaultIndex()
	d := &c.Backends[i]
	if len(set) == 0 {
		c.Warnings = append(c.Warnings, "dmr.* is legacy and is ignored while backends is set; put the settings on the backend entry")
		return
	}
	if d.Type != TypeDMR {
		c.Warnings = append(c.Warnings, fmt.Sprintf("%s is ignored: the default backend %q is not a dmr backend", strings.Join(set, ", "), d.Name))
		return
	}
	if _, ok := lookup(getenv, "DMR_BASE_URL"); ok {
		d.URL = c.DMR.BaseURL
	}
	if _, ok := lookup(getenv, "DMR_REQUEST_TIMEOUT"); ok {
		d.RequestTimeout = c.DMR.RequestTimeout
	}
	if _, ok := lookup(getenv, "DMR_WARM_TIMEOUT"); ok {
		d.WarmTimeout = c.DMR.WarmTimeout
	}
	c.Warnings = append(c.Warnings, fmt.Sprintf("%s applies to the default backend %q; dmr.* is legacy and is ignored while backends is set", strings.Join(set, ", "), d.Name))
}

func (c Config) defaultIndex() int {
	for i, b := range c.Backends {
		if b.Default {
			return i
		}
	}
	return 0
}

// readKey loads the API key from the environment or the file.
func (b *Backend) readKey(getenv func(string) string) error {
	var (
		s   secret.Secret
		err error
	)
	switch {
	case b.APIKeyEnv != "":
		s, err = secret.FromEnv(b.APIKeyEnv, getenv)
	case b.APIKeyFile != "":
		s, err = secret.FromFile(b.APIKeyFile)
	default:
		return nil
	}
	if err != nil {
		return err
	}
	b.APIKey = s
	return nil
}

// checkBackendOptions validates the TLS, usage, window and key-transport
// settings of one entry and records startup warnings for risky ones.
func (c *Config) checkBackendOptions(b *Backend, where string) error {
	b.StreamUsage = strings.ToLower(strings.TrimSpace(b.StreamUsage))
	switch b.StreamUsage {
	case "", "auto", "on", "off":
	default:
		return fmt.Errorf("%s: stream_usage %q must be auto, on or off", where, b.StreamUsage)
	}
	for id, model := range b.Models {
		if strings.TrimSpace(id) != id || id == "" || model.ContextWindow < 0 || model.ContextWindow > maxContextWindow {
			return fmt.Errorf("%s: invalid model override for %q", where, id)
		}
	}
	if b.ContextWindow < 0 || b.ContextWindow > maxContextWindow {
		return fmt.Errorf("%s: context_window must be between 0 and %d", where, maxContextWindow)
	}
	if b.ContextWindow > 0 && b.Type != TypeOpenAI && b.Type != TypeLlamaCpp && b.Type != TypeAuto {
		return fmt.Errorf("%s: context_window applies to types openai, llamacpp and auto; type %s reports its own", where, b.Type)
	}
	if b.Type == TypeOpenAI {
		if b.LocalResources != nil && *b.LocalResources {
			return fmt.Errorf("%s: local_resources does not apply to type openai", where)
		}
		if b.ManageLifecycle != nil && *b.ManageLifecycle {
			return fmt.Errorf("%s: manage_lifecycle does not apply to type openai; there is nothing to unload", where)
		}
	}
	b.TLS.CAFile = strings.TrimSpace(b.TLS.CAFile)
	u, _ := url.Parse(b.URL) // checked by the caller
	https := u != nil && u.Scheme == "https"
	if !https && (b.TLS.CAFile != "" || b.TLS.InsecureSkipVerify) {
		return fmt.Errorf("%s: tls settings need an https url", where)
	}
	if b.TLS.CAFile != "" {
		if _, err := httpx.LoadCAPool(b.TLS.CAFile); err != nil {
			return fmt.Errorf("%s: tls: %w", where, err)
		}
	}
	if b.TLS.InsecureSkipVerify {
		c.Warnings = append(c.Warnings, fmt.Sprintf("backend %q: tls.insecure_skip_verify is on; the server's certificate is not checked", b.Name))
	}
	if (b.APIKeyEnv != "" || b.APIKeyFile != "") && u != nil && u.Scheme == "http" && !httpx.IsLoopback(u.Hostname()) {
		if !b.AllowInsecureKey {
			return fmt.Errorf("%s: the API key would be sent over plain http to %s; use an https url, or set allow_insecure_key: true", where, u.Host)
		}
		c.Warnings = append(c.Warnings, fmt.Sprintf("backend %q: the API key is sent over plain http (allow_insecure_key)", b.Name))
	}
	return nil
}

// maxContextWindow bounds context_window to something a model could have.
const maxContextWindow = 1 << 24
