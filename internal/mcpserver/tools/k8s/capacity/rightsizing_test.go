package capacity

import (
	"math"
	"regexp"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/contracts/tools"
	"github.com/nvlannasik/nightjar/pkg/response"
)

const mib = 1024 * 1024

func f(x float64) *float64 { return &x }

func container(over func(*workloadContainer)) workloadContainer {
	c := workloadContainer{Kind: "Deployment", Namespace: "app", Workload: "orders-api", Container: "api", Replicas: 3,
		CPURequest: f(0.5), MemRequest: f(512 * mib), CPULimit: f(1), MemLimit: f(512 * mib)}
	if over != nil {
		over(&c)
	}
	return c
}

const ordersKey = "app/Deployment/orders-api/api"

func hasFlag(flags []string, want string) bool {
	for _, f := range flags {
		if f == want {
			return true
		}
	}
	return false
}

func TestQuantitiesParseInTheUnitsKubernetesWrites(t *testing.T) {
	eq := func(got *float64, want float64) {
		t.Helper()
		if got == nil || *got != want {
			t.Errorf("got %v, want %v", got, want)
		}
	}
	nilq := func(got *float64) {
		t.Helper()
		if got != nil {
			t.Errorf("got %v, want nil", *got)
		}
	}
	eq(parseCPU("100m"), 0.1)
	eq(parseCPU("2"), 2)
	nilq(parseCPU(""))
	eq(parseMem("512Mi"), 512*mib)
	eq(parseMem("1Gi"), 1024*mib)
	eq(parseMem("500M"), 5e8)
	// Every node's allocatable memory is written in Ki: the regex once rejected the capital K.
	eq(parseMem("7100476Ki"), 7100476*1024)
	eq(parseMem("1k"), 1000)
	nilq(parseMem("1K"))
	nilq(parseMem("1ki"))
	nilq(parseMem("bogus"))
}

func TestFormatsKeepTheEpsilonAndTheFloor(t *testing.T) {
	// 1 - 0.1*1.15 lands on 0.8850000000000001: a bare ceil would print 886m.
	if got := fmtCPU(1 - 0.1*1.15); got != "885m" {
		t.Errorf("fmtCPU = %s", got)
	}
	if fmtCPU(0) != "10m" || fmtMem(0) != "32Mi" || fmtMem(500*mib*1.2) != "600Mi" {
		t.Errorf("floors: %s %s %s", fmtCPU(0), fmtMem(0), fmtMem(500*mib*1.2))
	}
}

func TestAPodMapsToTheLongestMatchingWorkloadName(t *testing.T) {
	cs := []workloadContainer{container(func(c *workloadContainer) { c.Workload = "orders" }), container(nil)}
	u := aggregateUsage(cs, metrics{cpu: seriesSet{"app/orders-api-7c9d4-x2k/api": 0.4}})
	if g := u[ordersKey].CPUCores; g == nil || *g != 0.4 {
		t.Errorf("orders-api cpu = %v", g)
	}
	if _, ok := u["app/Deployment/orders/api"]; ok {
		t.Error("the shorter name took the pod")
	}
}

func TestUsageTakesTheBusiestReplicaNeverTheAverage(t *testing.T) {
	u := aggregateUsage([]workloadContainer{container(nil)}, metrics{cpu: seriesSet{"app/orders-api-1/api": 0.2, "app/orders-api-2/api": 0.9}})
	if g := u[ordersKey].CPUCores; g == nil || *g != 0.9 {
		t.Errorf("got %v", g)
	}
}

func rec(t *testing.T, c workloadContainer, u usage, hours float64) (tools.Rightsizing, tools.Recommendation) {
	t.Helper()
	out := buildRecommendations([]workloadContainer{c}, map[string]usage{ordersKey: u}, hours)
	return out, out.Recommendations[0]
}

func TestMemoryNearTheLimitIsOomRiskAndTheRecommendationRaisesIt(t *testing.T) {
	_, r := rec(t, container(nil), usage{MemBytes: f(500 * mib), CPUCores: f(0.4)}, 0)
	if !hasFlag(r.Flags, "oom_risk") || r.Recommended.MemoryLimit != "750Mi" || r.Recommended.MemoryRequest != "600Mi" {
		t.Errorf("%v %+v", r.Flags, r.Recommended)
	}
}

