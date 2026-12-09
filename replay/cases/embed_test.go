package cases

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"testing"
)

// pinned from devops-ai-agent/replay/cases (the TS repo is not in CI).
var want = map[string]string{
	"alert-cert-healthy-not-renewed/expect.json":       "4cbedd2397d31f1c000c7479f51b9725cd866abfa0825f858028adc9279ec5b7",
	"alert-cert-healthy-not-renewed/trace.json":        "3a40fc5303dc73c50a6ca31fec951b78091d1665ddbe6522777e0c64bf902f61",
	"alert-crashloop-resize-unrelated-oom/expect.json": "e784ec704898a06fe6065547f649088b0d847559da0af2f906b269b63e01907b",
	"alert-crashloop-resize-unrelated-oom/trace.json":  "8edd9df828ea032856c2df8986ea9d8c1575c591d2742cef25771f2132399b74",
	"alert-error-rate-proposal/expect.json":            "c2f5d9cfe9c157725a402d6cd42f4ebeb41f503ce1738056563d984875ccd771",
	"alert-error-rate-proposal/trace.json":             "41e3bed71752728f000acaeac9c9e9a4b501dede80280dae76978de246424394",
	"alert-latency-proposal/expect.json":               "c09ad781e61d7efcd4c1d3f5754c1ff98686425ea6dbcaed89c4128e2f7b5acb",
	"alert-latency-proposal/trace.json":                "6bfa98905b93d06860f9657850a356574329c7acd68ab35602bccbd43fecfc55",
	"alert-log-spike-proposal/expect.json":             "2bb845510b3aba7471e89bf7a1b86c905d723bc7abbdd13b6e195171642ccda0",
	"alert-log-spike-proposal/trace.json":              "2006f48f143b8dd74d77fd5c150d567a67aa70a0015caaee4439d91c34ef9d2d",
	"mention-cluster-status-healthy/expect.json":       "9ca538f1b7aade268e6040018d95e1ffa8ef5ec563de9d322dc978360fb10ed6",
	"mention-cluster-status-healthy/trace.json":        "449efbe5fc0251bd3f0761270083c5f5baf5f6531f9aaeea156ccf5c15805cd3",
}

func TestCasesAreByteIdentical(t *testing.T) {
	files, err := fs.Glob(FS, "*/*.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != len(want) {
		t.Fatalf("%d files, want %d", len(files), len(want))
	}
	for _, f := range files {
		b, err := FS.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		if got := hex.EncodeToString(sum[:]); got != want[f] {
			t.Errorf("%s: sha256 %s, want %s", f, got, want[f])
		}
	}
}
