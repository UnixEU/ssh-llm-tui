package dmr

import "strings"

// maxErrorBody is the largest HTTP error body stored on an HTTPError.
// llama.cpp verbose logs can be long; the useful lines are usually at the end.
const maxErrorBody = 8 << 10

// errorBody keeps an HTTP error payload for later display. Newlines are
// preserved. Bodies longer than maxErrorBody keep a tail that starts on a
// line boundary, so a mid-log cut does not drop the last meaningful lines.
func errorBody(b []byte) string {
	s := strings.TrimSpace(string(b))
	if s == "" {
		return ""
	}
	if len(s) <= maxErrorBody {
		return s
	}
	tail := s[len(s)-maxErrorBody:]
	if i := strings.IndexByte(tail, '\n'); i >= 0 && i < len(tail)-1 {
		tail = tail[i+1:]
	}
	return "…[earlier output omitted]\n" + tail
}
