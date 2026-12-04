package backend

import (
	"errors"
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

// ClassifiedError is an error a backend has tagged with its kind and, when
// it knows better than the generic heuristics, with the cause. Diagnose
// uses the cause as given and fills in the rest from the wrapped error.
type ClassifiedError struct {
	// Kind is the backend type, such as "llamacpp".
	Kind string
	// Cause is the backend's own classification. CauseOther leaves it to
	// Diagnose.
	Cause Cause
	// Summary replaces the generic summary when Cause is set.
	Summary string
	// Err is the underlying error. It is never nil.
	Err error
}

func (e *ClassifiedError) Error() string {
	if e.Err == nil {
		return e.Summary
	}
	return e.Err.Error()
}

func (e *ClassifiedError) Unwrap() error { return e.Err }

func (e *ClassifiedError) report() Report {
	var r Report
	if e.Err != nil {
		r = Diagnose(e.Err)
	}
	if e.Cause != CauseOther {
		r.Cause = e.Cause
		if e.Summary != "" {
			r.Summary = e.Summary
		}
		// Lead with the server's own message rather than the whole
		// request line and JSON.
		var he *HTTPError
		if errors.As(e.Err, &he) {
			if lines := bodyLines(he.Body); len(lines) > 0 {
				r.KeyLines = lines
			}
		}
	}
	r.Kind = e.Kind
	return r
}
