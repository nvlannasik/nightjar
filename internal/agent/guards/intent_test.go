package guards

import (
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/prompts"
)

func TestExplicitInvestigationRequestsAreDetected(t *testing.T) {
	for _, s := range []string{"pods in payment are crashing, investigate this", "tolong investigasi kenapa pod restart terus", "selidiki error di nginx", "what's the root cause of the 5xx spike?", "kasih RCA buat incident tadi", "kenapa latency naik?", "why is the pod pending?"} {
		if !WantsInvestigation(s) {
			t.Errorf("%q", s)
		}
	}
}

func TestPlainDataRequestsAreNotInvestigations(t *testing.T) {
	for _, s := range []string{"coba liat log deployment nginx di namespaces nginx-ingress", "check status semua pod di devops-tools", "show me services in monitoring", "halo, kamu bisa apa?"} {
		if WantsInvestigation(s) {
			t.Errorf("%q", s)
		}
	}
}

var tourSentences = []string{"jelasin cluster ini dong", "jelaskan workload di namespace sample-apps", "workload apa aja yang jalan di cluster?",
	"explain this cluster to me, I just joined", "give me an overview of the namespaces", "onboarding cluster dong", "gambaran namespace devops-tools",
	"saya masih ga tau flow dari namespace sample-apps, coba dijelasin dong", "tolong menjelaskan cluster ini"}

func TestTourQuestionsNeedExplainVocabularyPlusASubject(t *testing.T) {
	for _, s := range tourSentences {
		if !WantsTour(s) {
			t.Errorf("%q", s)
		}
	}
	for _, s := range []string{"check status semua pod di devops-tools", "halo, kamu bisa apa?", "jelasin dong"} {
		if WantsTour(s) {
			t.Errorf("%q", s)
		}
	}
}

func TestATourSentenceThatAsksWhyIsAnInvestigation(t *testing.T) {
	s := "jelasin kenapa storefront crash di sample-apps"
	if _, capped := MentionBudget(s, Rounds{Mention: 2, Tour: 4}); WantsTour(s) || capped {
		t.Error("tour or capped")
	}
}

func TestOneBudgetForEveryCaller(t *testing.T) {
	r := Rounds{Mention: 2, Tour: 4}
	for _, c := range []struct {
		s      string
		n      int
		capped bool
	}{{"investigate the 5xx spike", 0, false}, {"jelasin cluster ini", 4, true}, {"show me services in monitoring", 2, true}} {
		if n, capped := MentionBudget(c.s, r); n != c.n || capped != c.capped {
			t.Errorf("%q: %d %v", c.s, n, capped)
		}
	}
}

// R3: the cluster-tour skill keys on vocabulary, never the mode tag, so the only thing keeping
// WantsTour (which routes the budget) and the skill's `when` in agreement is this.
func TestEverySentenceWantsTourAcceptsAlsoSelectsClusterTour(t *testing.T) {
	reg, err := skills.Load(prompts.Skills())
	if err != nil {
		t.Fatal(err)
	}
	sentences := append([]string{"im new in here, i have no idea about the cluster, can you guide me for understanding of these cluster ?"},
		tourSentences...)
	sentences = append(sentences, "workload apa aja yang jalan di cluster?", "explain this cluster to me, I just joined")
	for _, s := range sentences {
		if !WantsTour(s) {
			t.Errorf("WantsTour rejects %q", s)
		}
		found := false
		for _, sk := range reg.Select("[mode:conversation]\n" + s).Selected {
			found = found || sk.Name == "cluster-tour"
		}
		if !found {
			t.Errorf("cluster-tour not selected for: %s", s)
		}
	}
}
