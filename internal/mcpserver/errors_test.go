package mcpserver

import (
	"errors"
	"strings"
	"testing"
)

// Ports src/utils/errors/index.test.ts (conciseCause) case for case.
func TestConciseCause(t *testing.T) {
	k8sNotFound := &BodyError{
		Msg:  "HTTP-Code: 404\nMessage: Unknown API Status Code!\nBody: \"{\\\"kind\\\":\\\"Status\\\"}\"\nHeaders: {\"audit-id\":\"x\"}",
		Body: `{"kind":"Status","status":"Failure","message":"pods \"api-123\" not found","code":404}`,
	}
	axios := func(status int, data any) error {
		return &HTTPError{Status: status, Msg: "Request failed with status code 400", Data: data}
	}
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"extracts the K8s Status message from a string body", k8sNotFound, `pods "api-123" not found`},
		{"extracts message from an already-parsed object body",
			&BodyError{Body: map[string]any{"message": `deployments.apps "x" is forbidden`}}, `deployments.apps "x" is forbidden`},
		{"falls back to trimming the HTTP dump off the message",
			errors.New("HTTP-Code: 500\nMessage: boom\nBody: \"...\"\nHeaders: {\"a\":\"b\"}"), "HTTP-Code: 500 Message: boom"},
		{"plain errors pass through unchanged", errors.New("getaddrinfo ENOTFOUND prometheus"), "getaddrinfo ENOTFOUND prometheus"},
		{"surfaces the Prometheus error body",
			axios(400, map[string]any{"status": "error", "errorType": "bad_data", "error": `1:9: parse error: unexpected ")"`}),
			`400 1:9: parse error: unexpected ")"`},
		{"surfaces a Loki-style message body",
			axios(400, map[string]any{"status": "error", "message": "parse error at line 1: syntax error"}),
			"400 parse error at line 1: syntax error"},
		{"surfaces a plain-text body", axios(502, "upstream connect error"), "502 upstream connect error"},
		{"a connection error with no response still falls back to the message",
			errors.New("connect ECONNREFUSED 10.0.0.1:9090"), "connect ECONNREFUSED 10.0.0.1:9090"},
	}
	for _, c := range cases {
		if got := conciseCause(c.err); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

func TestConciseCauseCollapsesAndCaps(t *testing.T) {
	if got := conciseCause(&HTTPError{Status: 400, Msg: "x", Data: "a\n\n  b "}); got != "400 a b" {
		t.Errorf("got %q", got)
	}
	if got := conciseCause(&HTTPError{Status: 500, Msg: "x", Data: strings.Repeat("z", 900)}); len(got) != 500 {
		t.Errorf("len %d", len(got))
	}
}
