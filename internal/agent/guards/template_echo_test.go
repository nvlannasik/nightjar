package guards

import (
	"regexp"
	"strings"
	"testing"
)

const liveEcho = "*📍 Root Cause*\n" +
	"1. [Symptom] Pod oauth2-proxy-8d7b65c6b-8d4l7 in oauth2-proxy is Pending with container oauth2-proxy in state Waiting: ImagePullBackOff — k8s_describe_pod\n" +
	"2. ← [why step 1 happened] The image pull failed due to a TLS handshake timeout — evidence in events.\n" +
	"4. ⛔ [what you cannot see from here, and what access would show it] Need targeted network visibility."

func TestTheEchoedSlotsGoAndTheFindingsStay(t *testing.T) {
	text, dropped := StripTemplateEcho(liveEcho)
	if dropped != 3 {
		t.Fatalf("dropped %d", dropped)
	}
	if regexp.MustCompile(`(?i)\[Symptom\]|\[why step|\[what you cannot see`).MatchString(text) {
		t.Error("a slot survived")
	}
	for _, want := range []string{"1. Pod oauth2-proxy-8d7b65c6b-8d4l7 in oauth2-proxy is Pending", "2. ← The image pull failed due to a TLS handshake timeout", "4. ⛔ Need targeted network visibility."} {
		if !strings.Contains(text, want) {
			t.Errorf("lacks %q in %q", want, text)
		}
	}
	if strings.Count(text, "\n") != strings.Count(liveEcho, "\n") {
		t.Error("a line was lost")
	}
}

func TestBracketsTheClusterWroteAreNeverTouched(t *testing.T) {
	for _, line := range []string{
		"• *Fact:* the container logged `[ERROR] connection refused` — _k8s_get_pod_logs_",
		"2026-09-25T04:12:00Z [warn] pool exhausted",
		"the probe reads `spec.containers[0].livenessProbe`",
		"• *Fact:* `[FATAL] DATABASE_URL is not set` — _loki_query_range_",
	} {
		if text, dropped := StripTemplateEcho(line); text != line || dropped != 0 {
			t.Errorf("touched %q", line)
		}
	}
}

func TestAnAnswerThatFilledEverySlotIsReturnedUnchanged(t *testing.T) {
	clean := "*📍 Root Cause*\n1. *Symptom:* `shop/api` is CrashLoopBackOff — _k8s_describe_pod_ `shop/api-7d9f`"
	if text, dropped := StripTemplateEcho(clean); text != clean || dropped != 0 {
		t.Error("changed")
	}
}

func TestTheOtherSectionsSlotsAreCoveredToo(t *testing.T) {
	text, dropped := StripTemplateEcho("• [Fact 1] the pod restarted 4 times — _k8s_list_pods_\n• [Hypothesis] a node problem — ruled out, every other pod is Ready")
	if dropped != 2 || !strings.Contains(text, "• the pod restarted 4 times") || !strings.Contains(text, "• a node problem — ruled out") {
		t.Errorf("%d %q", dropped, text)
	}
}

func TestTheSeparatorTheSlotLeftBehindGoesWithIt(t *testing.T) {
	text, _ := StripTemplateEcho("1. [Symptom] — _k8s_describe_pod_ `ns/pod`")
	if text != "1. _k8s_describe_pod_ `ns/pod`" {
		t.Errorf("%q", text)
	}
}
