package secret

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const key = "sk-test-0123456789abcdef"

func TestSecretNeverPrints(t *testing.T) {
	s := New(key)
	type holder struct {
		Key  Secret
		Ptr  *Secret
		Name string
	}
	h := holder{Key: s, Ptr: &s, Name: "x"}
	for _, out := range []string{
		fmt.Sprint(s), fmt.Sprintf("%v %+v %#v %s %q %x %d", s, s, s, s, s, s, s),
		fmt.Sprintf("%v %+v %#v", h, h, h), fmt.Sprintf("%v", &s), s.String(), s.GoString(),
	} {
		if strings.Contains(out, key) {
			t.Fatalf("secret printed: %s", out)
		}
		if !strings.Contains(out, Mask) {
			t.Fatalf("no mask in %q", out)
		}
	}
	j, err := json.Marshal(h)
	if err != nil || strings.Contains(string(j), key) {
		t.Fatalf("json %s %v", j, err)
	}
	y, err := yaml.Marshal(h)
	if err != nil || strings.Contains(string(y), key) {
		t.Fatalf("yaml %s %v", y, err)
	}
	if s.Reveal() != key || !s.IsSet() || (Secret{}).IsSet() {
		t.Fatal("Reveal or IsSet")
	}
}

func TestClean(t *testing.T) {
	if s, err := Clean(" \t" + key + "\r\n"); err != nil || s.Reveal() != key {
		t.Fatalf("%v", err)
	}
	for _, bad := range []string{"", "  \n", "a b", "a\tb", "a\x00b", "a\x7fb", "a\nb"} {
		if _, err := Clean(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		} else if strings.Contains(err.Error(), "a") && len(bad) > 2 && strings.Contains(err.Error(), bad) {
			t.Fatalf("error echoes the value: %v", err)
		}
	}
}

func TestFromEnv(t *testing.T) {
	get := func(k string) string { return map[string]string{"K": key + "\n", "SPACED": "a b", "BLANK": "  "}[k] }
	if s, err := FromEnv("K", get); err != nil || s.Reveal() != key {
		t.Fatalf("%v", err)
	}
	for _, name := range []string{"MISSING", "BLANK", "SPACED"} {
		_, err := FromEnv(name, get)
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	t.Setenv("SECRET_TEST_KEY", key)
	if s, err := FromEnv("SECRET_TEST_KEY", nil); err != nil || s.Reveal() != key {
		t.Fatalf("os env: %v", err)
	}
}

func TestFromFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if s, err := FromFile(write("ok", key+"\n")); err != nil || s.Reveal() != key {
		t.Fatalf("%v", err)
	}
	// A symlink to a file works, as Docker secret mounts often are.
	link := filepath.Join(dir, "link")
	if err := os.Symlink(filepath.Join(dir, "ok"), link); err != nil {
		t.Fatal(err)
	}
	if s, err := FromFile(link); err != nil || s.Reveal() != key {
		t.Fatalf("symlink: %v", err)
	}
	for name, p := range map[string]string{
		"missing": filepath.Join(dir, "nope"),
		"dir":     dir,
		"empty":   write("empty", "\n"),
		"spaced":  write("spaced", "tok-one tok-two"),
		"big":     write("big", strings.Repeat("k", maxFile+1)),
	} {
		_, err := FromFile(p)
		if err == nil {
			t.Fatalf("%s accepted", name)
		}
		if strings.Contains(err.Error(), "tok-one") || strings.Contains(err.Error(), "kkkk") {
			t.Fatalf("%s: error holds file content: %v", name, err)
		}
	}
}

func TestRedact(t *testing.T) {
	a, b := New(key), New("second-key-value")
	got := Redact("auth failed for "+key+" and second-key-value; "+key, a, b, Secret{})
	if strings.Contains(got, key) || strings.Contains(got, "second-key-value") || strings.Count(got, Mask) != 3 {
		t.Fatalf("redacted %q", got)
	}
	if Redact("nothing here", a) != "nothing here" {
		t.Fatal("changed text without a key")
	}
}

func TestRedactURL(t *testing.T) {
	for in, want := range map[string]string{
		"http://u:p@host:8080/v1?api_key=abc#frag": "http://host:8080/v1",
		"https://host/v1":                          "https://host/v1",
		"https://tok@host/v1/":                     "https://host/v1/",
		"host:8080?x=1":                            "host:8080",
		"u:p@host/path":                            "host/path",
		"":                                         "",
	} {
		if got := RedactURL(in); got != want {
			t.Errorf("RedactURL(%q) = %q, want %q", in, got, want)
		}
	}
}
