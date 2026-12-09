// Package prompts embeds the shipped system prompt and skill playbooks, shared byte for byte with
// the TypeScript agent (devops-ai-agent/prompts).
package prompts

import (
	"embed"
	"io/fs"
)

// FS holds system.md and skills/*.md.
//
//go:embed system.md skills/*.md
var FS embed.FS

// System is system.md exactly as shipped (untrimmed).
func System() string {
	b, err := FS.ReadFile("system.md")
	if err != nil {
		panic(err) // embedded at compile time
	}
	return string(b)
}

// Skills is the playbook directory, rooted so skills.Load reads its *.md directly.
func Skills() fs.FS {
	sub, err := fs.Sub(FS, "skills")
	if err != nil {
		panic(err)
	}
	return sub
}
