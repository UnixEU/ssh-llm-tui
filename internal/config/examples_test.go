package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(filepath.Join(dir, "..", ".."))
}

func TestLlamaCppExampleConfigLoads(t *testing.T) {
	root := repoRoot(t)
	cfg, err := Load(LoadOptions{
		Path:        filepath.Join(root, "config.llamacpp.example.yaml"),
		RequireFile: true,
		Getenv:      envFrom(nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	b := cfg.DefaultBackendConfig()
	if b.Name != "llama-router" || b.Type != TypeLlamaCpp || b.URL != "http://llama-server:8080" {
		t.Fatalf("backend %+v", b)
	}
	if !b.Manages() || !b.Local() || b.ContextWindow != 32768 {
		t.Fatalf("flags %+v", b)
	}
	if cfg.BackendPolicy.CustomOn() {
		t.Fatal("custom URLs on in the example")
	}
}

func TestOpenAIExampleConfigLoads(t *testing.T) {
	root := repoRoot(t)
	raw, err := os.ReadFile(filepath.Join(root, "config.openai.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(t.TempDir(), "backend_api_key")
	if err := os.WriteFile(key, []byte("placeholder-key-0123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(string(raw), "/run/secrets/backend_api_key", key, 1)
	if body == string(raw) {
		t.Fatal("example does not use api_key_file: /run/secrets/backend_api_key")
	}
	cfg, err := loadYAML(t, body, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := cfg.DefaultBackendConfig()
	if b.Name != "hosted" || b.Type != TypeOpenAI || b.URL != "https://api.example.com/v1" || !b.HasKey() {
		t.Fatalf("backend %+v", b)
	}
	if b.APIKeyFile != key || b.ContextWindow != 131072 || b.StreamUsage != "auto" {
		t.Fatalf("key path or window %+v", b)
	}
}

func TestComposeFilesParse(t *testing.T) {
	// docker is not required: this only checks that the files are valid
	// YAML and that the example services, images and secret are present.
	root := repoRoot(t)
	type composeFile struct {
		Name     string
		Services map[string]map[string]any `yaml:"services"`
		Secrets  map[string]map[string]any `yaml:"secrets"`
		Volumes  map[string]any            `yaml:"volumes"`
	}
	cases := []struct {
		file     string
		services []string
		image    map[string]string
		secret   string
		volume   string
		noDMR    bool
	}{
		{
			file:     "docker-compose.yml",
			services: []string{"ssh-llm-tui"},
			image:    map[string]string{"ssh-llm-tui": "ssh-llm-tui:1.5.1"},
		},
		{
			file:     "docker-compose.amd.yml",
			services: []string{"ssh-llm-tui"},
			image:    map[string]string{"ssh-llm-tui": "ssh-llm-tui:1.5.1"},
		},
		{
			file:     "docker-compose.llamacpp.yml",
			services: []string{"ssh-llm-tui", "llama-server"},
			image: map[string]string{
				"ssh-llm-tui":  "ssh-llm-tui:1.5.1",
				"llama-server": "ghcr.io/ggml-org/llama.cpp:server-cuda",
			},
			volume: "llama-models",
			noDMR:  true,
		},
		{
			file:     "docker-compose.llamacpp.amd.yml",
			services: []string{"ssh-llm-tui", "llama-server"},
			image: map[string]string{
				"ssh-llm-tui":  "ssh-llm-tui:1.5.1",
				"llama-server": "ghcr.io/ggml-org/llama.cpp:server-rocm",
			},
			volume: "llama-models",
			noDMR:  true,
		},
		{
			file:     "docker-compose.openai.yml",
			services: []string{"ssh-llm-tui"},
			image:    map[string]string{"ssh-llm-tui": "ssh-llm-tui:1.5.1"},
			secret:   "backend_api_key",
			noDMR:    true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(root, tc.file))
			if err != nil {
				t.Fatal(err)
			}
			var c composeFile
			if err := yaml.Unmarshal(raw, &c); err != nil {
				t.Fatalf("parse: %v", err)
			}
			if c.Name != "ssh-llm-tui" {
				t.Fatalf("project name %q", c.Name)
			}
			for _, name := range tc.services {
				svc, ok := c.Services[name]
				if !ok {
					t.Fatalf("missing service %s", name)
				}
				if want := tc.image[name]; want != "" && svc["image"] != want {
					t.Fatalf("%s image %v, want %s", name, svc["image"], want)
				}
			}
			if tc.volume != "" {
				if _, ok := c.Volumes[tc.volume]; !ok {
					t.Fatalf("missing volume %s", tc.volume)
				}
			}
			if tc.secret != "" {
				sec, ok := c.Secrets[tc.secret]
				if !ok {
					t.Fatalf("missing secret %s", tc.secret)
				}
				if sec["file"] != "./backend_api_key" {
					t.Fatalf("secret file %v", sec["file"])
				}
			}
			if tc.noDMR && strings.Contains(string(raw), "DMR_BASE_URL:") && !strings.Contains(string(raw), "# DMR_BASE_URL") {
				// A real env assignment, not a comment, would override a dmr default.
				for _, line := range strings.Split(string(raw), "\n") {
					trim := strings.TrimSpace(line)
					if strings.HasPrefix(trim, "DMR_BASE_URL:") && !strings.HasPrefix(trim, "#") {
						t.Fatalf("example sets DMR_BASE_URL: %s", trim)
					}
				}
			}
		})
	}
}

func TestLocalBackendExampleLoads(t *testing.T) {
	cfg, err := Load(LoadOptions{
		Path:        filepath.Join(repoRoot(t), "config.local-backends.example.yaml"),
		RequireFile: true,
		Getenv:      envFrom(nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, kind := range map[string]string{
		"dmr": TypeDMR, "vllm": TypeOpenAI, "ollama": TypeOpenAI,
		"llama-single": TypeLlamaCpp, "llama-router": TypeLlamaCpp,
	} {
		if b, ok := cfg.Backend(name); !ok || b.Type != kind {
			t.Errorf("%s: got %+v, want %s", name, b, kind)
		}
	}
}
