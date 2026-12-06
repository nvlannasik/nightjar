package inspect

import (
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func facts(reason string, f ...string) podFacts {
	set := factSet{}
	for _, v := range f {
		set[v] = struct{}{}
	}
	return podFacts{name: "p", facts: set, reason: reason}
}

func TestTheAttributeOnlyTheBrokenPodsHaveIsWhatSurfaces(t *testing.T) {
	all := []string{"node=w1", "image=orders:v2", "configMap=app-config", "env=DATABASE_URL"}
	broken := []podFacts{facts("CrashLoopBackOff", all...), facts("CrashLoopBackOff", all...), facts("CrashLoopBackOff", all...)}
	healthy := []podFacts{facts("", "node=w1", "image=orders:v2"), facts("", "node=w2", "image=orders:v2")}
	out := correlate(broken, healthy)
	if want := []string{"configMap=app-config", "env=DATABASE_URL"}; !reflect.DeepEqual(out.UniqueToBroken, want) {
		t.Errorf("unique %v", out.UniqueToBroken)
	}
	if !contains(out.SharedWithHealthy, "image=orders:v2") { // the noise the verdict tells the reader to skip
		t.Errorf("shared %v", out.SharedWithHealthy)
	}
	if !reflect.DeepEqual(out.Reasons.keys, []string{"CrashLoopBackOff"}) || out.Reasons.n["CrashLoopBackOff"] != 3 {
		t.Errorf("reasons %+v", out.Reasons)
	}
	if !strings.Contains(out.Verdict, "share 2 attribute(s) that NO healthy pod") {
		t.Errorf("verdict %q", out.Verdict)
	}
}

func TestNothingUniqueIsARealAnswerNotAnEmptyOne(t *testing.T) {
	out := correlate([]podFacts{facts("", "node=w1"), facts("", "node=w1")}, []podFacts{facts("", "node=w1")})
	if len(out.UniqueToBroken) != 0 || !strings.Contains(out.Verdict, "single shared cause is unlikely") ||
		!strings.Contains(out.Verdict, "node pressure, an upstream dependency, a recent deploy") {
		t.Errorf("%+v", out)
	}
}

// Caught by the TypeScript test: the branch order had unique.length > 0 first, so a namespace
// where EVERY pod is broken reported all of its shared attributes as unique, which is vacuously
// true and reads as a finding.
func TestWithNoControlGroupNothingIsSingledOut(t *testing.T) {
	out := correlate([]podFacts{facts("", "x=1"), facts("", "x=1")}, nil)
	if len(out.UniqueToBroken) != 0 || out.UniqueToBroken == nil || !strings.Contains(out.Verdict, "NO healthy pod in this namespace to compare against") {
		t.Errorf("%+v", out)
	}
}

func TestOneBrokenPodSaysThereIsNothingToCorrelate(t *testing.T) {
	out := correlate([]podFacts{facts("", "node=w1")}, []podFacts{facts("", "node=w2")})
	if !strings.Contains(out.Verdict, "nothing to correlate") {
		t.Errorf("%q", out.Verdict)
	}
}

func TestAFieldThatVariesInsideTheBrokenSetIsReportedByNameOnly(t *testing.T) {
	out := correlate([]podFacts{facts("", "node=w1", "configMap=app-config"), facts("", "node=w2", "configMap=app-config")}, nil)
	if !reflect.DeepEqual(out.VaryingFields, []string{"node"}) {
		t.Errorf("%v", out.VaryingFields)
	}
	for _, f := range out.UniqueToBroken {
		if strings.HasPrefix(f, "node=") {
			t.Errorf("node in unique: %v", out.UniqueToBroken)
		}
	}
}

func TestFactsComeFromEveryPlaceAReferenceHidesAndEnvValuesAreNeverIncluded(t *testing.T) {
	p := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "p", OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "api-7c9"}}},
		Spec: corev1.PodSpec{
			NodeName: "w1", ServiceAccountName: "runner",
			ImagePullSecrets: []corev1.LocalObjectReference{{Name: "regcred"}},
			Volumes: []corev1.Volume{{VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
				Sources: []corev1.VolumeProjection{{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "ca"}}}}}}}},
			Containers: []corev1.Container{{
				Name: "api", Image: "orders:v2",
				EnvFrom: []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "app-config"}}}},
				Env: []corev1.EnvVar{{Name: "DATABASE_URL", Value: "postgres://x", ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "db-creds"}}}}},
			}},
		},
	}
	f := factsOf(&p)
	for _, want := range []string{"node=w1", "serviceAccount=runner", "secret=regcred", "configMap=ca", "configMap=app-config", "secret=db-creds", "image=orders:v2", "env=DATABASE_URL", "ownerKind=ReplicaSet"} {
		if _, ok := f[want]; !ok {
			t.Errorf("missing %s in %v", want, f)
		}
	}
	for v := range f { // the name identifies the shared input; the value could be a credential
		if strings.Contains(v, "postgres://") {
			t.Errorf("value in %s", v)
		}
	}
}
