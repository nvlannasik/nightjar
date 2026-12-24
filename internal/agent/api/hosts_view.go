package api

import (
	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/hosts"
	"github.com/nvlannasik/nightjar/internal/agent/vm"
)

// The hosts model as the contract writes it: snake_case, no null where a list is.

func tone(t hosts.Tone) gen.Tone { return gen.Tone(t) }

func groups(gs []hosts.Group) []gen.HostGroup {
	out := make([]gen.HostGroup, 0, len(gs))
	for _, g := range gs {
		out = append(out, group(g))
	}
	return out
}

func group(g hosts.Group) gen.HostGroup {
	h := make([]gen.HostHolder, 0, len(g.Holders))
	for _, x := range g.Holders {
		h = append(h, gen.HostHolder{Label: x.Label, Node: x.Node})
	}
	return gen.HostGroup{Name: g.Name, Reachable: g.Reachable, Note: g.Note, Holders: h, Cards: cards(g.Cards)}
}

func cards(cs []hosts.Card) []gen.HostCard {
	out := make([]gen.HostCard, 0, len(cs))
	for _, c := range cs {
		out = append(out, card(c))
	}
	return out
}

func card(c hosts.Card) gen.HostCard {
	out := gen.HostCard{Id: c.ID, Name: c.Name, Cluster: c.Cluster, Roles: c.Roles, ControlPlane: c.ControlPlane, Holds: c.Holds,
		Flags: make([]gen.HostFlag, 0, len(c.Flags)), Lowest7d: c.Lowest7d}
	for _, f := range c.Flags {
		out.Flags = append(out.Flags, gen.HostFlag{Text: f.Text, Tone: tone(f.Tone)})
	}
	if k := c.K8s; k != nil {
		out.K8s = &gen.HostK8s{Ready: k.Ready, Pressure: k.Pressure, Cordoned: k.Cordoned, Taints: k.Taints}
	}
	if p := c.Pods; p != nil {
		out.Pods = &gen.HostPods{Count: p.Count, WorkingSetMi: p.WorkingSetMi, AllocatableMi: p.AllocatableMi, HeadroomMi: p.HeadroomMi, Tone: tone(p.Tone)}
	}
	if a := c.Agent; a != nil {
		out.Agent = &gen.HostAgent{Version: a.Version, LastSeenSeconds: a.LastSeenSeconds, Units: a.Units}
	}
	if m := c.Host; m != nil {
		out.Host = machine(m)
	}
	if b := c.Budget; b != nil {
		parts := make([]gen.BudgetPart, 0, len(b.Parts))
		for _, p := range b.Parts {
			parts = append(parts, gen.BudgetPart{Key: p.Key, Label: p.Label, Mi: p.Mi})
		}
		out.Budget = &gen.HostBudget{Parts: parts, TotalMi: b.TotalMi, AllocatableMi: b.AllocatableMi}
	}
	if c.LastAction != nil {
		a := action(*c.LastAction)
		out.LastAction = &a
	}
	return out
}

func machine(m *hosts.Machine) *gen.HostMachine {
	out := &gen.HostMachine{AgeSeconds: m.AgeSeconds, Stale: m.Stale, TotalMi: m.TotalMi, AvailableMi: m.AvailableMi, AnonMi: m.AnonMi, CacheMi: m.CacheMi,
		Swap: m.Swap, AllPodsMi: m.AllPodsMi, Load: m.Load, UptimeHours: m.UptimeHours,
		Services: make([]gen.HostService, 0, len(m.Services)), Processes: make([]gen.HostProcess, 0, len(m.Processes))}
	if d := m.Disk; d != nil {
		out.Disk = &gen.HostDisk{TotalGi: d.TotalGi, AvailableGi: d.AvailableGi, UsedPct: d.UsedPct, Tone: tone(d.Tone)}
	}
	for _, s := range m.Services {
		out.Services = append(out.Services, gen.HostService{Unit: s.Unit, Mi: s.Mi})
	}
	for _, p := range m.Processes {
		out.Processes = append(out.Processes, gen.HostProcess{Name: p.Name, Pid: p.PID, Mi: p.Mi, Where: p.Where})
	}
	return out
}

func actions(as []vm.VMActionRow) []gen.HostAction {
	out := make([]gen.HostAction, 0, len(as))
	for _, a := range as {
		out = append(out, action(a))
	}
	return out
}

func action(a vm.VMActionRow) gen.HostAction {
	return gen.HostAction{Id: a.ID, Host: a.Host, Unit: a.Unit, Action: a.Action, Status: a.Status, CreatedAt: a.CreatedAt, FinishedAt: a.FinishedAt, ExitCode: a.ExitCode}
}

func history(h hosts.History) gen.HostHistory {
	out := gen.HostHistory{Lowest: make([]gen.LowestBucket, 0, len(h.Lowest)), Moved: make([]gen.MovedRow, 0, len(h.Moved)), Gaps: h.Gaps}
	for _, b := range h.Lowest {
		out.Lowest = append(out.Lowest, gen.LowestBucket{At: b.At, Mi: b.Mi})
	}
	for _, m := range h.Moved {
		out.Moved = append(out.Moved, gen.MovedRow{Name: m.Name, Start: m.Start, End: m.End, Change: m.Change})
	}
	if d := h.RootDisk; d != nil {
		out.RootDisk = &gen.RootDisk{UsedPercent: d.UsedPercent, ChangePerDay: d.ChangePerDay, DaysToFull: d.DaysToFull, Forecast: d.Forecast}
	}
	return out
}
