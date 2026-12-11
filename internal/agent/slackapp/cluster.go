package slackapp

import (
	"context"
	"log/slog"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// applyMentionCluster is a mention's word on the cluster (spec 2026-11-02 §2): an unbound thread binds
// to the cluster the message names; a bound one keeps its cluster unless the message explicitly
// switches. switchedFrom is the cluster it switched away from, for the Slack line, "" otherwise.
func (a *App) applyMentionCluster(ctx context.Context, thread, text string) (switchedFrom, bound string) {
	if !a.Reg.Strict {
		return "", ""
	}
	bound = a.Inv.ThreadCluster(ctx, thread)
	named, isSwitch, ok := cluster.ParseMention(text, a.Reg.Names)
	if !ok || named == bound {
		return "", bound
	}
	if bound != "" && !isSwitch {
		return "", bound
	}
	if err := a.Mem.SetCluster(ctx, thread, named); err != nil {
		// Not bound: the thread would be answered about a cluster the next turn does not know. Ask instead.
		slog.WarnContext(ctx, "[cluster] could not bind the thread", "thread", thread, "cluster", named, "err", err)
		return "", bound
	}
	return bound, named
}

// askForCluster is the question a mention gets, instead of an LLM call, when its cluster is not
// settled: the thread is bound to none, or to one while text names another without switching. "" =
// proceed (the cluster is settled, or single-cluster mode). The prompt note alone lost to Scope of
// Work's decline line (live 2026-11-02), and a bound thread asked "how about dev cluster?" was
// answered about stg. Both turns go to memory, so the reply that names or switches the cluster
// picks up the original question.
//
// The question is returned whatever memory says: TS swallowed a failed memory write into "proceed",
// which would have answered about the wrong cluster; here a failed write costs the resumed question,
// never the guard.
func (a *App) askForCluster(ctx context.Context, thread, text, message string) string {
	if !a.Reg.Strict {
		return ""
	}
	bound := a.Inv.ThreadCluster(ctx, thread)
	named, _, ok := cluster.ParseMention(text, a.Reg.Names)
	id := cluster.SpeaksIndonesian(text)
	var ask string
	switch {
	case bound == "":
		ask = cluster.ReplyWhich(a.Reg.Names, id)
	case ok && named != bound:
		ask = cluster.ReplyOther(bound, named, id)
	default:
		return ""
	}
	for _, m := range []wire.Message{{Role: "user", Content: wire.Content{Text: message}}, {Role: "assistant", Content: wire.Content{Text: ask}}} {
		if err := a.Mem.Append(ctx, thread, m); err != nil {
			slog.WarnContext(ctx, "[cluster] could not remember the question", "thread", thread, "err", err)
			break
		}
	}
	if bound != "" {
		slog.InfoContext(ctx, "[cluster] bound to one, asked about another — told how to switch", "thread", thread, "bound", bound, "asked", named)
	} else {
		slog.InfoContext(ctx, "[cluster] no cluster bound — asked which", "thread", thread)
	}
	return ask
}

// applyMentionVm is a mention's VM (agent/vm): a registered VM named in the text binds the thread to
// it, a CLUSTER named in the text unbinds it (the cluster path takes over), and a message naming
// neither keeps whatever the thread had. nil = not a VM thread. Names match as whole words, like
// cluster names. An error reads as none, as TS's catch did.
func (a *App) applyMentionVm(ctx context.Context, thread, text string) *loop.VMTarget {
	if a.VMs == nil {
		return nil
	}
	if _, _, ok := cluster.ParseMention(text, a.Reg.Names); a.Reg.Strict && ok {
		if err := a.Mem.SetVm(ctx, thread, ""); err != nil {
			slog.WarnContext(ctx, "[vm] could not unbind the thread", "thread", thread, "err", err)
		}
		return nil
	}
	alive, err := a.VMs.Hosts(ctx)
	if err != nil {
		return nil
	}
	var named []loop.VMTarget
	for _, v := range alive {
		if hostNamed(text, v.Host) {
			named = append(named, v)
		}
	}
	if len(named) == 1 {
		if err := a.Mem.SetVm(ctx, thread, named[0].Host); err != nil {
			slog.WarnContext(ctx, "[vm] could not bind the thread", "thread", thread, "err", err)
		}
		return &named[0]
	}
	bound, _ := a.Mem.GetVm(ctx, thread)
	if bound == "" {
		return nil
	}
	vm, err := a.VMs.Registered(ctx, bound)
	if err != nil || vm == nil {
		return nil
	}
	return vm
}

// hostNamed is TS's /(?<![a-z0-9.-])HOST(?![a-z0-9.-])/i: the host as a whole word, where the word
// characters are letters, digits, dot and dash (so `vm1` is not in `vm10` or `my-vm1`).
func hostNamed(text, host string) bool {
	if host == "" {
		return false
	}
	t, h := jsstr.LowerASCII(text), jsstr.LowerASCII(host)
	for from := 0; ; {
		i := strings.Index(t[from:], h)
		if i < 0 {
			return false
		}
		i += from
		end := i + len(h)
		if (i == 0 || !hostChar(t[i-1])) && (end == len(t) || !hostChar(t[end])) {
			return true
		}
		from = i + 1
	}
}

func hostChar(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '.' || b == '-'
}
