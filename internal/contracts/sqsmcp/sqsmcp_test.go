package sqsmcp_test

import (
	"testing"

	"github.com/nvlannasik/nightjar/internal/contracts/internal/goldentest"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsmcp"
)

func TestGoldenRoundTrip(t *testing.T) {
	goldentest.Run(t, map[string]func() any{
		"request_": func() any { return &sqsmcp.Request{} },
		"reply_":   func() any { return &sqsmcp.Reply{} },
	})
}

func TestParseErrors(t *testing.T) {
	cases := []struct{ name, body, id, err string }{
		{"not json", "{not json", "", "body is not JSON"},
		{"empty", "", "", "body is not JSON"},
		{"array", "[1]", "", "no requestId"},
		{"no requestId", `{"op":"list_tools"}`, "", "no requestId"},
		{"empty requestId", `{"requestId":""}`, "", "no requestId"},
		{"requestId not a string", `{"requestId":3}`, "", "no requestId"},
		{"bad op", `{"requestId":"r-3","op":"drop_tables","deadline":1}`, "r-3", "bad op: drop_tables"},
		{"missing op", `{"requestId":"r-3","deadline":1}`, "r-3", "bad op: undefined"},
		{"bad deadline", `{"requestId":"r","op":"list_tools","deadline":"1"}`, "r", "bad deadline"},
		{"null deadline", `{"requestId":"r","op":"list_tools","deadline":null}`, "r", "bad deadline"},
		{"no deadline", `{"requestId":"r","op":"list_tools"}`, "r", "bad deadline"},
		{"call without tool", `{"requestId":"r","op":"call_tool","deadline":1}`, "r", "call_tool needs a tool"},
		{"call with empty tool", `{"requestId":"r","op":"call_tool","tool":"","deadline":1}`, "r", "call_tool needs a tool"},
		{"args array", `{"requestId":"r","op":"list_tools","deadline":1,"args":[]}`, "r", "args must be an object"},
		{"args null", `{"requestId":"r","op":"list_tools","deadline":1,"args":null}`, "r", "args must be an object"},
		{"bad traceId", `{"requestId":"r","op":"list_tools","deadline":1,"traceId":5}`, "r", "bad traceId"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, id, err := sqsmcp.Parse(c.body)
			if err == nil || err.Error() != c.err || id != c.id {
				t.Fatalf("got id=%q err=%v, want id=%q err=%q", id, err, c.id, c.err)
			}
		})
	}
}

func TestParseOK(t *testing.T) {
	req, id, err := sqsmcp.Parse(`{"requestId":"r-1","op":"call_tool","tool":"k8s_list_pods","args":{"namespace":"x"},"deadline":1760000030000,"traceId":"t"}`)
	if err != nil || id != "r-1" || req.Tool != "k8s_list_pods" || req.Args["namespace"] != "x" || req.Deadline != 1760000030000 || req.TraceID != "t" {
		t.Fatalf("got %+v %q %v", req, id, err)
	}
}
