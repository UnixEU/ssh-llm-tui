package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// loadYAML loads a config whose file holds body.
func loadYAML(t *testing.T, body string, env map[string]string) (Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(LoadOptions{Path: path, RequireFile: true, Getenv: envFrom(env)})
}

func TestNoBackendsBuildsLegacyDefault(t *testing.T) {
	cfg, err := Load(LoadOptions{Getenv: envFrom(nil)})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Backends) != 1 || cfg.DefaultBackend != LegacyBackendName {
		t.Fatalf("backends %+v default %q", cfg.Backends, cfg.DefaultBackend)
	}
	b := cfg.DefaultBackendConfig()
	if b.Name != "default" || b.Type != TypeDMR || b.URL != "http://host.docker.internal:12434" || !b.Default {
		t.Fatalf("backend %+v", b)
	}
	if b.RequestTimeout.Duration() != 60*time.Second || b.WarmTimeout.Duration() != 10*time.Minute {
		t.Fatalf("timeouts %v %v", b.RequestTimeout.Duration(), b.WarmTimeout.Duration())
	}
	if !b.Manages() || !b.Local() || b.HasKey() {
		t.Fatalf("flags manage=%v local=%v key=%v", b.Manages(), b.Local(), b.HasKey())
	}
	if len(cfg.Warnings) != 0 {
		t.Fatalf("warnings %v", cfg.Warnings)
	}
}

func TestLegacyFileAndEnvFeedTheDefaultBackend(t *testing.T) {
	cfg, err := loadYAML(t, "dmr:\n  base_url: http://runner.example:1234/\n  request_timeout: 5s\n", map[string]string{
		"DMR_WARM_TIMEOUT": "3m",
	})
	if err != nil {
		t.Fatal(err)
	}
	b := cfg.DefaultBackendConfig()
	if b.URL != "http://runner.example:1234" || b.RequestTimeout.Duration() != 5*time.Second || b.WarmTimeout.Duration() != 3*time.Minute {
		t.Fatalf("backend %+v", b)
	}
	cfg, err = Load(LoadOptions{Getenv: envFrom(map[string]string{"DMR_BASE_URL": "https://dmr.example:8443"})})
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.DefaultBackendConfig().URL; got != "https://dmr.example:8443" {
		t.Fatalf("url %q", got)
	}
}

