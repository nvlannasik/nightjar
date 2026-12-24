package migrations

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"testing"
)

// pinned from devops-ai-agent/migrations (the TS repo is not in CI).
// 028+ are Go-only (no TS counterpart).
var want = map[string]string{
	"001_init_incidents.sql":            "6fe352e45b5d164571d006243dad10482ace8682c4b1f83fab9f9d9da665e7d0",
	"002_remediations_and_feedback.sql": "19ec3f5ee9a3e6ce77d35a5501a233919adda164e7a08da5ca7ecbaaab813f88",
	"003_resolved_at.sql":               "d88d5a0789a30f77a4105dd1f562d743f58c8d2cf5c47039faeb774e4632bb23",
	"004_llm_usage.sql":                 "a139c527dd20715e4256a58e0bd4a6a0311e84113e06f739a6115decee2f41da",
	"005_incident_similarity.sql":       "85cfeb1e44ee9b9d36a8527585a95633d75e290cb2e02a05b20f7cf94ec0ca62",
	"006_remediation_checks.sql":        "3168d267166512551a21f45f0e9a5d28abaf74362732b1001b3658824dd3ba2f",
	"007_incident_status.sql":           "61c5460b8a2945faeacd0e23c4fdc4cefef03448dc98b2529ff41ff5453e5739",
	"008_assessed_severity.sql":         "590cad9309dce6a068634fec53da2f10ac4d76732a1c14290796dd861b451b25",
	"009_remediation_card_message.sql":  "c719f1eaaf0806fa864e6a0a378690d8e82f48fe21431af45e175ee805c948e9",
	"010_remediation_card_thread.sql":   "1aff137e247f8f10318742a8bef21f0f41f15cf5ab4cb042e4c0b583f258de3c",
	"011_agent_events.sql":              "7f042e889e5c2a03f693e054cbaeeb69d2dafe7e3dad79c05afd4a0de7df14c6",
	"012_incident_changes.sql":          "2325d30c261f99cce21d0dc93a11d6fc0e18e79179d3e125dc4a307be6bd7f32",
	"013_incident_correlation.sql":      "cf4a916dbfa9d9b73a0cd21ea5f8d1a8d4f67ad73c1e09a06af989d3f688ee33",
	"014_incident_alert_start.sql":      "cdcd670f7b1d9b29b62026c905d36b9484890d3350889efa517d91a402e07aae",
	"015_postmortems.sql":               "0d6a83b2cdb13c438ff70c234494afea681052d13f57876b5814039fc718cd75",
	"016_gitops_apply_watch.sql":        "9d1f163e3e28d6d63cfce3c916363333f865f138808ced23511bb8f1154a9f72",
	"017_cluster.sql":                   "9b97d640e701b1a2da15e702f07c54ccd4c5f1df17cea9a35177f58755400d02",
	"018_vm_agent.sql":                  "40cf08c85af5dcf307f73a4183844fcec57dabcf168712d3fdcd502e26fc6527",
	"019_vm_snapshot.sql":               "7a882b98afd9f0ade59fbe293ce787b62ddbea4b871b606be75df842a2b16130",
	"020_vm_host_cluster.sql":           "9c345e73d9e78cd89f0460fde319e584c8dfa62bbd67425969a7e127bd2ec3cb",
	"021_vm_host_history.sql":           "f46e7bf09bc5dd2bf7ccdfd46c472791f454bb1b045c64785e6df51675a04b06",
	"022_daily_digest.sql":              "9d362090565dd5b3ea386e14678530aaed74f103de53fb1f1898bcd84ab1ce37",
	"023_vm_host_silence.sql":           "35cc6229df2f5597abb022346dccaf80abe269bd43cce6297f1d0907b1feecde",
	"024_incident_repeat_of.sql":        "3a3a6af666771002a176b1741225b2cdc5e892ac0380dd267f13a76b81a9d758",
	"025_vm_action_params.sql":          "9e40cbfd4a5add7a9fd792ded4efb7b06cd1664379a7e5edc8de9ff29a05a2ac",
	"026_digest_text.sql":               "fb2e5b8912bb67c1db9d56b7282155369d2f3185d0a70b35038782fdaf684bf7",
	"027_agent_events_columns.sql":      "4dbebb2d8b91b120757258df952f28a2fdde819ca61f4ce61ada2c1d4b766e46",
	"028_users.sql":                     "7138387da550772b503a07c062ba96d9f46e4ed919559492f7fa5be8a1db9436",
	"029_headlines_and_causes.sql":      "76db2d576f6c50954c64e56196cc1ff8a4f26e065cf4deea9d8ef17a7a189d05",
}

func TestMigrationsAreByteIdentical(t *testing.T) {
	files, err := fs.Glob(FS, "*.sql")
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
