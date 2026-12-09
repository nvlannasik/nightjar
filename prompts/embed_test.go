package prompts

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"testing"
)

// pinned from devops-ai-agent/prompts (the TS repo is not in CI).
var want = map[string]string{
	"system.md":                      "0b9a6e2965e0895d3f6b67e59a499df64c958d4df29511459afdce78af0a9853",
	"skills/cert-expiry.md":          "3a9e962d064d9aed10233c857476aaaaeeb0bbf1794290d60b2cb1cafb9c07b5",
	"skills/cluster-tour.md":         "d0a3cfec10e16bea135fa984f060f41d7bb50d7c4000af30649b95c95cf06638",
	"skills/control-plane.md":        "a8594d9185b5a7483350fabc040e7d0bf89b1e96ee299f3eb8895a732dcf2990",
	"skills/crashloopbackoff.md":     "63d6f81c89a354875a56c603bcd3d89bfadc258c143611b8164605b301be1bf4",
	"skills/datastore-down.md":       "b9e5e230bd96ec36c8f1734596223b16137ac58b0553b27be0bc236524dc1d88",
	"skills/forbidden.md":            "1f35cb76524dc8fb0a0c73d9ede74aeda0b921530f71054a866a49ba7567736f",
	"skills/gitops-drift.md":         "d33fd6d90e8d8a0063b48ed2e3c55d8f8aae17d28098e2fd69d1228c4253d22f",
	"skills/healthy-but-failing.md":  "5e0b8c75ee994dd0a445b6f2cd203592f1919f6d9624c26f525fa069a57bba33",
	"skills/high-error-rate.md":      "bb62ea5bca4b3921840a832640046600aecccedbe5206081e4b2c606ed503364",
	"skills/high-latency.md":         "9d6146f34109721a7fb8ca482c6eadc5f88395eb71855cf46764611761148b39",
	"skills/imagepullbackoff.md":     "54bdf7fd93ffb97a8021ab429e9dea93aa54bf8eed5c41df7c0e335d30315427",
	"skills/log-alert.md":            "d92f20bc9f8e504cd59cf6acd0aea74a45ef241eac28100d18e155d9495169db",
	"skills/multi-pod-one-cause.md":  "591475a6db1895b24ee92778727f4eecef319a9803e55688489384b17c925db6",
	"skills/node-pressure.md":        "2fa4f3439a1af0d35e3b71fac2f26cd15ae74718f6edab42e680738fc92352a3",
	"skills/oomkilled.md":            "b3b9e248466ca706229491f704a67a528ef5946bfbfc70858be9f03885f72d8d",
	"skills/pod-not-ready.md":        "487ffb0c1e665b5ba397cf24c04f8fc4f71b1106ac70c345968f5633c4bea1c9",
	"skills/pod-pending.md":          "31d3bdd9c7fa59df3abccb10de56dc7cba562d59646cd7c3c7807a09616ba82b",
	"skills/pod-terminating.md":      "43ce945ae07f975482c5ab2918e201a0ea753743141aba9b7cb994319f73b941",
	"skills/postmortem-format.md":    "fc712e455861e8592eaf1096324d7361533722b8c65ea1d75b8cffe26a4413dd",
	"skills/pvc-pending.md":          "4ca9a2f13e6210922bf830db61e6f2e4f26bd1ff31d4a7d291a9a505f8a70b41",
	"skills/rca-format.md":           "817d63e62bacac10713ce91e4ae065c099aafb5d0bf137dbd4c7911836821cee",
	"skills/resource-rightsizing.md": "87ae720be2291cc826f494b5fe0870a4954f600fbbf79693cd70597f0f2d380d",
	"skills/rollout-stuck.md":        "548d40fcd4759e101c8d2ee8b808a65c5ce11b941199d49afa1863085189a92e",
	"skills/service-unavailable.md":  "a5c96dc90d8f1c56cf632cd8d2e2d56408dc3e5e7f3bfed1c67d96b6fd95fd7a",
	"skills/volume-filling-up.md":    "1bff80bbaf85f5a30379e273b5639458ecdbc0210485cb4a0ce784f40a43c57b",
}

func TestPromptsByteIdentical(t *testing.T) {
	n := 0
	err := fs.WalkDir(FS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		n++
		b, err := FS.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		if got := hex.EncodeToString(sum[:]); got != want[p] {
			t.Errorf("%s: sha256 %s, want %s", p, got, want[p])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != len(want) {
		t.Fatalf("%d files, want %d", n, len(want))
	}
}
