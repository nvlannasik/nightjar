// Package mcpserver is the tool registry, argument validation and invocation shared by every
// transport (HTTP, stdio, SQS).
package mcpserver

import (
	"context"
	"encoding/json"
)

// Tool is one MCP tool. Build it with Def so name, description and schemas come from the catalog.
type Tool struct {
	Name, Description string
	// InputSchema is the raw tool.inputSchema (what the SQS bridge lists and ValidateArgs checks).
	InputSchema json.RawMessage
	// AdvertisedSchema is what the MCP SDK sends over HTTP/stdio tools/list.
	AdvertisedSchema json.RawMessage
	Write            bool
	Handle           func(ctx context.Context, a Args) (any, error)
}

// Registry holds the tools a transport serves.
type Registry struct {
	tools []Tool
	write map[string]bool
}

// NewRegistry keeps declaration order and drops write tools unless writeEnabled: the agent caches
// tools/list at startup, and a listed-but-refusing tool makes the model loop on it.
func NewRegistry(writeEnabled bool, tools ...Tool) *Registry {
	r := &Registry{write: map[string]bool{}}
	for _, t := range tools {
		if t.Write {
			r.write[t.Name] = true
			if !writeEnabled {
				continue
			}
		}
		r.tools = append(r.tools, t)
	}
	return r
}

// List returns the enabled tools in declaration order.
func (r *Registry) List() []Tool { return append([]Tool(nil), r.tools...) }

// Find returns an enabled tool by name.
func (r *Registry) Find(name string) (Tool, bool) {
	for _, t := range r.tools {
		if t.Name == name {
			return t, true
		}
	}
	return Tool{}, false
}

// WriteNames is the set of write tool names, enabled or not (the SQS bridge deletes a write
// tool's message before running it).
func (r *Registry) WriteNames() map[string]bool {
	out := make(map[string]bool, len(r.write))
	for k := range r.write {
		out[k] = true
	}
	return out
}
