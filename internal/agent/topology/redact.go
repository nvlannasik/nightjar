package topology

import (
	"net/url"
	"strings"
)

const notConfigured = "not configured"

// Redact is a URL as the page may show it: scheme, host, port and path. A base URL may carry credentials
// (https://user:pass@host/v1) and a query may carry a token; neither identifies a dependency.
//
// A URL with no host is "(unparseable)", never echoed: without // after the scheme, "user:pass@host/v1"
// parses as an opaque path, and clearing the userinfo would leave the password in the output.
func Redact(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return notConfigured
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "(unparseable)"
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	if u.Path == "" {
		u.Path = "/" // WHATWG URL's toString, which the TS page showed
	}
	return u.String()
}
