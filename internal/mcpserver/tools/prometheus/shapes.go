package prometheus

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

type targetOut struct {
	Job        json.RawMessage `json:"job,omitempty"`
	Instance   json.RawMessage `json:"instance,omitempty"`
	Health     json.RawMessage `json:"health,omitempty"`
	LastError  json.RawMessage `json:"lastError"`
	LastScrape json.RawMessage `json:"lastScrape,omitempty"`
}

type targetsOut struct {
	ActiveTargets  *[]targetOut `json:"activeTargets,omitempty"`
	DroppedTargets int          `json:"droppedTargets"`
}

func (c *Client) getTargets(ctx context.Context, a mcpserver.Args) (any, error) {
	const label = "Failed to get Prometheus targets"
	state := a.Str("state")
	if state == "" {
		state = "active"
	}
	body, err := c.Get(ctx, "/api/v1/targets", url.Values{"state": {state}})
	if err != nil {
		return nil, mcpserver.WithUpstream(service, label, err)
	}
	data, err := Data(body)
	if err != nil {
		return nil, mcpserver.WithUpstream(service, label, err)
	}
	var d struct {
		Active *[]struct {
			Labels                        struct{ Job, Instance json.RawMessage }
			Health, LastError, LastScrape json.RawMessage
		} `json:"activeTargets"`
		Dropped []json.RawMessage `json:"droppedTargets"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, mcpserver.WithUpstream(service, label, err)
	}
	out := targetsOut{DroppedTargets: len(d.Dropped)}
	if d.Active != nil {
		list := make([]targetOut, 0, len(*d.Active))
		for _, t := range *d.Active {
			o := targetOut{Job: t.Labels.Job, Instance: t.Labels.Instance, Health: t.Health, LastError: t.LastError, LastScrape: t.LastScrape}
			if falsy(t.LastError) {
				o.LastError = json.RawMessage("null")
			}
			list = append(list, o)
		}
		out.ActiveTargets = &list
	}
	return out, nil
}

type ruleOut struct {
	Type     json.RawMessage `json:"type,omitempty"`
	Name     json.RawMessage `json:"name,omitempty"`
	Query    json.RawMessage `json:"query,omitempty"`
	Duration json.RawMessage `json:"duration,omitempty"`
	Severity json.RawMessage `json:"severity,omitempty"`
	State    json.RawMessage `json:"state,omitempty"`
	Health   json.RawMessage `json:"health,omitempty"`
}

type groupOut struct {
	Name  json.RawMessage `json:"name,omitempty"`
	File  json.RawMessage `json:"file,omitempty"`
	Rules []ruleOut       `json:"rules"`
}

func (c *Client) getRules(ctx context.Context, _ mcpserver.Args) (any, error) {
	const label = "Failed to get Prometheus rules"
	body, err := c.Get(ctx, "/api/v1/rules", nil)
	if err != nil {
		return nil, mcpserver.WithUpstream(service, label, err)
	}
	data, err := Data(body)
	if err != nil {
		return nil, mcpserver.WithUpstream(service, label, err)
	}
	var d struct {
		Groups []struct {
			Name, File json.RawMessage
			Rules      []struct {
				Labels                                     struct{ Severity json.RawMessage }
				Type, Name, Query, Duration, State, Health json.RawMessage
			}
		}
	}
	if err := json.Unmarshal(data, &d); err != nil || d.Groups == nil {
		return nil, mcpserver.WithUpstream(service, label, errors.New("unexpected response: no rule groups"))
	}
	out := make([]groupOut, 0, len(d.Groups))
	for _, g := range d.Groups {
		rules := make([]ruleOut, 0, len(g.Rules))
		for _, r := range g.Rules {
			rules = append(rules, ruleOut{r.Type, r.Name, r.Query, r.Duration, r.Labels.Severity, r.State, r.Health})
		}
		out = append(out, groupOut{Name: g.Name, File: g.File, Rules: rules})
	}
	return out, nil
}