func TestListedBackends(t *testing.T) {
	cfg, err := loadYAML(t, `
backends:
  - name: first
    type: dmr
    url: http://one.example:12434/
  - name: second
    type: DMR
    url: https://two.example
    default: true
    manage_lifecycle: false
    local_resources: true
    request_timeout: 7s
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Backends) != 2 || cfg.DefaultBackend != "second" {
		t.Fatalf("backends %+v default %q", cfg.Backends, cfg.DefaultBackend)
	}
	first, _ := cfg.Backend("FIRST")
	second, _ := cfg.Backend("second")
	if first.URL != "http://one.example:12434" || first.Default || !first.Manages() || first.Local() {
		t.Fatalf("first %+v", first)
	}
	if first.RequestTimeout.Duration() != 60*time.Second || first.WarmTimeout.Duration() != 10*time.Minute {
		t.Fatalf("first timeouts %v %v", first.RequestTimeout.Duration(), first.WarmTimeout.Duration())
	}
	if !second.Default || second.Type != TypeDMR || second.Manages() || !second.Local() || second.RequestTimeout.Duration() != 7*time.Second {
		t.Fatalf("second %+v", second)
	}
}

func TestOnlyBackendIsTheDefault(t *testing.T) {
	cfg, err := loadYAML(t, "backends:\n  - name: only\n    type: dmr\n    url: http://x.example:1\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultBackend != "only" || !cfg.Backends[0].Default {
		t.Fatalf("default %q", cfg.DefaultBackend)
	}
}

func TestDefaultBackendEnv(t *testing.T) {
	body := "backends:\n  - {name: a, type: dmr, url: 'http://a.example:1'}\n  - {name: b, type: dmr, url: 'http://b.example:1'}\n"
	if _, err := loadYAML(t, body, nil); err == nil || !strings.Contains(err.Error(), "default") {
		t.Fatalf("two backends, no default: %v", err)
	}
	cfg, err := loadYAML(t, body, map[string]string{"DEFAULT_BACKEND": "B"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultBackend != "b" || cfg.Backends[0].Default || !cfg.Backends[1].Default {
		t.Fatalf("default %q %+v", cfg.DefaultBackend, cfg.Backends)
	}
	if _, err := loadYAML(t, body, map[string]string{"DEFAULT_BACKEND": "nope"}); err == nil || !strings.Contains(err.Error(), "DEFAULT_BACKEND") {
		t.Fatalf("unknown default: %v", err)
	}
	// The env var wins over the marked entry.
	marked := "backends:\n  - {name: a, type: dmr, url: 'http://a.example:1', default: true}\n  - {name: b, type: dmr, url: 'http://b.example:1'}\n"
	cfg, err = loadYAML(t, marked, map[string]string{"DEFAULT_BACKEND": "b"})
	if err != nil || cfg.DefaultBackend != "b" {
		t.Fatalf("env override: %v %q", err, cfg.DefaultBackend)
	}
}

func TestBackendsWinOverLegacy(t *testing.T) {
	body := `
dmr:
  base_url: http://legacy.example:1
backends:
  - {name: a, type: dmr, url: 'http://a.example:1'}
  - {name: b, type: dmr, url: 'http://b.example:1', default: true}
`
	cfg, err := loadYAML(t, body, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.DefaultBackendConfig().URL; got != "http://b.example:1" {
		t.Fatalf("url %q", got)
	}
	if len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0], "legacy") {
		t.Fatalf("warnings %v", cfg.Warnings)
	}

	// DMR_* applies to the default backend only.
	cfg, err = loadYAML(t, body, map[string]string{"DMR_BASE_URL": "http://env.example:9", "DMR_REQUEST_TIMEOUT": "9s"})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := cfg.Backend("a")
	b, _ := cfg.Backend("b")
	if b.URL != "http://env.example:9" || b.RequestTimeout.Duration() != 9*time.Second {
		t.Fatalf("default backend %+v", b)
	}
	if a.URL != "http://a.example:1" || a.RequestTimeout.Duration() != 60*time.Second {
		t.Fatalf("other backend changed: %+v", a)
	}
	if len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0], "DMR_BASE_URL") {
		t.Fatalf("warnings %v", cfg.Warnings)
	}

	// Without dmr.* or DMR_*, there is nothing to warn about.
	cfg, err = loadYAML(t, "backends:\n  - {name: a, type: dmr, url: 'http://a.example:1'}\n", nil)
	if err != nil || len(cfg.Warnings) != 0 {
		t.Fatalf("%v %v", err, cfg.Warnings)
	}
}

func TestBackendValidationErrors(t *testing.T) {
	entry := func(fields string) string { return "backends:\n  - " + fields + "\n" }
	for _, tc := range []struct {
		name string
		yaml string
		want string
	}{
		{"no name", entry("{type: dmr, url: 'http://a.example:1'}"), "name must be"},
		{"bad name", entry("{name: 'a b', type: dmr, url: 'http://a.example:1'}"), "name must be"},
		{"duplicate", "backends:\n  - {name: a, type: dmr, url: 'http://a.example:1'}\n  - {name: A, type: dmr, url: 'http://b.example:1', default: true}\n", "used twice"},
		{"unknown type", entry("{name: a, type: ollama, url: 'http://a.example:1'}"), `type "ollama" must be one of`},
		{"no type", entry("{name: a, url: 'http://a.example:1'}"), "must be one of"},
		{"stream usage", entry("{name: a, type: openai, url: 'https://a.example/v1', stream_usage: sometimes}"), "stream_usage"},
		{"negative window", entry("{name: a, type: openai, url: 'https://a.example/v1', context_window: -1}"), "context_window must be between"},
		{"huge window", entry("{name: a, type: openai, url: 'https://a.example/v1', context_window: 999999999}"), "context_window must be between"},
		{"window on dmr", entry("{name: a, type: dmr, url: 'http://a.example:1', context_window: 4096}"), "context_window applies to types openai and llamacpp"},
		{"openai local", entry("{name: a, type: openai, url: 'https://a.example/v1', local_resources: true}"), "local_resources does not apply"},
		{"openai lifecycle", entry("{name: a, type: openai, url: 'https://a.example/v1', manage_lifecycle: true}"), "manage_lifecycle does not apply"},
		{"tls on http", entry("{name: a, type: openai, url: 'http://a.example/v1', tls: {insecure_skip_verify: true}}"), "tls settings need an https url"},
		{"missing ca", entry("{name: a, type: openai, url: 'https://a.example/v1', tls: {ca_file: /nonexistent/ca.pem}}"), "ca_file"},
		{"key over http", entry("{name: a, type: openai, url: 'http://a.example/v1', api_key_env: K}"), "over plain http to a.example"},
		{"auto", entry("{name: a, type: auto, url: 'http://a.example:1'}"), `type "auto" is not supported yet (available: dmr, llamacpp, openai)`},
		{"no url", entry("{name: a, type: dmr}"), "url: is empty"},
		{"ftp url", entry("{name: a, type: dmr, url: 'ftp://a.example'}"), "http:// or https://"},
		{"no host", entry("{name: a, type: dmr, url: 'http://'}"), "missing a host"},
		{"userinfo", entry("{name: a, type: dmr, url: 'http://user:pw0rd@a.example'}"), "must not contain a user name"},
		{"query", entry("{name: a, type: dmr, url: 'http://a.example/?k=v'}"), "query string"},
		{"two defaults", "backends:\n  - {name: a, type: dmr, url: 'http://a.example:1', default: true}\n  - {name: b, type: dmr, url: 'http://b.example:1', default: true}\n", "both marked default"},
		{"both key sources", entry("{name: a, type: dmr, url: 'http://a.example:1', api_key_env: K, api_key_file: /x}"), "not both"},
		{"dmr with key", entry("{name: a, type: dmr, url: 'http://a.example:1', api_key_env: K}"), "type dmr does not send an API key"},
		{"bad duration", entry("{name: a, type: dmr, url: 'http://a.example:1', warm_timeout: soon}"), "duration"},
		{"not a mapping", "backends:\n  - just-a-string\n", "must be a mapping"},
		{"unknown field", entry("{name: a, type: dmr, url: 'http://a.example:1', base_url: x}"), `unknown backend field "base_url"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadYAML(t, tc.yaml, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "pw0rd") {
				t.Fatalf("error repeats the URL password: %v", err)
			}
		})
	}
}

