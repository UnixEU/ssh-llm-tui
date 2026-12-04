package backend

import "strings"

// MaxErrorBody is the largest HTTP error body stored on an HTTPError.
// llama.cpp verbose logs can be long; the useful lines are usually at the end.
const MaxErrorBody = 8 << 10

// ErrorBody keeps an HTTP error payload for later display. Newlines are
// preserved. Bodies longer than MaxErrorBody keep a tail that starts on a
// line boundary, so a mid-log cut does not drop the last meaningful lines.
func ErrorBody(b []byte) string {
	s := strings.TrimSpace(string(b))
	if s == "" {
		return ""
	}
	if len(s) <= MaxErrorBody {
		return s
	}
	tail := s[len(s)-MaxErrorBody:]
	if i := strings.IndexByte(tail, '\n'); i >= 0 && i < len(tail)-1 {
		tail = tail[i+1:]
	}
	return "…[earlier output omitted]\n" + tail
}
