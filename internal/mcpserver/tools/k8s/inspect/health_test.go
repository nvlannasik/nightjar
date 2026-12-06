package inspect

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s/k8stest"
)

var healthNow = time.Date(2026, 8, 8, 10, 0, 0, 0, time.UTC)

func status(ready bool, restarts int32) corev1.ContainerStatus {
	return corev1.ContainerStatus{Ready: ready, RestartCount: restarts}
}

func waiting(s corev1.ContainerStatus, reason string) corev1.ContainerStatus {
	s.State.Waiting = &corev1.ContainerStateWaiting{Reason: reason}
	return s
}

func lastTerminated(s corev1.ContainerStatus, reason string, at time.Time) corev1.ContainerStatus {
	s.LastTerminationState.Terminated = &corev1.ContainerStateTerminated{Reason: reason, FinishedAt: metav1.NewTime(at)}
	return s
}

func healthPod(ns, name string, phase corev1.PodPhase, cs ...corev1.ContainerStatus) corev1.Pod {
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec:       corev1.PodSpec{NodeName: "node-1"},
		Status:     corev1.PodStatus{Phase: phase, ContainerStatuses: cs},
	}
}

func okPod(ns, name string) corev1.Pod {
	return healthPod(ns, name, corev1.PodRunning, status(true, 0))
}

func shape(pods ...corev1.Pod) clusterHealth { return shapeClusterHealth(pods, true, 60, healthNow) }

func TestCrashLoopPodIsRunningReadinessFindsIt(t *testing.T) {
	out := shape(healthPod("dev-auth", "api-1", corev1.PodRunning, waiting(status(false, 7), "CrashLoopBackOff")), okPod("dev-auth", "api-2"))
	if out.Summary.Running != 2 || out.Summary.NotReady != 1 || out.UnhealthyTotal != 1 {
		t.Fatalf("summary %+v total %d", out.Summary, out.UnhealthyTotal)
	}
	if u := out.Unhealthy[0]; u.Name != "api-1" || u.Reason != "CrashLoopBackOff" || u.Restarts != 7 {
		t.Errorf("row %+v", u)
	}
}

func TestCompletedJobPodIsCountedNeverReportedAsFault(t *testing.T) {
	p := healthPod("default", "backup", corev1.PodSucceeded, status(false, 0))
	p.Status.ContainerStatuses[0].State.Terminated = &corev1.ContainerStateTerminated{Reason: "Completed"}
	out := shape(p)
	if out.Summary.Succeeded != 1 || out.Summary.NotReady != 0 || out.UnhealthyTotal != 0 {
		t.Errorf("%+v %d", out.Summary, out.UnhealthyTotal)
	}
}

func TestScannedProvesCoverage(t *testing.T) {
	out := shape(okPod("a", "p"), okPod("b", "p"), okPod("b", "q"))
	if want := (healthScanned{3, 2, true}); out.Scanned != want {
		t.Errorf("%+v", out.Scanned)
	}
}

func TestCompleteFalseSurvivesToTheCaller(t *testing.T) {
	out := shapeClusterHealth([]corev1.Pod{okPod("default", "p")}, false, 60, healthNow)
	if out.Scanned.Complete || out.UnhealthyTotal != 0 {
		t.Errorf("%+v", out)
	}
}

func TestReasonPrefersARealFaultOverATransientWaitingState(t *testing.T) {
	out := shape(healthPod("default", "multi", corev1.PodPending,
		waiting(status(false, 0), "PodInitializing"), waiting(status(false, 0), "ImagePullBackOff")))
	if r := out.Unhealthy[0].Reason; r != "ImagePullBackOff" {
		t.Errorf("reason %q", r)
	}
}

func TestATransientReasonIsStillReportedWhenThereIsNothingBetter(t *testing.T) {
	out := shape(healthPod("default", "stuck", corev1.PodPending, waiting(status(false, 0), "ContainerCreating")))
	if r := out.Unhealthy[0].Reason; r != "ContainerCreating" {
		t.Errorf("reason %q", r)
	}
}

func TestOOMKilledIsReadFromTheLastTerminationNotTheWaitingState(t *testing.T) {
	both := lastTerminated(waiting(status(false, 3), "CrashLoopBackOff"), "OOMKilled", healthNow)
	if r := shape(healthPod("default", "hungry", corev1.PodRunning, both)).Unhealthy[0].Reason; r != "CrashLoopBackOff" {
		t.Errorf("waiting wins when both exist, got %q", r) // it is the current state
	}
	only := lastTerminated(status(false, 3), "OOMKilled", healthNow)
	if r := shape(healthPod("default", "hungry", corev1.PodRunning, only)).Unhealthy[0].Reason; r != "OOMKilled" {
		t.Errorf("got %q", r)
	}
}

func TestReadyPodThatRestartedInsideTheWindowIsFlaggedNotUnhealthy(t *testing.T) {
	p := healthPod("default", "flapping", corev1.PodRunning, lastTerminated(status(true, 2), "Error", healthNow.Add(-5*time.Minute)))
	out := shape(p)
	if out.UnhealthyTotal != 0 || out.RestartedTotal != 1 || out.Restarted[0].Name != "flapping" {
		t.Errorf("%+v", out)
	}
	if got := out.Restarted[0].LastRestart; got != "2026-08-08T09:55:00.000Z" {
		t.Errorf("lastRestart %q", got)
	}
}