func TestInlineKeyIsRefusedWithoutEchoingIt(t *testing.T) {
	const key = "sk-test-0123456789abcdef"
	for _, field := range []string{"api_key", "apiKey", "key", "token", "password", "secret", "authorization", "bearer"} {
		_, err := loadYAML(t, "backends:\n  - name: a\n    type: dmr\n    url: http://a.example:1\n    "+field+": "+key+"\n", nil)
		if err == nil {
			t.Fatalf("%s: inline key accepted", field)
		}
		if strings.Contains(err.Error(), key) {
			t.Fatalf("%s: error contains the key: %v", field, err)
		}
		if !strings.Contains(err.Error(), "api_key_env or api_key_file") || !strings.Contains(err.Error(), "line 5") {
			t.Fatalf("%s: unhelpful error: %v", field, err)
		}
	}
}

func TestMistypedFieldDoesNotEchoItsValue(t *testing.T) {
	const val = "sk-test-0123456789abcdef"
	_, err := loadYAML(t, "backends:\n  - name: a\n    type: dmr\n    url: http://a.example:1\n    manage_lifecycle: "+val+"\n", nil)
	if err == nil {
		t.Fatal("bool field accepted a string")
	}
	if strings.Contains(err.Error(), val) {
		t.Fatalf("error contains the value: %v", err)
	}
}

