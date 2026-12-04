package backend

import (
	"fmt"
	"net/url"
)

// RedirectError is returned when a server answers with a redirect that is
// not followed. Redirects to another host are never followed, and neither
// is any redirect when the request carries an API key, so a key is never
// sent anywhere the admin did not name.
type RedirectError struct {
	// Host is where the server pointed, without path, query or user info.
	Host string
	// Keyed is true when the redirect was refused only because the
	// request carried an API key.
	Keyed bool
}

func (e *RedirectError) Error() string {
	switch {
	case e.Host != "" && !e.Keyed:
		return fmt.Sprintf("the server redirected the request to %s; redirects to another host are not followed", e.Host)
	case e.Keyed:
		return "the server redirected the request; redirects are not followed when an API key is set"
	default:
		return "the server redirected the request; the redirect was not followed"
	}
}

// RedirectHost returns the host of u for a RedirectError.
func RedirectHost(u *url.URL) string {
	if u == nil {
		return ""
	}
	return u.Host
}
