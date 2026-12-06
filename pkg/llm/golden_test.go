package llm

import (
	"encoding/json"
	"os"
	"testing"
)

// ts_expected.json is the output of the TypeScript functions (worker src/llm.ts, anthropic.ts)
// run on the same fixtures by a throwaway tsx script; never edited by hand.
type goldenSeen struct {
	Path string          `json:"path"`
	Auth *string         `json:"auth"`
	XKey *string         `json:"xkey"`
	Ver  *string         `json:"ver"`
	Body json.RawMessage `json:"body"`
}

type goldenReq struct {
	Name         string            `json:"name"`
	Env          map[string]string `json:"env"`
	MaxTokens    int               `json:"maxTokens"`
	System       string            `json:"system"`
	Messages     []Message         `json:"messages"`
	Tools        []ToolDefinition  `json:"tools"`
	Seen         goldenSeen        `json:"seen"`
	ExpectedJSON string            `json:"expectedJSON"`
}

type golden struct {
	ToOpenAI []struct {
		Name     string          `json:"name"`
		Messages []Message       `json:"messages"`
		Expected json.RawMessage `json:"expected"`
	} `json:"toOpenAI"`
	AnthropicContent []struct {
		Name     string          `json:"name"`
		Content  Content         `json:"content"`
		Expected json.RawMessage `json:"expected"`
	} `json:"anthropicContent"`
	AnthropicResponse []struct {
		Name         string          `json:"name"`
		Data         json.RawMessage `json:"data"`
		ExpectedJSON string          `json:"expectedJSON"`
	} `json:"anthropicResponse"`
	Endpoint []struct {
		In  string `json:"in"`
		Out string `json:"out"`
	} `json:"endpoint"`
	OpenAIRequest  []goldenReq `json:"openaiRequest"`
	OpenAIResponse []struct {
		Name         string          `json:"name"`
		Reply        json.RawMessage `json:"reply"`
		ExpectedJSON string          `json:"expectedJSON"`
	} `json:"openaiResponse"`
	AnthropicRequest []goldenReq `json:"anthropicRequest"`
}

func loadGolden(t *testing.T) golden {
	t.Helper()
	raw, err := os.ReadFile("testdata/ts_expected.json")
	if err != nil {
		t.Fatal(err)
	}
	var g golden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

// sameJSON compares two JSON documents as values (key order is irrelevant to LLM servers).
func sameJSON(t *testing.T, got, want []byte) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("got is not JSON: %v\n%s", err, got)
	}
	if err := json.Unmarshal(want, &w); err != nil {
		t.Fatal(err)
	}
	gb, _ := json.Marshal(g)
	wb, _ := json.Marshal(w)
	if string(gb) != string(wb) {
		t.Errorf("JSON differs\n got: %s\nwant: %s", gb, wb)
	}
}