func TestOverProvisionedReportsSavingsTimesReplicas(t *testing.T) {
	c := container(func(c *workloadContainer) { c.CPURequest, c.MemRequest, c.MemLimit = f(1), f(1024*mib), f(2048*mib) })
	out, r := rec(t, c, usage{CPUCores: f(0.1), MemBytes: f(100 * mib)}, 0)
	if !hasFlag(r.Flags, "over_provisioned") || r.Recommended.CPURequest != "115m" {
		t.Errorf("%v %+v", r.Flags, r.Recommended)
	}
	if math.Abs(r.Savings.CPUCores-2.655) > 1e-9 || out.PotentialRequestSavings.CPU != "2655m" {
		t.Errorf("savings %v / %s", r.Savings.CPUCores, out.PotentialRequestSavings.CPU)
	}
}

func TestACPULimitIsRaisedWhenThrottlingNeverInvented(t *testing.T) {
	u := usage{CPUCores: f(0.6), ThrottleRatio: f(0.3)}
	_, th := rec(t, container(func(c *workloadContainer) { c.CPULimit = f(0.5) }), u, 0)
	if !hasFlag(th.Flags, "cpu_throttled") || th.Recommended.CPULimit != "1200m" || *th.Observed.CPUThrottlePct != 30 {
		t.Errorf("%v %+v %v", th.Flags, th.Recommended, *th.Observed.CPUThrottlePct)
	}
	_, no := rec(t, container(func(c *workloadContainer) { c.CPULimit = nil }), u, 0)
	if no.Recommended.CPULimit != "" || hasFlag(no.Flags, "cpu_throttled") {
		t.Errorf("%v %+v", no.Flags, no.Recommended)
	}
}

func TestNoMetricsMeansNoDataAndNoInventedRecommendation(t *testing.T) {
	out := buildRecommendations([]workloadContainer{container(nil)}, nil, 0)
	r := out.Recommendations[0]
	if strings.Join(r.Flags, ",") != "no_data" || r.Recommended != nil || out.Scanned.WithMetrics != 0 {
		t.Errorf("%+v", r)
	}
}

func TestNoRequestsIsFlaggedBeforeTheMerelyWasteful(t *testing.T) {
	fat := container(func(c *workloadContainer) { c.Workload, c.CPURequest, c.MemRequest = "fat", f(1), f(1024*mib) })
	bare := container(func(c *workloadContainer) {
		c.Workload, c.CPURequest, c.MemRequest, c.CPULimit, c.MemLimit = "bare", nil, nil, nil, nil
	})
	u := map[string]usage{
		"app/Deployment/fat/api":  {CPUCores: f(0.05), MemBytes: f(50 * mib)},
		"app/Deployment/bare/api": {CPUCores: f(0.05), MemBytes: f(50 * mib)},
	}
	out := buildRecommendations([]workloadContainer{fat, bare}, u, 0)
	if out.Recommendations[0].Workload != "bare" || !hasFlag(out.Recommendations[0].Flags, "no_requests") {
		t.Errorf("%+v", out.Recommendations[0])
	}
}

func usageOf(c workloadContainer, cpu float64) map[string]usage {
	return map[string]usage{c.Namespace + "/" + c.Kind + "/" + c.Workload + "/" + c.Container: {CPUCores: f(cpu), MemBytes: f(100 * mib)}}
}

func merge(a, b map[string]usage) map[string]usage {
	for k, v := range b {
		a[k] = v
	}
	return a
}

func TestWindowStringsConvertToHours(t *testing.T) {
	if windowHours("24h") != 24 || windowHours("7d") != 168 || windowHours("90m") != 1.5 {
		t.Error("windowHours")
	}
}

func TestAWorkloadDoingNothingForADayIsIdle(t *testing.T) {
	c := container(func(c *workloadContainer) { c.Replicas = 2 })
	out := buildRecommendations([]workloadContainer{c}, usageOf(c, 0.0005), 24)
	if !hasFlag(out.Recommendations[0].Flags, "idle") {
		t.Fatal(out.Recommendations[0].Flags)
	}
	want := tools.IdleWorkload{Key: "app/Deployment/orders-api", Kind: "Deployment", Namespace: "app", Workload: "orders-api", Replicas: 2, CPUP95Below: "2m"}
	if len(out.IdleWorkloads) != 1 || out.IdleWorkloads[0] != want {
		t.Errorf("%+v", out.IdleWorkloads)
	}
}

