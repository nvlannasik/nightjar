package loop

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// EvidenceStamp stamps a tool round with the wall-clock time its results were read, appended to the
// same user message the results ride in. A tool_result carries no time of its own, so by turn 11 a
// 40-minute-old cluster scan is indistinguishable from one taken this second, and the model answers
// "saat ini" from it. In the history rather than a side table, so it survives a restart.
func EvidenceStamp(now time.Time) string {
	ms := now.UnixMilli()
	return fmt.Sprintf("%s %s (unix %d)", EvidenceStampPrefix, now.UTC().Format("2006-01-02T15:04:05.000Z"), floorDiv(ms, 1000))
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

// StaleEvidenceMinutes: under this, the evidence is effectively current and the notice is noise.
const StaleEvidenceMinutes = 2

var stampRE = regexp.MustCompile(`\[EVIDENCE READ AT\][^(\n]*\(unix (\d+)\)`)

// StaleEvidenceNotice warns the NEXT turn that everything it can see was read in an earlier one.
// Empty when the thread has no stamped evidence yet, or the freshest is under StaleEvidenceMinutes
// old. It reads the newest stamp: anything older than the freshest result is older still.
func StaleEvidenceNotice(history []wire.Message, now time.Time) string {
	var newest float64
	scan := func(t string) {
		for _, m := range stampRE.FindAllStringSubmatch(t, -1) {
			// a stamp past JS's Date range would throw in toISOString; it is not a stamp we wrote
			if u, err := strconv.ParseFloat(m[1], 64); err == nil && u > newest && u < 8.64e12/1000 {
				newest = u
			}
		}
	}
	for _, m := range history {
		if m.Content.Blocks == nil {
			scan(m.Content.Text)
			continue
		}
		for _, b := range m.Content.Blocks {
			if b.Type == "text" {
				scan(b.Text)
			}
		}
	}
	if newest == 0 {
		return ""
	}
	minutes := math.Floor((float64(now.UnixMilli()) - newest*1000) / 60000)
	if minutes < StaleEvidenceMinutes {
		return ""
	}
	at := time.UnixMilli(int64(newest) * 1000).UTC().Format("2006-01-02T15:04:05.000Z")
	return fmt.Sprintf("[STALE EVIDENCE — the freshest tool result already in this conversation was read %d "+
		"minutes ago, at %s; everything else is older. Those "+
		"results describe the cluster AS IT WAS THEN. If this question is about the state right now "+
		"(\"saat ini\", \"sekarang\", \"now\", \"still\", \"already\"), call the tools again and answer from "+
		"the new result — do not restate counts, pod names or statuses from the old ones. A re-read "+
		"costs one round; a stale \"everything is healthy\" costs an incident.]", int64(minutes), at)
}

// EvidenceTexts is the text a tool round actually produced — tool_result payloads plus any
// synthesized notice — one entry per block (`select` truncates its trigger, and one long result would
// otherwise push a later result's decisive line out of the window). The stamp is bookkeeping, not
// evidence: a playbook must never be selected by it.
func EvidenceTexts(blocks []wire.ContentBlock) []string {
	out := []string{}
	for _, b := range blocks {
		text := ""
		switch b.Type {
		case "tool_result":
			text = b.Content
		case "text":
			text = b.Text
		}
		if jsstr.Trim(text) != "" && !strings.HasPrefix(text, EvidenceStampPrefix) {
			out = append(out, text)
		}
	}
	return out
}

// ExtractText is the text blocks of a model response, joined: what the agent and the remediator read
// as the answer.
func ExtractText(content []wire.ContentBlock) string {
	var parts []string
	for _, c := range content {
		if c.Type == "text" {
			parts = append(parts, c.Text)
		}
	}
	return jsstr.Trim(strings.Join(parts, "\n"))
}

// ReportProgress fires one progress report for a tool round. The round is the one about to run
// (toolRounds counts COMPLETED rounds); the names are the ones that will ACTUALLY run — the scope
// lock and the fan-out guard have already removed some — de-duplicated, nameless ones dropped; and a
// callback that panics is swallowed into onError, because a Slack outage must not end an
// investigation already three rounds deep in evidence.
func ReportProgress(onProgress func(round int, tools []string), toolRounds int, running []string, onError func(any)) {
	if onProgress == nil {
		return
	}
	names := []string{}
	seen := map[string]bool{}
	for _, n := range running {
		if n != "" && !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	defer func() {
		if r := recover(); r != nil {
			onError(r)
		}
	}()
	onProgress(toolRounds+1, names)
}
