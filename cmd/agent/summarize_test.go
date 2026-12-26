package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/summary"
)

type fakeRunner struct {
	ids   []int64
	days  int
	runs  []int64
	reply map[int64]error
	sum   map[int64]summary.Summary
}

func (f *fakeRunner) Missing(_ context.Context, days int) ([]int64, error) {
	f.days = days
	return f.ids, nil
}
func (f *fakeRunner) Run(_ context.Context, id int64) (summary.Summary, error) {
	f.runs = append(f.runs, id)
	return f.sum[id], f.reply[id]
}

func sumCmd(f *fakeRunner, opened *bool, args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := summarizeCommand(context.Background(), args, func(context.Context, bool) (summaryRunner, error) { *opened = true; return f, nil }, &out, &errb)
	return code, out.String(), errb.String()
}

func TestSummarizeUsageErrorsNeverOpenTheDatabase(t *testing.T) {
	for _, args := range [][]string{{"--days", "0"}, {"--days", "91"}, {"--days", "x"}, {"extra"}, {"--nope"}} {
		var opened bool
		code, _, errw := sumCmd(&fakeRunner{}, &opened, args...)
		if code != 2 || opened || !strings.Contains(errw, summarizeUsage) {
			t.Errorf("%v: exit %d opened %v %q", args, code, opened, errw)
		}
	}
}

func TestSummarizeDryRunCountsAndCallsNothing(t *testing.T) {
	f := &fakeRunner{ids: []int64{3, 4, 5}}
	var opened bool
	code, out, _ := sumCmd(f, &opened, "--dry-run", "--days", "7")
	if code != 0 || len(f.runs) != 0 || f.days != 7 || !strings.HasPrefix(out, "3 incidents of the last 7 days") {
		t.Fatalf("exit %d runs %v days %d %q", code, f.runs, f.days, out)
	}
}

func TestSummarizeOneLinePerIncidentAndAFailureInTheMiddleIsNotTheEnd(t *testing.T) {
	two := int64(2)
	f := &fakeRunner{ids: []int64{1, 2, 3, 4, 5}, reply: map[int64]error{
		3: errors.New("backend down"), 4: summary.ErrSkipped, 5: errors.New("the answer had nothing usable")},
		sum: map[int64]summary.Summary{1: {Headline: "h"}, 2: {Headline: "h", CauseID: &two}}}
	var opened bool
	code, out, errw := sumCmd(f, &opened)
	want := "incident 1: headline\nincident 2: headline and cause\nincident 3: failed, backend down\nincident 4: skipped, no analysis to summarise\nincident 5: failed, the answer had nothing usable\n"
	if code != 0 || out != want || errw != "" {
		t.Fatalf("exit %d\n%s\n%q", code, out, errw)
	}
}

func TestSummarizeStopsAtTheThirdFailureInARow(t *testing.T) {
	bad := errors.New("backend down")
	f := &fakeRunner{ids: []int64{1, 2, 3, 4, 5}, reply: map[int64]error{1: bad, 2: bad, 3: bad, 4: bad}}
	var opened bool
	code, _, errw := sumCmd(f, &opened)
	if code != 1 || len(f.runs) != 3 || !strings.Contains(errw, "stopped after 3 failures") {
		t.Fatalf("exit %d runs %v %q", code, f.runs, errw)
	}
}

func TestSummarizeASuccessBetweenFailuresStartsTheCountAgain(t *testing.T) {
	bad := errors.New("backend down")
	f := &fakeRunner{ids: []int64{1, 2, 3, 4, 5}, reply: map[int64]error{1: bad, 2: bad, 4: bad, 5: bad}}
	var opened bool
	if code, _, _ := sumCmd(f, &opened); code != 0 || len(f.runs) != 5 {
		t.Fatalf("exit %d runs %v", code, f.runs)
	}
}

// Only the call's own errors count for the three in a row: a row whose answer was unusable is named and skipped.
func TestSummarizeAnUnusableAnswerIsNamedSkippedAndNotCounted(t *testing.T) {
	bad := errors.New("backend down")
	f := &fakeRunner{ids: []int64{1, 2, 3, 4, 5, 6}, reply: map[int64]error{
		1: summary.ErrUnusable, 2: summary.ErrUnusable, 3: summary.ErrUnusable, 4: summary.ErrUnusable, 5: bad}}
	var opened bool
	code, out, _ := sumCmd(f, &opened)
	if code != 0 || len(f.runs) != 6 || strings.Count(out, "unusable answer, skipped") != 4 {
		t.Fatalf("exit %d runs %v %q", code, f.runs, out)
	}
}