func TestKeysFromEnvAndFile(t *testing.T) {
	const envKey, fileKey = "env-key-0123456789", "file-key-9876543210"
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "key")
	if err := os.WriteFile(keyFile, []byte(fileKey+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	body := `
backends:
  - {name: a, type: openai, url: 'https://a.example/v1', api_key_env: A_KEY, default: true}
  - {name: b, type: openai, url: 'https://b.example/v1', api_key_file: ` + keyFile + `}
  - {name: c, type: openai, url: 'https://c.example/v1'}
`
	cfg, err := loadYAML(t, body, map[string]string{"A_KEY": "  " + envKey + " "})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := cfg.Backend("a")
	b, _ := cfg.Backend("b")
	c, _ := cfg.Backend("c")
	if a.APIKey.Reveal() != envKey || b.APIKey.Reveal() != fileKey || c.HasKey() {
		t.Fatalf("keys %v %v %v", a.APIKey.Reveal() == envKey, b.APIKey.Reveal() == fileKey, c.HasKey())
	}
	// Defaults for a non-dmr backend: no unload, not local.
	if a.Manages() || a.Local() {
		t.Fatalf("flags manage=%v local=%v", a.Manages(), a.Local())
	}
	// The key never shows when the config is printed.
	for _, out := range []string{
		formatAll(cfg), formatAll(a), formatAll(&b),
	} {
		if strings.Contains(out, envKey) || strings.Contains(out, fileKey) {
			t.Fatalf("a key was printed: %s", out)
		}
	}
}

func TestKeyErrorsNameTheSourceNotTheValue(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	spaced := filepath.Join(dir, "spaced")
	if err := os.WriteFile(spaced, []byte("part-one part-two"), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	entry := func(k, v string) string {
		return "backends:\n  - {name: a, type: openai, url: 'https://a.example/v1', " + k + ": " + v + "}\n"
	}
	for _, tc := range []struct {
		name string
		yaml string
		env  map[string]string
		want string
	}{
		{"env unset", entry("api_key_env", "A_KEY"), nil, "A_KEY is not set"},
		{"env blank", entry("api_key_env", "A_KEY"), map[string]string{"A_KEY": "  "}, "A_KEY is not set"},
		{"env spaces", entry("api_key_env", "A_KEY"), map[string]string{"A_KEY": "secret-one secret-two"}, "whitespace"},
		{"file missing", entry("api_key_file", missing), nil, missing},
		{"file dir", entry("api_key_file", dir), nil, "is not a regular file"},
		{"file spaced", entry("api_key_file", spaced), nil, "whitespace"},
		{"file empty", entry("api_key_file", empty), nil, "is empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadYAML(t, tc.yaml, tc.env)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want %q", err, tc.want)
			}
			for _, leak := range []string{"secret-one", "secret-two", "part-one", "part-two"} {
				if strings.Contains(err.Error(), leak) {
					t.Fatalf("error contains the key: %v", err)
				}
			}
		})
	}
}

func TestExampleBackendsBlockLoads(t *testing.T) {
	// The commented example in default.yaml must stay valid when enabled.
	var out []string
	in := false
	for _, line := range strings.Split(string(defaultYAML()), "\n") {
		switch {
		case strings.HasPrefix(line, "# backends:"):
			in = true
		case in && (strings.HasPrefix(line, "#   ") || line == "#"):
		case in:
			in = false
		}
		if in {
			out = append(out, strings.TrimPrefix(strings.TrimPrefix(line, "# "), "#"))
		}
	}
	if len(out) < 5 {
		t.Fatalf("example block not found: %q", out)
	}
	cfg, err := loadYAML(t, strings.Join(out, "\n")+"\n", map[string]string{"BACKEND_API_KEY": "placeholder-key-0123"})
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(out, "\n"))
	}
	b := cfg.DefaultBackendConfig()
	if b.Name != "local-dmr" || !b.Local() || !b.Manages() {
		t.Fatalf("backend %+v", b)
	}
	h, ok := cfg.Backend("hosted")
	if !ok || h.Type != TypeOpenAI || h.ContextWindow != 131072 || !h.HasKey() || h.StreamUsage != "auto" {
		t.Fatalf("hosted %+v", h)
	}
	l, ok := cfg.Backend("llama-router")
	if !ok || l.Type != TypeLlamaCpp || l.Manages() || l.Local() || l.HasKey() || l.ContextWindow != 32768 {
		t.Fatalf("llama-router %+v", l)
	}
}

// formatAll prints v with every common verb, as a log call might.
func formatAll(v any) string {
	return fmt.Sprintf("%v|%+v|%#v|%s", v, v, v, v)
}

