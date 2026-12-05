// Package tools holds the tool-result shapes the agent parses by name. Renaming a field on one
// side breaks the agent silently, so each is pinned by a golden captured from the MCP server.
package tools

// Verdicts of an empty Loki answer.
const (
	VerdictPipelineSilent  = "pipeline_silent"
	VerdictNamespaceSilent = "namespace_silent"
	VerdictNoMatch         = "no_match"
)

// FlagOOMKilled marks a container the kernel killed at its limit. The agent's oomShrinkRefusal
// reads it from recommendations[].flags.
const FlagOOMKilled = "oom_killed"

// FindByNameHint ends every k8s_find_by_name match. The agent's injection detector exempts this
// exact sentence; reword it on one side only and the agent flags our own hint.
const FindByNameHint = " This lookup says what the name IS, not whether it is unused: to judge a cleanup, run k8s_find_unused_resources — only an object it lists under orphanKeys can be offered for deletion."

// LokiEmpty is an empty loki_query answer. NoLogLines is a contract with the agent's
// returnedLogLines(): it keys on `"noLogLines":true`. Streams must encode as [] (never null).
type LokiEmpty struct {
	Streams            []struct{} `json:"streams"`
	NoLogLines         bool       `json:"noLogLines"`
	NamespacesWithLogs int        `json:"namespacesWithLogs"`
	Verdict            string     `json:"verdict"`
	Note               string     `json:"note"`
}

// NewLokiEmpty builds an empty answer with the non-null Streams the agent expects.
func NewLokiEmpty(verdict string, namespacesWithLogs int, note string) LokiEmpty {
	return LokiEmpty{Streams: []struct{}{}, NoLogLines: true, NamespacesWithLogs: namespacesWithLogs, Verdict: verdict, Note: note}
}
