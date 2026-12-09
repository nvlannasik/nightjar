package skills_test

import (
	"slices"
	"testing"
)

func forAlert(t testing.TB, text string) []string { return picks(shipped(t), "[mode:alert]\n"+text) }

var rules = map[string]string{
	"WorkerNodeIsNotReady":      "Kubernetes Node `k3s-worker-1` is not ready. Kubernetes Node `k3s-worker-1` is not ready for more than 3 minutes.",
	"KubernetesStatefulSetDown": "Kubernetes StatefulSet `db/postgres` is down. StatefulSet `db/postgres` has unready replicas and no rollout in progress.",
	"LogShipperStalled": "No logs have reached Loki from `fluentbit-x2x9k` for 15m. fluentbit has shipped zero records to Loki for 15 minutes. " +
		"Its pod is almost certainly still Running and Ready — the health check cannot see this failure. " +
		"Remediation is `kubectl -n monitoring rollout restart ds/fluentbit`.",
	"KubernetesPersistentVolumeFillingUp": "PVC `db/data-postgres-0` is 12% free. Less than 25% of the volume remains. A database that fills its volume stops accepting writes.",
	"AppQueueClaimFailing": "`settlement-worker` cannot claim work from the queue. Pod `settlement-worker-7f9c-x2x9k` is failing to claim settlement batches — " +
		"the database is unreachable, or the claim query is erroring. Orders keep being accepted; none of them settle.",
	"PostgresIdleInTransaction":        "A transaction has been idle in `orders` for 12m. An open transaction is doing nothing while holding its locks and blocking vacuum.",
	"CertManagerSyncErrors":            "cert-manager is failing to sync certificates.",
	"CertificateNotReady":              "Certificate `web/tls` is not ready.",
	"ClusterIssuerNotReady":            "ClusterIssuer `letsencrypt` is not ready.",
	"RedisDown":                        "Redis exporter cannot reach Redis. The agent's conversation cache is gone.",
	"PostgresDown":                     "Postgres exporter cannot reach Postgres.",
	"RedisRejectingConnections":        "Redis is rejecting connections at maxclients.",
	"KubernetesDeploymentRolloutStuck": "Deployment `sample-apps/orders-api` rollout is stuck.",
}

func rule(t testing.TB, name string) []string { return forAlert(t, name+" "+rules[name]) }

func TestEachClusterAlertReachesItsPlaybook(t *testing.T) {
	for _, w := range [][2]string{
		{"WorkerNodeIsNotReady", "node-pressure"}, {"KubernetesStatefulSetDown", "pod-not-ready"}, {"LogShipperStalled", "healthy-but-failing"},
		{"KubernetesPersistentVolumeFillingUp", "volume-filling-up"}, {"AppQueueClaimFailing", "healthy-but-failing"}, {"AppQueueClaimFailing", "datastore-down"},
		{"PostgresIdleInTransaction", "datastore-down"}, {"CertManagerSyncErrors", "cert-expiry"}, {"CertificateNotReady", "cert-expiry"},
		{"ClusterIssuerNotReady", "cert-expiry"}, {"RedisDown", "datastore-down"}, {"PostgresDown", "datastore-down"},
		{"RedisRejectingConnections", "datastore-down"}, {"KubernetesDeploymentRolloutStuck", "rollout-stuck"},
	} {
		if got := rule(t, w[0]); !slices.Contains(got, w[1]) {
			t.Errorf("%s -> %v; missing %s", w[0], got, w[1])
		}
	}
}

func TestAndNotThePlaybookAStrayWordPointsAt(t *testing.T) {
	for _, w := range [][2]string{
		{"KubernetesStatefulSetDown", "rollout-stuck"}, {"LogShipperStalled", "rollout-stuck"}, {"KubernetesPersistentVolumeFillingUp", "pvc-pending"},
		{"AppQueueClaimFailing", "node-pressure"}, {"PostgresIdleInTransaction", "resource-rightsizing"},
	} {
		if got := rule(t, w[0]); slices.Contains(got, w[1]) {
			t.Errorf("%s -> %v; should not load %s", w[0], got, w[1])
		}
	}
}

// The bench alerts enter through buildGroupAlertText in TS; the texts it built are in golden.json.
func TestBenchAlertsSelectTheirPlaybooks(t *testing.T) {
	g := loadGolden(t)
	for b, want := range map[string][]string{"B04": {"multi-pod-one-cause"}, "A09": {"rollout-stuck"}, "A07": {"pod-pending"}, "A03": {"imagepullbackoff", "gitops-drift"}} {
		got := forAlert(t, g.Bench[b])
		for _, w := range want {
			if !slices.Contains(got, w) {
				t.Errorf("%s -> %v; missing %s", b, got, w)
			}
		}
	}
}

func TestAWordEveryListingContainsDoesNotLoadAPlaybook(t *testing.T) {
	r := shipped(t)
	for _, c := range [][2]string{
		{`{"name":"payments-api","group":"apps","version":"v1","kind":"Deployment"}`, "multi-pod-one-cause"},
		{"cert-manager   cert-manager-webhook-7d9f8b6c5-x2x9k   1/1   Running   0   3d", "cert-expiry"},
		{"redis          redis-master-0                        1/1   Running   0   3d", "datastore-down"},
		{`"volumes":[{"name":"data","persistentVolumeClaim":{"claimName":"data-postgres-0"}}]`, "pvc-pending"},
		{`Failed to pull image "ghcr.io/acme/web:v2": unauthorized: authentication required`, "forbidden"},
	} {
		if slices.Contains(picks(r, c[0]), c[1]) {
			t.Errorf("%s loaded from: %s", c[1], c[0])
		}
	}
}

func TestWhileTheEvidenceThatNamesTheFaultStillDoes(t *testing.T) {
	r := shipped(t)
	for _, c := range [][2]string{
		{"Error: connect ECONNREFUSED 10.43.137.110:6379", "datastore-down"},
		{"FATAL: could not connect to server postgres:5432: Connection refused", "datastore-down"},
		{"0/3 nodes are available: pod has unbound immediate PersistentVolumeClaims.", "pvc-pending"},
		{`pods is forbidden: User "system:serviceaccount:bench-a13:reporter" cannot list resource "pods"`, "forbidden"},
		{"write /var/lib/postgresql/data/base/1/2608: no space left on device", "volume-filling-up"},
		{"Warning  ProgressDeadlineExceeded  deployment/web has timed out progressing", "rollout-stuck"},
	} {
		if !slices.Contains(picks(r, c[0]), c[1]) {
			t.Errorf("%s not loaded from: %s", c[1], c[0])
		}
	}
}
