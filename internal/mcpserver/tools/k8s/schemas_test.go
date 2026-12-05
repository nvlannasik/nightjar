package k8s

import (
	"regexp"
	"testing"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

var (
	nsRE  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	winRE = regexp.MustCompile(`^\d+[mhd]$`)
)

// Ports of schemas.test.ts (blankToUndefined) onto Optional / Pattern.

func TestBlankIsAbsent(t *testing.T) {
	// 'an empty string reads as absent, not as an invalid value'
	for _, a := range []mcpserver.Args{{"namespace": ""}, {}} {
		if v, err := Optional(a, "namespace", nsRE); v != "" || err != nil {
			t.Errorf("%v -> %q, %v", a, v, err)
		}
	}
	// 'an empty string falls through to the default when there is one'
	if v, err := Pattern(mcpserver.Args{"window": ""}, "window", winRE, "24h"); v != "24h" || err != nil {
		t.Errorf("blank window -> %q, %v", v, err)
	}
	if v, err := Pattern(mcpserver.Args{"window": "7d"}, "window", winRE, "24h"); v != "7d" || err != nil {
		t.Errorf("7d -> %q, %v", v, err)
	}
}

func TestRealValueStillValidated(t *testing.T) {
	// "a real value is still validated exactly as before"
	if v, err := Optional(mcpserver.Args{"namespace": "sample-apps"}, "namespace", nsRE); v != "sample-apps" || err != nil {
		t.Errorf("valid namespace -> %q, %v", v, err)
	}
	if _, err := Optional(mcpserver.Args{"namespace": "Not-A-Namespace"}, "namespace", nsRE); err == nil {
		t.Error("Not-A-Namespace accepted")
	}
	if _, err := Pattern(mcpserver.Args{"window": "yesterday"}, "window", winRE, "24h"); err == nil {
		t.Error("yesterday accepted")
	}
	// "whitespace is NOT treated as blank"
	if _, err := Optional(mcpserver.Args{"namespace": " "}, "namespace", nsRE); err == nil {
		t.Error("whitespace accepted")
	}
}

func TestNamespaceDefaults(t *testing.T) {
	// NS = z.object({ namespace: z.string().default("default") }): only an omitted key defaults.
	for _, c := range []struct {
		a    mcpserver.Args
		want string
	}{{mcpserver.Args{}, "default"}, {mcpserver.Args{"namespace": "x"}, "x"}, {mcpserver.Args{"namespace": ""}, ""}} {
		if got := Namespace(c.a); got != c.want {
			t.Errorf("%v -> %q, want %q", c.a, got, c.want)
		}
	}
}