func TestRestartOlderThanTheWindowIsNotReported(t *testing.T) {
	p := healthPod("default", "settled", corev1.PodRunning, lastTerminated(status(true, 2), "Error", healthNow.Add(-6*time.Hour)))
	if out := shape(p); out.UnhealthyTotal != 0 || out.RestartedTotal != 0 {
		t.Errorf("%+v", out)
	}
}

func TestTerminatingPodsAreMarkedAndSortedLast(t *testing.T) {
	old := healthPod("web", "old-replica", corev1.PodRunning, status(false, 0))
	deleted := metav1.NewTime(healthNow)
	old.DeletionTimestamp = &deleted
	out := shape(old, healthPod("default", "broken", corev1.PodFailed, status(false, 0)))
	if out.UnhealthyTotal != 2 || out.Unhealthy[0].Name != "broken" || out.Unhealthy[0].Terminating || !out.Unhealthy[1].Terminating {
		t.Errorf("%+v", out.Unhealthy)
	}
}

func TestListsAreCappedButTheTotalsNeverAre(t *testing.T) {
	var many []corev1.Pod
	for i := range 120 {
		many = append(many, healthPod("default", fmt.Sprintf("bad-%d", i), corev1.PodFailed, status(false, 0)))
	}
	if out := shape(many...); out.UnhealthyTotal != 120 || len(out.Unhealthy) != 50 {
		t.Errorf("total %d len %d", out.UnhealthyTotal, len(out.Unhealthy))
	}
}

func TestAPodReportingNoContainerStatusesIsNotSilentlyHealthy(t *testing.T) {
	out := shape(healthPod("default", "blank", corev1.PodRunning))
	if out.Summary.NotReady != 1 || out.UnhealthyTotal != 1 {
		t.Errorf("%+v", out)
	}
}

func TestAnAllGreenClusterReportsEmptyListsNotAnEmptyAnswer(t *testing.T) {
	out := shape(okPod("a", "p"), okPod("b", "p"))
	if out.Unhealthy == nil || out.Restarted == nil || len(out.Unhealthy) != 0 || len(out.Restarted) != 0 ||
		out.Summary.Running != 2 || out.Scanned.Namespaces != 2 || !out.Scanned.Complete {
		t.Errorf("%+v", out)
	}
}

// The scan ceiling: a pager that never runs out stops at MAX_PODS_SCANNED and says it is partial.
func TestScanPodsStopsAtTheCeilingAndSaysPartial(t *testing.T) {
	calls := 0
	pods, complete, err := scanPods(context.Background(), func(_ context.Context, cont string) (*corev1.PodList, error) {
		calls++
		l := &corev1.PodList{Items: make([]corev1.Pod, pageLimit)}
		l.Continue = fmt.Sprint("t", calls)
		return l, nil
	})
	if err != nil || complete || len(pods) != maxPodsScanned || calls != maxPodsScanned/pageLimit {
		t.Errorf("pods %d complete %v calls %d err %v", len(pods), complete, calls, err)
	}
}

func TestScanPodsFollowsContinueToTheEnd(t *testing.T) {
	var seen []string
	pods, complete, _ := scanPods(context.Background(), func(_ context.Context, cont string) (*corev1.PodList, error) {
		seen = append(seen, cont)
		l := &corev1.PodList{Items: []corev1.Pod{okPod("a", cont)}}
		if cont == "" {
			l.Continue = "next"
		}
		return l, nil
	})
	if !complete || len(pods) != 2 || !reflect.DeepEqual(seen, []string{"", "next"}) {
		t.Errorf("%v %v %d", seen, complete, len(pods))
	}
}

func TestJSRoundRoundsHalvesUp(t *testing.T) {
	for in, want := range map[float64]float64{1.5: 2, 0.5: 1, 2.4: 2, 60: 60} {
		if got := jsRound(in); got != want {
			t.Errorf("round(%v) = %v", in, got)
		}
	}
}

func TestNewToolsRefuseInvalidArgumentsBeforeAnyRead(t *testing.T) {
	rows := []struct{ tool, args, want string }{
		{"k8s_cluster_health", `{"restart_window_minutes":0}`, "restart_window_minutes: Too small: expected number to be >0"},
		{"k8s_correlate_pods", `{"namespace":"Not_A_Namespace"}`, "namespace: Invalid string: must match pattern ^[a-z0-9]([a-z0-9-]*[a-z0-9])?$"},
		{"k8s_correlate_pods", `{"namespace":"ok","pods":[""]}`, "pods.0: Too small: expected string to have >=1 characters"},
		{"k8s_find_by_name", `{"name":"Upper"}`, "name: must be a Kubernetes object name: lowercase letters, digits, '-' and '.'"},
		{"k8s_change_timeline", `{"sinceHours":0}`, "sinceHours: Too small: expected number to be >=1"},
		{"k8s_get_custom_resources", `{"group":"","version":"v1","plural":"x"}`, "group: Too small: expected string to have >=1 characters"},
	}
	for _, r := range rows {
		if got := k8stest.CallRaw(t, Tools, r.tool, r.args); !strings.HasSuffix(got, r.want) {
			t.Errorf("%s %s: got %q", r.tool, r.args, got)
		}
	}
}
