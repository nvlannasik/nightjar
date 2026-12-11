package slackapp

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/pkg/cache"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

func valkey(t *testing.T) (cache.Client, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	port, _ := strconv.Atoi(mr.Port())
	c, err := cache.New(ctx, cache.Config{Host: mr.Host(), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c, mr
}

// I2: SIGTERM cancels Run's ctx, the one every event handler is handed, long before the drain ends. A
// status command caught between its UPDATE and the claim release must still release the claim: on a
// cancelled ctx the DEL never reaches Valkey and the group is suppressed for 12 h.
func TestAStatusCommandCutBySigtermStillReleasesTheClaim(t *testing.T) {
	g := newRig(t)
	c, mr := valkey(t)
	dd := alerts.NewDedup(c)
	labels := map[string]string{"alertname": "KubePodCrashLooping", "namespace": "kube-system"}
	if !dd.ShouldProcess(ctx, labels) {
		t.Fatal("claim")
	}
	g.app.Dedup = dd
	g.incs.byThread["C1/50.0"] = 7
	g.stat.reply = incidents.StatusReply{Text: "✅ *Marked resolved*", ClearDedup: labels}
	run, sigterm := context.WithCancel(ctx)
	defer sigterm()
	g.stat.during = sigterm
	g.app.Mention(run, slackx.Mention{User: "U1", Channel: "C1", TS: "50.9", ThreadTS: "50.0", Text: "<@BOT> resolved"})
	g.app.Wait()
	for _, k := range mr.Keys() {
		if strings.HasPrefix(k, "dedup:") {
			t.Fatalf("the claim %q is still held after on-call marked the incident resolved", k)
		}
	}
}
