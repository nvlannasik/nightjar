package intake

import (
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/people"
)

// The on-call notice and the People page's `paged` rule must come from one place: for each configuration the
// real NotifyIfLowConfidence pages exactly when the policy says somebody is paged.
func TestNotifyIfLowConfidencePagesWhatThePolicySaysIsPaged(t *testing.T) {
	low := strings.Replace(realAnswer(t), "Confidence:* `High`", "Confidence:* `Low`", 1)
	for _, oncall := range [][]string{nil, {"U1"}, {"U1", "U2"}, {"U1", "U1"}} {
		w := newWorld(t)
		g := newRig(w, func(d *WorkerDeps) { d.Oncall = oncall })
		g.wk.NotifyIfLowConfidence(ctx, "C1", "1.1", low)
		paged := !people.PolicyOf(config.Slack{OncallUsers: oncall}).Paged.Open
		if posted := len(w.texts()) == 1; posted != paged {
			t.Errorf("oncall %v: posted %v, policy says paged %v", oncall, posted, paged)
		}
		if paged && !strings.Contains(w.texts()[0], "<@"+oncall[0]+">") {
			t.Errorf("%v", w.texts())
		}
	}
}