// An hour of quiet is not evidence: this flag is what would take a nightly-burst workload down.
func TestAShortWindowNeverProducesAnIdleVerdict(t *testing.T) {
	c := container(nil)
	for _, h := range []float64{0, 1, idleMinWindowHours - 1} {
		out := buildRecommendations([]workloadContainer{c}, usageOf(c, 0), h)
		if hasFlag(out.Recommendations[0].Flags, "idle") || len(out.IdleWorkloads) != 0 {
			t.Errorf("idle at %vh", h)
		}
	}
}

func TestAWorkloadServingRealTrafficIsNotIdle(t *testing.T) {
	c := container(nil)
	out := buildRecommendations([]workloadContainer{c}, usageOf(c, 0.05), 24)
	if hasFlag(out.Recommendations[0].Flags, "idle") || len(out.IdleWorkloads) != 0 {
		t.Error("idle")
	}
}

func TestAWorkloadAlreadyAtZeroIsNotAnIdleCandidate(t *testing.T) {
	c := container(func(c *workloadContainer) { c.Replicas = 0 })
	out := buildRecommendations([]workloadContainer{c}, usageOf(c, 0), 24)
	if hasFlag(out.Recommendations[0].Flags, "idle") || len(out.IdleWorkloads) != 0 {
		t.Error("idle")
	}
}

func TestAWorkloadIsIdleOnlyWhenEveryContainerIsMeasuredAndIdle(t *testing.T) {
	api := container(nil)
	side := container(func(c *workloadContainer) { c.Container = "sidecar" })
	both := buildRecommendations([]workloadContainer{api, side}, merge(usageOf(api, 0), usageOf(side, 0)), 24)
	if len(both.IdleWorkloads) != 1 {
		t.Errorf("both idle: %+v", both.IdleWorkloads)
	}
	busy := buildRecommendations([]workloadContainer{api, side}, merge(usageOf(api, 0), usageOf(side, 0.4)), 24)
	if len(busy.IdleWorkloads) != 0 {
		t.Error("one busy container did not save the workload")
	}
	half := buildRecommendations([]workloadContainer{api, side}, usageOf(api, 0), 24)
	if len(half.IdleWorkloads) != 0 {
		t.Error("an unmeasured container did not block the verdict")
	}
}

func TestAWorkloadWithNoMetricsAtAllIsNeverIdle(t *testing.T) {
	out := buildRecommendations([]workloadContainer{container(nil)}, nil, 24)
	if got := idleWorkloadsOf(out.Recommendations); len(got) != 0 || got == nil {
		t.Errorf("%#v", got)
	}
}

// Measured 2026-09-28: cAdvisor scraped by two jobs doubled every summed CPU figure.
func TestContainerUsageIsNotSummedAcrossTheSeriesThatCarryIt(t *testing.T) {
	q := usageQueries(`container!=""`, "24h")
	summed := regexp.MustCompile(`sum by \(namespace, pod, container\) \((rate|max_over_time)\(container_(cpu_usage|memory_working)`)
	for _, usage := range []string{q.cpu, q.mem} {
		if summed.MatchString(usage) || !strings.Contains(usage, "max by (namespace, pod, container)") {
			t.Error(usage)
		}
	}
}

func oomPodOf(name, limit string, current bool) oomPod {
	p := oomPod{Metadata: podMeta{Name: name, Namespace: "app"}}
	p.Spec.Containers = []oomContainer{{Name: "api", Resources: resources{Limits: map[string]string{"memory": limit}}}}
	st := oomStatus{Name: "api"}
	if current {
		st.State.Terminated = &terminated{Reason: "OOMKilled"}
	} else {
		st.LastState.Terminated = &terminated{Reason: "OOMKilled"}
	}
	p.Status.ContainerStatuses = []oomStatus{st}
	return p
}

