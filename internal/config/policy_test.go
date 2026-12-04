package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/UnixEU/ssh-llm-tui/internal/netguard"
)

func keysEnv(t *testing.T, extra map[string]string) map[string]string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(path, []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"AUTH_MODE": "keys", "AUTHORIZED_KEYS_PATH": path}
	for k, v := range extra {
		env[k] = v
	}
	return env
}

func TestPolicyDefaultsOff(t *testing.T) {
	cfg, err := Load(LoadOptions{Getenv: envFrom(nil)})
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.BackendPolicy
	if p.Mode != netguard.Off || p.CustomOn() || p.Timeout() != 5*time.Second {
		t.Fatalf("policy %+v", p)
	}
}

func TestPolicyModes(t *testing.T) {
	for _, tc := range []struct {
		name string
		yaml string
		env  map[string]string
		mode netguard.Mode
		want string // error substring, empty for success
	}{
		{name: "off unquoted", yaml: "backend_policy:\n  custom_urls: off\n", mode: netguard.Off},
		{name: "allowlist", yaml: "backend_policy:\n  custom_urls: allowlist\n  allow_hosts: [llm.example.com, '198.51.100.0/24', 'gpu.example.com:8080']\n", mode: netguard.Allowlist},
		{name: "allowlist from env", env: map[string]string{"ALLOW_CUSTOM_URLS": "allowlist", "CUSTOM_URL_ALLOW_HOSTS": "llm.example.com, 192.0.2.7"}, mode: netguard.Allowlist},
		{name: "allowlist empty", yaml: "backend_policy:\n  custom_urls: allowlist\n", want: "needs at least one allow_hosts entry"},
		{name: "bad entry", yaml: "backend_policy:\n  custom_urls: allowlist\n  allow_hosts: ['198.51.100.0/99']\n", want: "not a valid CIDR"},
		{name: "bad mode", yaml: "backend_policy:\n  custom_urls: sometimes\n", want: "must be off, allowlist or any"},
		{name: "any with open auth", yaml: "backend_policy:\n  custom_urls: any\n", want: "refused while auth_mode is open"},
		{name: "any from env with open auth", env: map[string]string{"ALLOW_CUSTOM_URLS": "any"}, want: "refused while auth_mode is open"},
		{name: "long probe", yaml: "backend_policy:\n  probe_timeout: 2h\n", want: "probe_timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := tc.yaml
			if body == "" {
				body = "chat:\n  title: x\n"
			}
			cfg, err := loadYAML(t, body, tc.env)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error %v, want %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cfg.BackendPolicy.Mode != tc.mode {
				t.Fatalf("mode %q, want %q", cfg.BackendPolicy.Mode, tc.mode)
			}
		})
	}
}

func TestPolicyAnyNeedsKeys(t *testing.T) {
	cfg, err := loadYAML(t, "backend_policy:\n  custom_urls: any\n", keysEnv(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BackendPolicy.Mode != netguard.Any || !cfg.BackendPolicy.CustomOn() {
		t.Fatalf("policy %+v", cfg.BackendPolicy)
	}
}

func TestPolicyAllowHostsIgnoredWhenOff(t *testing.T) {
	cfg, err := loadYAML(t, "backend_policy:\n  allow_hosts: [llm.example.com]\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(cfg.Warnings, "\n"), "allow_hosts is ignored") {
		t.Fatalf("warnings %q", cfg.Warnings)
	}
}

func TestAutoTypeLoads(t *testing.T) {
	cfg, err := loadYAML(t, "backends:\n  - {name: a, type: auto, url: 'http://a.example:1', context_window: 8192}\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	b := cfg.DefaultBackendConfig()
	if b.Type != TypeAuto || b.Manages() || b.ContextWindow != 8192 {
		t.Fatalf("backend %+v", b)
	}
}
