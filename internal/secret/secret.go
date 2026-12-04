// Package secret holds API keys so they cannot reach a log line, an error
// string or a JSON document by accident. A Secret prints as *** in every
// format; only Reveal returns the value, and only the code that sets the
// Authorization header should call it.
package secret

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"unicode"
)

// Mask is what a Secret prints as.
const Mask = "***"

// maxFile is the largest key file read. Real keys are far smaller.
const maxFile = 8 << 10

// Secret is a value that must not be printed.
type Secret struct{ v string }

// New wraps v. Surrounding whitespace is not trimmed; Load does that.
func New(v string) Secret { return Secret{v: v} }

// Reveal returns the secret value.
func (s Secret) Reveal() string { return s.v }

// IsSet reports whether the secret holds a value.
func (s Secret) IsSet() bool { return s.v != "" }

// String implements fmt.Stringer.
func (s Secret) String() string { return Mask }

// GoString implements fmt.GoStringer, for %#v.
func (s Secret) GoString() string { return Mask }

// Format implements fmt.Formatter so no verb can print the value.
func (s Secret) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, Mask) }

// MarshalJSON implements json.Marshaler.
func (s Secret) MarshalJSON() ([]byte, error) { return json.Marshal(Mask) }

// MarshalText implements encoding.TextMarshaler.
func (s Secret) MarshalText() ([]byte, error) { return []byte(Mask), nil }

// MarshalYAML implements yaml.Marshaler.
func (s Secret) MarshalYAML() (any, error) { return Mask, nil }

// Clean trims surrounding whitespace (a key file usually ends in a newline)
// and rejects an empty value or one with inner whitespace or control
// characters, which would break an HTTP header. The error never holds the
// value.
func Clean(raw string) (Secret, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return Secret{}, errors.New("the key is empty")
	}
	for _, r := range v {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return Secret{}, errors.New("the key contains whitespace or control characters")
		}
	}
	return Secret{v: v}, nil
}

// FromEnv reads the key from the environment variable name.
func FromEnv(name string, getenv func(string) string) (Secret, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	raw := getenv(name)
	if strings.TrimSpace(raw) == "" {
		return Secret{}, fmt.Errorf("environment variable %s is not set or is empty", name)
	}
	s, err := Clean(raw)
	if err != nil {
		return Secret{}, fmt.Errorf("environment variable %s: %w", name, err)
	}
	return s, nil
}

// FromFile reads the key from a regular file, such as a Docker secret.
// Docker mounts secrets world-readable inside the container, so the file
// mode is not checked.
func FromFile(path string) (Secret, error) {
	f, err := os.Open(path)
	if err != nil {
		return Secret{}, fmt.Errorf("key file: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return Secret{}, fmt.Errorf("key file %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return Secret{}, fmt.Errorf("key file %s is not a regular file", path)
	}
	if info.Size() > maxFile {
		return Secret{}, fmt.Errorf("key file %s is larger than %d bytes", path, maxFile)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return Secret{}, fmt.Errorf("key file %s: %w", path, err)
	}
	s, err := Clean(string(raw))
	if err != nil {
		return Secret{}, fmt.Errorf("key file %s: %w", path, err)
	}
	return s, nil
}

// Redact replaces every occurrence of each set secret in text with ***.
// Use it on anything built from a server reply or an error before it is
// logged or shown.
func Redact(text string, secrets ...Secret) string {
	for _, s := range secrets {
		if s.v != "" {
			text = strings.ReplaceAll(text, s.v, Mask)
		}
	}
	return text
}

// RedactURL drops the user info, query string and fragment from a URL so it
// is safe to show. Text that is not a URL is returned with any
// user:pass@ prefix removed as far as it can be told.
func RedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return redactLoose(raw)
	}
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""
	return u.String()
}

func redactLoose(raw string) string {
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	if at := strings.LastIndex(raw, "@"); at >= 0 {
		scheme := ""
		if i := strings.Index(raw, "://"); i >= 0 && i < at {
			scheme = raw[:i+3]
		}
		raw = scheme + raw[at+1:]
	}
	return raw
}