// Bench A02, 2026-11-12: OOMKilled at 128Mi, a 24h peak of 92Mi, and a recommendation of 138Mi.
func TestAnOOMKilledContainerIsSizedFromTheLimitThatKilledIt(t *testing.T) {
	c := container(func(c *workloadContainer) { c.MemLimit, c.MemRequest = f(128*mib), f(64*mib) })
	marked := markOomKilled([]workloadContainer{c}, []oomPod{oomPodOf("orders-api-668f55f6d7-svhct", "128Mi", false)})
	if !marked[0].OOMKilled {
		t.Fatal("not marked")
	}
	_, r := rec(t, marked[0], usage{MemBytes: f(92 * mib), CPUCores: f(0.01)}, 0)
	if r.Flags[0] != "oom_killed" || r.Recommended.MemoryLimit != "228Mi" || !strings.Contains(r.Observed.MemoryNote, "OOMKilled at its 128Mi limit") {
		t.Errorf("%v %+v %q", r.Flags, r.Recommended, r.Observed.MemoryNote)
	}
}

func TestOnALargeLimitTheRatioIsTheBumpAndARealPeakStillWins(t *testing.T) {
	c := container(func(c *workloadContainer) { c.MemLimit, c.MemRequest, c.OOMKilled = f(1024*mib), f(512*mib), true })
	at := func(peak float64) string {
		_, r := rec(t, c, usage{MemBytes: f(peak * mib), CPUCores: f(0.1)}, 0)
		return r.Recommended.MemoryLimit
	}
	if at(700) != "1229Mi" || at(1000) != "1500Mi" {
		t.Errorf("%s %s", at(700), at(1000))
	}
}

func TestAContainerKilledBeforeItsFirstScrapeStillGetsALimitToRaiseTo(t *testing.T) {
	c := container(func(c *workloadContainer) { c.MemLimit, c.OOMKilled = f(128*mib), true })
	r := buildRecommendations([]workloadContainer{c}, nil, 0).Recommendations[0]
	if strings.Join(r.Flags, ",") != "oom_killed,no_data" || *r.Recommended != (tools.Recommended{MemoryLimit: "228Mi"}) {
		t.Errorf("%v %+v", r.Flags, r.Recommended)
	}
}

func TestAKillCountsForTheContainerItHappenedToAtALimitNoLowerThanTheCurrentOne(t *testing.T) {
	api := container(func(c *workloadContainer) { c.MemLimit = f(512 * mib) })
	side := container(func(c *workloadContainer) { c.Container, c.MemLimit = "sidecar", f(64*mib) })
	other := container(func(c *workloadContainer) { c.Workload, c.MemLimit = "orders", f(128*mib) })
	mark := func(pods ...oomPod) [3]bool {
		out := markOomKilled([]workloadContainer{api, side, other}, pods)
		return [3]bool{out[0].OOMKilled, out[1].OOMKilled, out[2].OOMKilled}
	}
	// `orders-api-...` belongs to orders-api, not to orders; the sidecar was not the one killed
	if mark(oomPodOf("orders-api-7c9d4-x2k", "512Mi", false)) != [3]bool{true, false, false} {
		t.Error("longest-prefix")
	}
	if mark(oomPodOf("orders-api-7c9d4-x2k", "512Mi", true)) != [3]bool{true, false, false} {
		t.Error("current termination")
	}
	// killed at 128Mi, limit since raised to 512Mi: says nothing about 512Mi
	if mark(oomPodOf("orders-api-7c9d4-x2k", "128Mi", false)) != [3]bool{} {
		t.Error("an old, lower kill marked the new limit")
	}
	same := []workloadContainer{api}
	pod := oomPod{Metadata: podMeta{Name: "orders-api-1", Namespace: "app"}, Status: oomPodStatus{ContainerStatuses: []oomStatus{{Name: "api"}}}}
	if got := markOomKilled(same, []oomPod{pod}); &got[0] != &same[0] {
		t.Error("no pod killed: the same slice should come back, nothing copied")
	}
}

func TestAContainerNeverKilledIsSizedExactlyAsBefore(t *testing.T) {
	c := container(func(c *workloadContainer) { c.MemLimit, c.MemRequest = f(128*mib), f(64*mib) })
	_, r := rec(t, c, usage{MemBytes: f(92 * mib), CPUCores: f(0.01)}, 0)
	if r.Recommended.MemoryLimit != "138Mi" || r.Observed.MemoryNote != "" || hasFlag(r.Flags, "oom_killed") {
		t.Errorf("%+v %v", r.Recommended, r.Flags)
	}
}

