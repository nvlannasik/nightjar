// Package redact is the one place a URL is made safe to show: scheme, host, port and path, nothing that
// authenticates. Every text that leaves the API from a failed call passes through URLs.
package redact

import (
	"net/url"
	"regexp"
	"strings"
)

// URL is a URL as the page may show it. A base URL may carry credentials (https://user:pass@host/v1, or a
// token as the user name) and a query may carry a token; neither identifies a dependency.
//
// A URL with no host is "(unparseable)", never echoed: without // after the scheme, "user:pass@host/v1"
// parses as an opaque path, and clearing the userinfo would leave the password in the output. A path with an
// "@" is refused too: "https://user:123/SECRET@h" puts the password in the host and the "@" in the path.
func URL(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return "not configured"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || strings.Contains(u.Path, "@") || strings.Contains(u.RawPath, "@") {
		return "(unparseable)"
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	if u.Path == "" {
		u.Path = "/" // WHATWG URL's toString, which the TS page showed
	}
	return u.String()
}

var urlInText = regexp.MustCompile(`(?i)https?://[^\s"']+`)

// URLs redacts every URL in a text, e.g. a Go transport error (Post "http://h/mcp?token=…": EOF), whose
// url.Error hides only a password. Redact before cutting a text to length: a cut inside the user info would
// leave a part of it.
func URLs(text string) string { return urlInText.ReplaceAllStringFunc(text, URL) }
