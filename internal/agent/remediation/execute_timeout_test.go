package remediation

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// deadlineTools records how long the approved write was given.
type deadlineTools struct {
	xTools
	left time.Duration
}

func (d *deadlineTools) CallTool(ctx context.Context, _ string, _ map[string]any) (string, error) {
	if dl, ok := ctx.Deadline(); ok {
		d.left = time.Until(dl)
	}
	return `{"ok":true}`, nil
}

func drainClaim() ClaimResult {
	return ClaimResult{Kind: ClaimWon, Action: "k8s_drain", Params: map[string]any{"node": "worker1", "summary": "drain worker1"}}
}

// I4: a raised MCP_TOOL_TIMEOUT_SECONDS reaches the approved write, so a long drain is not cut at 45 s and
// recorded as failed; unset, the bound stays mcpclient's 45 s default.
func TestToolTimeoutIsTheDeadlineTheWriteSees(t *testing.T) {
	for _, c := range []struct{ set, want time.Duration }{{0, 45 * time.Second}, {5 * time.Minute, 5 * time.Minute}} {
		tools := &deadlineTools{}
		r := newExec(tools, &xStore{claim: drainClaim()}, &xChecks{}, nil, nil, time.Now())
		r.ToolTimeout = c.set
		if _, err := r.Execute(context.Background(), 5, "U1"); err != nil {
			t.Fatal(err)
		}
		if tools.left <= c.want-10*time.Second || tools.left > c.want {
			t.Errorf("ToolTimeout %v: the write had %v, want about %v", c.set, tools.left, c.want)
		}
	}
}

// claimStore commits the claim, then answers as a driver does when its ctx died mid-statement.
type claimStore struct {
	xStore
	claimed bool
}

func (s *claimStore) ClaimForExecution(ctx context.Context, _ int64, _ string) (ClaimResult, error) {
	s.claimed = true
	if ctx.Err() != nil {
		return ClaimResult{}, errors.New("conn closed: " + ctx.Err().Error())
	}
	return s.claim, nil
}

// M5: a drain landing mid-UPDATE must not strand a committed `executing` row: the claim runs on the cleanup
// ctx, so the claimed write runs and is finished.
func TestADrainMidClaimStrandsNoRow(t *testing.T) {
	st := &claimStore{xStore: xStore{claim: drainClaim()}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out, err := newExec(&deadlineTools{}, st, &xChecks{}, nil, nil, time.Now()).Execute(ctx, 5, "U1")
	if err != nil || !st.claimed || len(st.events) != 1 || st.events[0]["ev"] != "finish" || st.events[0]["ok"] != true {
		t.Fatalf("err %v claimed %v events %v text %q: the claimed row must be finished", err, st.claimed, st.events, out.Text)
	}
}

// blockTools never answers: the call ends with its own time limit.
type blockTools struct{ xTools }

func (*blockTools) CallTool(ctx context.Context, _ string, _ map[string]any) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

// failTools answers with an error of its own.
type failTools struct{ xTools }

func (*failTools) CallTool(context.Context, string, map[string]any) (string, error) {
	return "", errors.New("connection refused")
}

// A write that got no answer in time may have been applied: the row stays failed (the column's contract), but
// what is stored and said is what is known. Any other error keeps its text.
func TestAWriteWithNoAnswerInTimeSaysTheChangeMayHaveBeenApplied(t *testing.T) {
	const known = "No answer within 1 seconds. The change may have been applied: check it in the cluster before trying again."
	st := &xStore{claim: drainClaim()}
	r := newExec(&blockTools{}, st, &xChecks{}, nil, nil, time.Now())
	r.ToolTimeout = time.Second
	out, err := r.Execute(context.Background(), 5, "U1")
	if err != nil {
		t.Fatal(err)
	}
	stored := OutcomeUnknown + "no" + strings.TrimPrefix(known, "No")
	if len(st.events) != 1 || st.events[0]["ok"] != false || st.events[0]["result"] != stored || !strings.HasPrefix(SweptResult, OutcomeUnknown) {
		t.Errorf("stored %v, want a failed row saying %q", st.events, stored)
	}
	if !strings.Contains(out.Text, known) || strings.Contains(out.Text, "Remediation failed") || strings.Contains(out.Text, "deadline") {
		t.Errorf("said %q", out.Text)
	}

	st = &xStore{claim: drainClaim()}
	out, _ = newExec(&failTools{}, st, &xChecks{}, nil, nil, time.Now()).Execute(context.Background(), 5, "U1")
	if st.events[0]["result"] != "connection refused" || !strings.HasPrefix(out.Text, "❌ *Remediation failed*") || !strings.Contains(out.Text, "connection refused") {
		t.Errorf("another error: stored %v, said %q", st.events, out.Text)
	}
}