// writeCA writes a throwaway self-signed certificate as a PEM file.
func writeCA(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestOpenAIBackendOptions(t *testing.T) {
	ca := writeCA(t)
	cfg, err := loadYAML(t, `
backends:
  - name: hosted
    type: openai
    url: https://api.example.com/v1/
    api_key_env: HOSTED_KEY
    stream_usage: OFF
    context_window: 131072
    request_timeout: 30s
    tls: {ca_file: `+ca+`}
    default: true
  - name: bench
    type: openai
    url: http://127.0.0.1:8080/v1
    api_key_env: HOSTED_KEY
  - name: lan
    type: openai
    url: http://lan.example:8080/v1
    api_key_env: HOSTED_KEY
    allow_insecure_key: true
  - name: lab
    type: openai
    url: https://lab.example/v1
    tls: {insecure_skip_verify: true}
`, map[string]string{"HOSTED_KEY": "k-0123456789"})
	if err != nil {
		t.Fatal(err)
	}
	h := cfg.DefaultBackendConfig()
	if h.URL != "https://api.example.com/v1" || h.StreamUsage != "off" || h.ContextWindow != 131072 || h.TLS.CAFile != ca || !h.HasKey() {
		t.Fatalf("hosted %+v", h)
	}
	if h.RequestTimeout.Duration() != 30*time.Second || h.Manages() || h.Local() {
		t.Fatalf("hosted flags %+v", h)
	}
	if b, _ := cfg.Backend("bench"); !b.HasKey() {
		t.Fatal("loopback http key refused")
	}
	if len(cfg.Warnings) != 2 {
		t.Fatalf("warnings %v", cfg.Warnings)
	}
	joined := strings.Join(cfg.Warnings, "\n")
	if !strings.Contains(joined, `"lan"`) || !strings.Contains(joined, `"lab"`) || strings.Contains(joined, "k-0123456789") {
		t.Fatalf("warnings %v", cfg.Warnings)
	}
}

func TestCAFileMustHoldACertificate(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(bad, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := loadYAML(t, "backends:\n  - {name: a, type: openai, url: 'https://a.example/v1', tls: {ca_file: "+bad+"}}\n", nil)
	if err == nil || !strings.Contains(err.Error(), "holds no PEM certificate") {
		t.Fatalf("error %v", err)
	}
}

func TestStreamUsageDefaultsFollowChatSetting(t *testing.T) {
	cfg, err := loadYAML(t, "backends:\n  - {name: a, type: openai, url: 'https://a.example/v1'}\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.DefaultBackendConfig().StreamUsage; got != "" {
		t.Fatalf("stream_usage %q", got)
	}
}

func TestLlamaCppBackendOptions(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "llama_key")
	if err := os.WriteFile(keyFile, []byte("k-llama-0123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadYAML(t, `
backends:
  - name: local-dmr
    type: dmr
    url: http://host.docker.internal:12434
    default: true
  - name: llama-router
    type: llamacpp
    url: https://llama.example:8443/
    api_key_file: `+keyFile+`
    warm_timeout: 20m
  - name: llama-gpu
    type: llamacpp
    url: http://127.0.0.1:8080
    manage_lifecycle: true
    local_resources: true
    context_window: 32768
    stream_usage: on
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := cfg.Backend("llama-router")
	if r.Type != TypeLlamaCpp || !r.HasKey() || r.APIKey.Reveal() != "k-llama-0123456789" || r.Manages() || r.Local() ||
		r.WarmTimeout.Duration() != 20*time.Minute {
		t.Fatalf("router %+v", r)
	}
	g, _ := cfg.Backend("llama-gpu")
	if !g.Manages() || !g.Local() || g.ContextWindow != 32768 || g.StreamUsage != "on" || g.HasKey() {
		t.Fatalf("gpu %+v", g)
	}
	if len(cfg.Warnings) != 0 {
		t.Fatalf("warnings %v", cfg.Warnings)
	}
	_, err = loadYAML(t, `
backends:
  - {name: a, type: llamacpp, url: 'http://llama.example:8080', api_key_env: LLAMA_KEY, default: true}
`, map[string]string{"LLAMA_KEY": "k-llama-0123456789"})
	if err == nil || !strings.Contains(err.Error(), "plain http") || strings.Contains(err.Error(), "k-llama") {
		t.Fatalf("key over http: %v", err)
	}
}