func TestAContainerTheKernelKeepsKillingIsNeverIdle(t *testing.T) {
	c := container(func(c *workloadContainer) { c.Replicas, c.MemLimit, c.OOMKilled = 1, f(128*mib), true })
	out := buildRecommendations([]workloadContainer{c}, usageOf(c, 0.0005), 24)
	if hasFlag(out.Recommendations[0].Flags, "idle") || len(out.IdleWorkloads) != 0 {
		t.Error("idle")
	}
}

// Brief: killed at a 128Mi limit, peak 120Mi -> the limit is sized from the LIMIT:
// max(peak*1.5, limit*1.2, limit+100Mi).
func TestOOMKilledSizedFromLimit(t *testing.T) {
	limit, peak := 128.0*mib, 120.0*mib
	c := container(func(c *workloadContainer) { c.MemLimit, c.MemRequest, c.OOMKilled = f(limit), f(64*mib), true })
	_, r := rec(t, c, usage{MemBytes: f(peak), CPUCores: f(0.01)}, 0)
	if !hasFlag(r.Flags, tools.FlagOOMKilled) {
		t.Errorf("flags %v", r.Flags)
	}
	want := fmtMem(math.Max(peak*1.5, math.Max(limit*1.2, limit+100*mib)))
	if r.Recommended.MemoryLimit != want || want != "228Mi" {
		t.Errorf("memoryLimit %q, want %q", r.Recommended.MemoryLimit, want)
	}
}

// The agent's recommendationRows() reads the array AFTER the "recommendations" key and its
// quarantine gate needs idleWorkloads (last, so head-and-tail compaction never drops it).
func TestRightsizingKeyOrder(t *testing.T) {
	c := container(func(c *workloadContainer) { c.Replicas = 1 })
	out := buildRecommendations([]workloadContainer{c}, usageOf(c, 0.0005), 24)
	b, err := response.Marshal(result{Window: "24h", Rightsizing: out, Method: "m"})
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	order := []string{`"window":`, `"scanned":`, `"potentialRequestSavings":`, `"recommendationsTotal":`, `"recommendations":[`, `"idleWorkloads":[`, `"method":`}
	at := -1
	for _, k := range order {
		i := strings.Index(s, k)
		if i <= at {
			t.Fatalf("%s out of order in %s", k, s)
		}
		at = i
	}
	if !strings.Contains(s, `"idleWorkloads":[{"key":"app/Deployment/orders-api",`) {
		t.Errorf("idle key format: %s", s)
	}
}

// Producers must never emit null for a slice the agent parses as an array.
func TestEmptyRightsizingSlicesAreArraysNotNull(t *testing.T) {
	b, _ := response.Marshal(buildRecommendations(nil, nil, 24))
	for _, want := range []string{`"recommendations":[]`, `"idleWorkloads":[]`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("%s missing in %s", want, b)
		}
	}
}

// The mock Prometheus matches by substring, so these pin the full PromQL (derived from the TS
// handlers with tsx): a changed window or a dropped `> 0` must fail here.
func TestUsageQueriesAreTheTypeScriptOnes(t *testing.T) {
	q := usageQueries(`container!="",container!="POD",namespace="sample-apps"`, "24h")
	want := queries{
		cpu:      `quantile_over_time(0.95, max by (namespace, pod, container) (rate(container_cpu_usage_seconds_total{container!="",container!="POD",namespace="sample-apps"}[5m]))[24h:5m])`,
		mem:      `max by (namespace, pod, container) (max_over_time(container_memory_working_set_bytes{container!="",container!="POD",namespace="sample-apps"}[24h]))`,
		throttle: `sum by (namespace, pod, container) (rate(container_cpu_cfs_throttled_periods_total{container!="",container!="POD",namespace="sample-apps"}[24h])) / sum by (namespace, pod, container) (rate(container_cpu_cfs_periods_total{container!="",container!="POD",namespace="sample-apps"}[24h]) > 0)`,
	}
	if q != want {
		t.Errorf("got %+v", q)
	}
}
