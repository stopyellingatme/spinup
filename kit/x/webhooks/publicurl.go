package webhooks

import (
	"net/http"
	"strings"
)

// PublicURL returns the address that a vendor called for r: origin, then the escaped path of r,
// then "?" and the raw query when the query is not empty. origin is the external origin of section 8.
// It does not decode a part, and it does not encode a part again.
//
// It reads only the path and the raw query of r. It reads no header, so a Host or a
// forwarding header of a caller changes nothing (ADR 0050 section 2.4). An empty origin
// gives the empty text.
func PublicURL(origin string, r *http.Request) string {
	origin = strings.TrimRight(origin, "/")
	if origin == "" || r == nil || r.URL == nil {
		return ""
	}
	path := r.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	if r.URL.RawQuery == "" {
		return origin + path
	}
	return origin + path + "?" + r.URL.RawQuery
}
