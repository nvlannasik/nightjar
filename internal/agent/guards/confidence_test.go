package guards

import (
	"strings"
	"testing"
)

func rcaWith(confidence, body string) string {
	return "*🔴 Severity:* `Critical`\n\n*📍 Root Cause*\n" + body + "\n\n*📈 Confidence:* `" + confidence + "` — three sources agree"
}

func TestAnAnswerReportingNoLogsCannotKeepConfidenceHigh(t *testing.T) {
	text, capped := CapConfidence(rcaWith("High", "The worker container restarts at startup. No logs are available for the crashed instance."), false)
	if !capped || ParseConfidence(text) != "medium" {
		t.Fatalf("capped=%v level=%s", capped, ParseConfidence(text))
	}
	if !strings.Contains(text, "Confidence:* `Medium` — the answer states the logs behind it were not available") {
		t.Errorf("reason missing: %q", text)
	}
	if strings.Contains(text, "three sources agree") {
		t.Error("the reasoning that supported High must go")
	}
}

func TestTheLevelIsTheOnlyThingThatChanges(t *testing.T) {
	before := rcaWith("High", "Container `worker` produced no logs.")
	text, _ := CapConfidence(before, false)
	if strings.Count(text, "\n") != strings.Count(before, "\n") || !strings.Contains(text, "*📍 Root Cause*\nContainer `worker` produced no logs.") {
		t.Errorf("%q", text)
	}
}

func TestCleanLogsAreNotAMissingLog(t *testing.T) {
	for _, body := range []string{
		"No error logs were found in the last hour; every probe passed.",
		"The logs show no errors and no restarts.",
		"Loki returned 412 lines, none above level=info.",
	} {
		if _, capped := CapConfidence(rcaWith("High", body), false); capped {
			t.Errorf("capped: %s", body)
		}
	}
}

func TestARunThatActuallyReadLogsKeepsItsRating(t *testing.T) {
	if _, capped := CapConfidence(rcaWith("High", "No logs were available."), true); capped {
		t.Error("capped")
	}
}

func TestMediumAndLowAreLeftAlone(t *testing.T) {
	for _, l := range []string{"Medium", "Low"} {
		before := rcaWith(l, "No logs are available.")
		if text, capped := CapConfidence(before, false); capped || text != before {
			t.Errorf("%s changed", l)
		}
	}
}

func TestTheGapIsRecognisedHoweverTheModelWordsItInEitherLanguage(t *testing.T) {
	for _, body := range []string{
		"No log lines were returned for the affected pod.",
		"The container logs are unavailable — the instance was replaced.",
		"Pod logs came back empty for both the current and previous instance.",
		"I could not retrieve the logs for `bench-c03/worker`.",
		"The worker emitted no output before exiting.",
		"Tidak ada log yang bisa dibaca dari container tersebut.",
		"Log container-nya kosong sampai sekarang.",
	} {
		if _, capped := CapConfidence(rcaWith("High", body), false); !capped {
			t.Errorf("not capped: %s", body)
		}
	}
}

func TestAnAnswerWithNoConfidenceLineIsReturnedUnchanged(t *testing.T) {
	plain := "No logs are available for that pod."
	if text, capped := CapConfidence(plain, false); capped || text != plain {
		t.Error("changed")
	}
}

func TestAConfidenceValueInItsOwnBoldIsStillReadAndStillCapped(t *testing.T) {
	rca := "• *Fact:* No logs were retrieved from the previous container instance\n*📈 Confidence:* *High* — two sources agree"
	if ParseConfidence(rca) != "high" {
		t.Fatal("not read")
	}
	text, capped := CapConfidence(rca, false)
	if !capped || !strings.Contains(text, "*📈 Confidence:* *Medium* — the answer states") {
		t.Errorf("%q", text)
	}
}

func clusterRCA(level string) string {
	return "*📍 Root Cause*\nSomething.\n\n*📈 Confidence:* `" + level + "` — evidence from metrics."
}

func TestAnUnlabelledAlertIsCappedToLow(t *testing.T) {
	for _, level := range []string{"High", "Medium"} {
		text, capped := CapForUnboundCluster(clusterRCA(level))
		if !capped || ParseConfidence(text) != "low" || !strings.Contains(text, "no cluster label — Kubernetes was not read") {
			t.Errorf("%s: %q", level, text)
		}
	}
}

func TestLowOrNoConfidenceLineIsLeftAlone(t *testing.T) {
	for _, s := range []string{clusterRCA("Low"), "no rating here"} {
		if text, capped := CapForUnboundCluster(s); capped || text != s {
			t.Errorf("changed %q", s)
		}
	}
}

// parseConfidence reads the first match: an echoed template line that says "Confidence: High" in
// prose before the real one wins, exactly as in TS.
func TestParseConfidenceCountsAstralRunesAsTwoUnits(t *testing.T) {
	// ten non-letter units between the label and the colon is the limit; an emoji is two of them
	ok := "confidence" + strings.Repeat(" ", 8) + "📈: high"
	no := "confidence" + strings.Repeat(" ", 9) + "📈: high"
	if ParseConfidence(ok) != "high" || ParseConfidence(no) != "unknown" {
		t.Errorf("%s %s", ParseConfidence(ok), ParseConfidence(no))
	}
}
