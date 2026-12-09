package guards

import (
	"reflect"
	"strings"
	"testing"
)

const fullRCA = "*🔴 Severity:* `Critical`\n\n" +
	"*⚡ TL;DR*\n`shop/api` is down.\n\n" +
	"*🔧 Recommended Actions*\n1. *Immediate:* set `api` memory limit to `256Mi`\n\n" +
	"*📍 Root Cause*\n1. *Symptom:* OOMKilled at `128Mi` — _k8s_describe_pod_ `shop/api-7d9f`\n\n" +
	"*📊 Evidence*\n• *Fact:* restarts=5 — _k8s_list_pods_\n\n" +
	"*📈 Confidence:* `High` — three sources agree"

func gapsEq(t *testing.T, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("gaps = %#v, want %#v", got, want)
	}
}

func TestACompleteRCAHasNoGaps(t *testing.T) { gapsEq(t, RcaGaps(fullRCA), []string{}) }

func TestTheAnswerThatBeganAtRootCauseIsMissingAllThree(t *testing.T) {
	partial := "*📍 Root Cause*\n1. *Symptom:* the image pull failed — _k8s_describe_pod_ `oauth2-proxy/p-8d4l7`\n\n" +
		"*📊 Evidence*\n• *Fact:* TLS handshake timeout to quay.io — _k8s_list_events_"
	gapsEq(t, RcaGaps(partial), []string{"Severity", "Recommended Actions", "Confidence"})
}

func TestEachRequiredSectionIsDetectedOnItsOwn(t *testing.T) {
	gapsEq(t, RcaGaps(strings.Replace(fullRCA, "*🔴 Severity:* `Critical`\n\n", "", 1)), []string{"Severity"})
	gapsEq(t, RcaGaps(strings.Replace(fullRCA, "*📈 Confidence:* `High` — three sources agree", "", 1)), []string{"Confidence"})
	gapsEq(t, RcaGaps(strings.Replace(fullRCA, "*🔧 Recommended Actions*\n1. *Immediate:* set `api` memory limit to `256Mi`\n\n", "", 1)), []string{"Recommended Actions"})
}

func TestASectionHeadingWithAnEmptyBodyCountsAsMissing(t *testing.T) {
	gapsEq(t, RcaGaps(strings.Replace(fullRCA, "1. *Immediate:* set `api` memory limit to `256Mi`", "", 1)), []string{"Recommended Actions"})
}

func TestATrailingSpaceHeadingIsStillAPresentSection(t *testing.T) {
	gapsEq(t, RcaGaps(strings.Replace(fullRCA, "*🔧 Recommended Actions*\n", "*🔧 Recommended Actions*  \n", 1)), []string{})
}

func TestTheNoticeNamesWhatIsMissingWhatItWasForAndThatTheWholeAnswerMustComeBack(t *testing.T) {
	n := RcaGapNotice([]string{"Severity", "Confidence"})
	for _, want := range []string{"Severity — the card header", "Confidence — the on-call notification", "not a request for more tool calls", "replaces the previous one", "do not invent a finding"} {
		if !strings.Contains(n, want) {
			t.Errorf("notice lacks %q", want)
		}
	}
	if strings.Contains(n, "Recommended Actions") {
		t.Error("a section that was present must not be asked for")
	}
}
