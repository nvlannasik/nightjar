// Package cases embeds the recorded production replay cases, shared byte for byte with the
// TypeScript agent (devops-ai-agent/replay/cases): one directory per case, trace.json + expect.json.
package cases

import "embed"

// FS holds <case>/trace.json and <case>/expect.json; pass it to replay.ReadCase.
//
//go:embed */*.json
var FS embed.FS
