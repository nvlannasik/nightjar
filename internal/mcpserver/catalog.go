package mcpserver

import (
	"bytes"
	"context"
	_ "embed" // catalog.json
	"encoding/json"
	"fmt"
	"sync"
)

// catalog.json was captured from the TypeScript server: every tool's name, description, raw
// inputSchema and the schema the MCP SDK advertises, in TypeScript order.
//
//go:embed catalog.json
var catalogJSON []byte

type catalogEntry struct {
	Name             string          `json:"name"`
	Write            bool            `json:"write"`
	Description      string          `json:"description"`
	InputSchema      json.RawMessage `json:"inputSchema"`
	AdvertisedSchema json.RawMessage `json:"advertisedSchema"`
}

var (
	catalogOnce  sync.Once
	catalogList  []catalogEntry
	catalogIndex map[string]int
)

func loadCatalog() {
	catalogOnce.Do(func() {
		if err := json.Unmarshal(catalogJSON, &catalogList); err != nil {
			panic("mcpserver: bad catalog.json: " + err.Error())
		}
		catalogIndex = make(map[string]int, len(catalogList))
		for i := range catalogList {
			catalogIndex[catalogList[i].Name] = i
			catalogList[i].InputSchema = compact(catalogList[i].InputSchema)
			catalogList[i].AdvertisedSchema = compact(catalogList[i].AdvertisedSchema)
		}
	})
}

// compact strips whitespace but keeps key order and escapes byte for byte.
func compact(raw json.RawMessage) json.RawMessage {
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		panic("mcpserver: bad schema in catalog.json: " + err.Error())
	}
	return b.Bytes()
}

// CatalogNames lists every tool name in TypeScript order.
func CatalogNames() []string {
	loadCatalog()
	out := make([]string, len(catalogList))
	for i, e := range catalogList {
		out[i] = e.Name
	}
	return out
}

// Def builds a Tool from its catalog entry. An unknown name is a programming error.
func Def(name string, h func(ctx context.Context, a Args) (any, error)) Tool {
	loadCatalog()
	i, ok := catalogIndex[name]
	if !ok {
		panic(fmt.Sprintf("mcpserver: tool %q is not in catalog.json", name))
	}
	e := catalogList[i]
	return Tool{Name: e.Name, Description: e.Description, InputSchema: e.InputSchema,
		AdvertisedSchema: e.AdvertisedSchema, Write: e.Write, Handle: h}
}
