package slackapp

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/guards"
	"github.com/nvlannasik/nightjar/internal/agent/intake"
	"github.com/nvlannasik/nightjar/internal/agent/onboarding"
	"github.com/nvlannasik/nightjar/internal/agent/slack/blocks"
)

const defaultModelWait = 20 * time.Second

// tour is what a namespace tour adds to a mention: the cluster model prefetched before the
// investigation (so the reply can cite the flow and the flow tables come from the same model), and
// the scope line.
type tour struct {
	isTour bool
	ns     string
	model  *onboarding.ClusterModel
	text   string
}

func (a *App) tourThread(thread string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.tourSeen[thread]
}

func (a *App) markTourThread(thread string) {
	a.mu.Lock()
	a.tourSeen[thread] = true
	a.mu.Unlock()
}

// tourContext is a namespace tour's prefetch. Best-effort: no namespace named, or a failed build, is
// today's tour. A non-tour mention never pays for it. Bounded: a cold build waits on `locate` over
// SQS, so a down worker would hold every tour reply that long; past the bound the tour goes on
// without the model, and the build keeps running and fills the cache for the next tour.
// cl is the thread's cluster ("" in single-cluster mode).
func (a *App) tourContext(ctx context.Context, thread, text, cl string) tour {
	if a.Tours == nil {
		return tour{}
	}
	asked := guards.WantsTour(text)
	// "how about the devops-tools namespace?" carries no tour vocabulary; after a tour it is one.
	followUp := !asked && a.tourThread(thread) && !guards.WantsInvestigation(text)
	if !asked && !followUp {
		return tour{}
	}
	ns := ""
	if a.Tours.Namespace != nil {
		ns = a.Tours.Namespace(ctx, text)
	}
	if followUp && ns == "" {
		return tour{}
	}
	a.markTourThread(thread)
	if ns == "" {
		return tour{isTour: true}
	}
	var model *onboarding.ClusterModel
	if a.Tours.Model != nil {
		wait := a.Tours.ModelWait
		if wait <= 0 {
			wait = defaultModelWait
		}
		model = a.modelWithin(ctx, wait, cl, ns)
	}
	if model == nil {
		slog.InfoContext(ctx, "[onboarding] tour went on without the cluster model (not ready in time or failed)", "namespace", ns)
	}
	// Live 2026-10-17: the namespace was known, yet the model called the cluster-wide overview and the
	// tour posted 21 namespaces. Said once, outside the data frame, model or no model.
	scope := "[TOUR SCOPE] The user asked about namespace `" + ns + "`: call `k8s_cluster_inventory` with namespace `" + ns + "`, not the cluster-wide overview."
	t := tour{isTour: true, ns: ns, model: model, text: scope}
	if model != nil {
		t.text = onboarding.RenderModelText(model, ns) + "\n" + scope
	}
	return t
}

// postTourTables posts the tour's inventory as tables, from the thread's latest k8s_cluster_inventory
// result. Refused blocks go again as the same facts in plain mrkdwn (a table must never cost the
// facts). No inventory in the thread posts nothing. It returns the inventory it posted, "" when none
// reached Slack: the caller then keeps the model's reply whole, the only copy of the facts.
func (a *App) postTourTables(ctx context.Context, channel, thread string) string {
	if a.Tours == nil || a.Tours.LastInventory == nil {
		return ""
	}
	raw := a.Tours.LastInventory(ctx, thread)
	t, ok := blocks.TourBlocks(raw)
	if !ok {
		return ""
	}
	if !intake.PostBlocksOrText(ctx, a.Poster, channel, thread, t.Text, t.Blocks) {
		return ""
	}
	return raw
}

// postFlowTables is the cluster model's flow and where-to-change, one message each; a refused table
// re-posts as text.
func (a *App) postFlowTables(ctx context.Context, channel, thread string, m *onboarding.ClusterModel, ns string) {
	var slim blocks.ClusterModel
	raw, err := json.Marshal(m)
	if err == nil {
		err = json.Unmarshal(raw, &slim)
	}
	if err != nil {
		slog.WarnContext(ctx, "[slack] flow tables skipped: the model does not convert", "thread", thread, "err", err)
		return
	}
	for _, msg := range blocks.FlowMessages(slim, ns) {
		intake.PostBlocksOrText(ctx, a.Poster, channel, thread, msg.Text, msg.Blocks)
	}
}

// modelWithin is Tours.Model, abandoned (not cancelled: the build keeps filling the cache) at the bound,
// even when the build ignores its ctx.
func (a *App) modelWithin(ctx context.Context, wait time.Duration, cl, ns string) *onboarding.ClusterModel {
	mctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	ch := make(chan *onboarding.ClusterModel, 1)
	go func() { ch <- a.Tours.Model(mctx, cl, ns) }()
	select {
	case m := <-ch:
		return m
	case <-mctx.Done():
		return nil
	}
}
