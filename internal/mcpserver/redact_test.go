package mcpserver

import (
	"encoding/json"
	"github.com/nvlannasik/nightjar/pkg/response"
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
	masked, hits := Redact(decode(t, portedDoc))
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
	in := decode(t, refsDoc)
	if got, hits := Redact(in); !reflect.DeepEqual(got, in) || hits != 0 {
		t.Errorf("references changed: hits=%d %v", hits, got)
	}
	// Date case: Go has no Date; a time.Time is marshalled to a string before redaction.
}

func TestRedactStringPatterns(t *testing.T) {
	for _, c := range redactStringRows {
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

// BenchmarkRedactJSONClean is the common case: a 1.7 MB result with nothing to redact.
func BenchmarkRedactJSONClean(b *testing.B) {
	raw, err := Normalize(matrix1_7MB())
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	for b.Loop() {
		if _, hits, err := redactJSON(raw); err != nil || hits != 0 {
			b.Fatal(hits, err)
		}
	}
}

var redactStringRows = []struct{ name, in, want string }{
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
}

var portedDoc = `{"containers":[{"args":["tunnel","run","--token","` + blob + `"],
	  "command":["app","--password=hunter2hunter2"],
	  "env":[{"name":"DB_PASSWORD","value":"s3cr3t-value"},{"name":"GITHUB_TOKEN","value":"ghp_000000000000000000"},
	    {"name":"DATABASE_URL","value":"postgres://app:pa55word@db:5432/app"},{"name":"LOG_LEVEL","value":"debug"}]}],
	  "clientSecret":"abcdef123456",
	  "logs":"level=info msg=\"auth ok\" token=abcdef123456 Authorization: Bearer abcDEF123456ghiJKL789"}`

const refsDoc = `{"volumes":[{"name":"tls","secret":{"secretName":"workload-tls"}}],
	  "env":[{"name":"API_TOKEN","valueFrom":{"secretKeyRef":{"name":"api","key":"token"}}}],
	  "imagePullSecrets":[{"name":"regcred"}],"usage":{"inputTokens":1200,"tokens":"1200"},
	  "message":"token expired; see --help for flags"}`

// The pre-check may only skip what the full walk would leave alone: every input the redact tests
// use, wrapped as a JSON result, plus each key rule, must never be skipped when the walk masks it.
func TestMayHoldSecretNeverSkipsWhatRedactionChanges(t *testing.T) {
	inputs := []string{portedDoc, refsDoc,
		`{"zeta":1.50,"alpha":{"password":"hunter2hunter2","b":1,"a":2},"mid":["x < y & z"]}`,
		`{"args":["--token","abcdefgh"],"env":{"DB_PASSWORD":"hunter2hunter2"}}`,
		`{"Output":"Authorization: Bearer abcDEF123456ghiJKL789"}`}
	for _, k := range []string{"password", "passwd", "pwd", "secret", "token", "api_key", "apikey", "api-key",
		"access_key", "accesskey", "access-key", "private_key", "privatekey", "private-key", "DB_PASSWORD", "clientSecret",
		"aws_secret_access_key", "to\u212aen", "\u017fecret"} { // the last two fold onto k and s under (?i)
		inputs = append(inputs, `{"`+k+`":"abcdefgh1234"}`, `{"env":[{"name":"`+k+`","value":"abcdefgh1234"}]}`)
	}
	for _, r := range redactStringRows {
		b, _ := response.Marshal(map[string]string{"text": r.in})
		inputs = append(inputs, string(b))
	}
	masking := 0
	for _, in := range inputs {
		tree, err := decodeOrdered([]byte(in)) // the full walk, never the pre-check
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		r := &redactor{}
		r.walk(tree)
		if r.hits > 0 {
			masking++
			if !mayHoldSecret([]byte(in)) {
				t.Errorf("pre-check skips an input the walk masks: %s", in)
			}
		}
	}
	if masking < 20 {
		t.Errorf("only %d inputs mask anything; the test lost its teeth", masking)
	}
	for _, clean := range []string{`{"a":[1,2],"b":"ok"}`, `{"status":"success","data":{"result":[]}}`} {
		if mayHoldSecret([]byte(clean)) {
			t.Errorf("clean input flagged: %s", clean)
		}
	}
}

// An env entry is judged by its name and its value: a name that only mentions a secret word is hidden, unless the
// value is a plain number or the name points at a file.
func TestEnvEntriesAreJudgedByNameAndValue(t *testing.T) {
	out, _ := Redact([]any{
		map[string]any{"name": "DB_PASSWORD_OLD", "value": "hunter2hunter2"},
		map[string]any{"name": "MAX_TOKENS", "value": "4096"},
		map[string]any{"name": "PASSWORD_FILE", "value": "/run/secrets/pw-file"},
	})
	b, _ := json.Marshal(out)
	if want := `[{"name":"DB_PASSWORD_OLD","value":"[REDACTED]"},{"name":"MAX_TOKENS","value":"4096"},{"name":"PASSWORD_FILE","value":"/run/secrets/pw-file"}]`; string(b) != want {
		t.Errorf("%s", b)
	}
}

// A flag in an array: its value is judged by redact.SecretValue, bare (the next element) or as --flag=value; an array
// that is no argument list (a log line, a list of names) is left alone.
func TestFlagsInArraysAreJudgedByRedactSecretValue(t *testing.T) {
	for in, want := range map[string]string{
		`["--requirepass","abcdefgh"]`:                             `["--requirepass","[REDACTED]"]`,
		`["--webhook-url","https://hooks.example/x"]`:              `["--webhook-url","[REDACTED]"]`,
		`["--webhook-url=https://hooks.example/x"]`:                `["--webhook-url=[REDACTED]"]`,
		`["--api-keys=fake-one,fake-two"]`:                         `["--api-keys=[REDACTED]"]`,
		`["--max-tokens","4096","--port","6379"]`:                  `["--max-tokens","4096","--port","6379"]`,
		`["--token-file","/var/run/token"]`:                        `["--token-file","/var/run/token"]`,
		`["--password","--port=6379"]`:                             `["--password","--port=6379"]`,
		`["-password","abcdefgh","-x","--long-name","abcdefgh"]`:   `["-password","[REDACTED]","-x","--long-name","abcdefgh"]`,
		`["- connection to the token service refused","abcdefgh"]`: `["- connection to the token service refused","abcdefgh"]`,
		`["-","abcdefgh"]`:                                         `["-","abcdefgh"]`,
		`["connection refused","token expired"]`:                   `["connection refused","token expired"]`,
		`["redis-server --requirepass abcdefgh --port"]`:           `["redis-server --requirepass [REDACTED] --port"]`,
	} {
		var v any
		if err := json.Unmarshal([]byte(in), &v); err != nil {
			t.Fatal(err)
		}
		out, _ := Redact(v)
		if b, _ := json.Marshal(out); string(b) != want {
			t.Errorf("%s\n got %s\nwant %s", in, b, want)
		}
	}
}
