package mcpserver

import (
	"encoding/json"
	"reflect"
	"testing"
)

const blob = "eyJhIjoiMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAiLCJ0IjoiZmFrZSJ9"

func decode(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// Every case of devops-mcp-server/src/utils/redact/index.test.ts, as rows.
func TestRedactPortedCases(t *testing.T) {
	masked, hits := Redact(decode(t, `{"containers":[{"args":["tunnel","run","--token","`+blob+`"],
	  "command":["app","--password=hunter2hunter2"],
	  "env":[{"name":"DB_PASSWORD","value":"s3cr3t-value"},{"name":"GITHUB_TOKEN","value":"ghp_000000000000000000"},
	    {"name":"DATABASE_URL","value":"postgres://app:pa55word@db:5432/app"},{"name":"LOG_LEVEL","value":"debug"}]}],
	  "clientSecret":"abcdef123456",
	  "logs":"level=info msg=\"auth ok\" token=abcdef123456 Authorization: Bearer abcDEF123456ghiJKL789"}`))
	want := decode(t, `{"containers":[{"args":["tunnel","run","--token","[REDACTED]"],
	  "command":["app","--password=[REDACTED]"],
	  "env":[{"name":"DB_PASSWORD","value":"[REDACTED]"},{"name":"GITHUB_TOKEN","value":"[REDACTED]"},
	    {"name":"DATABASE_URL","value":"postgres://app:[REDACTED]@db:5432/app"},{"name":"LOG_LEVEL","value":"debug"}]}],
	  "clientSecret":"[REDACTED]",
	  "logs":"level=info msg=\"auth ok\" token=[REDACTED] Authorization: Bearer [REDACTED]"}`)
	if !reflect.DeepEqual(masked, want) || hits == 0 {
		t.Errorf("hits=%d\n got %v\nwant %v", hits, masked, want)
	}

	// references to secrets are kept
	in := decode(t, `{"volumes":[{"name":"tls","secret":{"secretName":"workload-tls"}}],
	  "env":[{"name":"API_TOKEN","valueFrom":{"secretKeyRef":{"name":"api","key":"token"}}}],
	  "imagePullSecrets":[{"name":"regcred"}],"usage":{"inputTokens":1200,"tokens":"1200"},
	  "message":"token expired; see --help for flags"}`)
	if got, hits := Redact(in); !reflect.DeepEqual(got, in) || hits != 0 {
		t.Errorf("references changed: hits=%d %v", hits, got)
	}
	// Date case: Go has no Date; a time.Time is marshalled to a string before redaction.
}

func TestRedactStringPatterns(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"jwt", "x eyJhbGciOiJI.eyJzdWIiOiIx.SflKxwRJSMeKKF2QT4 y", "x [REDACTED] y"},
		{"bearer keeps keyword case", "bearer abcdefghij12345", "bearer [REDACTED]"},
		{"aws key id", "id AKIAABCDEFGHIJKLMNOP.", "id [REDACTED]."},
		{"url password", "redis://u:hunter22pw@h:6379", "redis://u:[REDACTED]@h:6379"},
		{"flag short value kept", "--token abc", "--token abc"},
		{"flag value is a flag kept", "--token --other", "--token --other"},
		{"flag equals", "--client-secret=abcdefgh", "--client-secret=[REDACTED]"},
		{"numeric value kept", "password=1234567", "password=1234567"},
		{"bracket value kept", "token=[x-hidden]", "token=[x-hidden]"},
		{"json style", `{"api_key": "abcdef1234"}`, `{"api_key": "[REDACTED]"}`},
		{"nbsp after Bearer", "Authorization: Bearer\u00a0abcDEF123456ghiJKL789", "Authorization: Bearer [REDACTED]"},
		{"nbsp before flag value", "run --token\u00a0abcdefghij", "run --token\u00a0[REDACTED]"},
		{"ideographic space before flag value", "run --token\u3000abcdefghij", "run --token\u3000[REDACTED]"},
		{"vertical tab before flag value", "x --token\vabcdefghij", "x --token\v[REDACTED]"},
		{"nbsp ends a value", "password=abcdef\u00a0rest", "password=[REDACTED]\u00a0rest"},
		{"nbsp is not part of a URL password", "redis://u:pw\u00a0xxxxxx@h", "redis://u:pw\u00a0xxxxxx@h"},
		{"promql untouched", "rate(x[5m]) > 0 && y < 1", "rate(x[5m]) > 0 && y < 1"},
	} {
		if got := RedactString(c.in); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

func TestRedactJSONKeepsKeyOrderAndNumbers(t *testing.T) {
	in := `{"zeta":1.50,"alpha":{"password":"hunter2hunter2","b":1,"a":2},"mid":["x < y & z"]}`
	out, hits, err := redactJSON([]byte(in))
	want := `{"zeta":1.50,"alpha":{"password":"[REDACTED]","b":1,"a":2},"mid":["x < y & z"]}`
	if err != nil || hits != 1 || string(out) != want {
		t.Errorf("hits=%d err=%v\n got %s\nwant %s", hits, err, out, want)
	}
	same, hits, _ := redactJSON([]byte(`{"b":1,"a":"ok"}`))
	if hits != 0 || string(same) != `{"b":1,"a":"ok"}` {
		t.Errorf("clean input must come back untouched: %s", same)
	}
}

func TestRedactTypedGoValues(t *testing.T) {
	out, hits := Redact(map[string]any{"args": []string{"--token", "abcdefgh"}, "env": map[string]string{"DB_PASSWORD": "hunter2hunter2"}})
	b, _ := json.Marshal(out)
	want := `{"args":["--token","[REDACTED]"],"env":{"DB_PASSWORD":"[REDACTED]"}}`
	if hits < 2 || string(b) != want {
		t.Errorf("hits=%d %s", hits, b)
	}
}
