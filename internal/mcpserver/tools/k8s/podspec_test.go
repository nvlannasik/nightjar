package k8s

import (
	"reflect"
	"sort"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func sorted(m map[string]struct{}) []string {
	out := []string{}
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestRefsOfSpecFindsEveryHidingPlace(t *testing.T) {
	spec := corev1.PodSpec{
		ServiceAccountName: "sa",
		Volumes: []corev1.Volume{
			{VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "cm-vol"}}}},
			{VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "sec-vol"}}},
			{VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "pvc"}}},
			{VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{
				{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "cm-proj"}}},
				{Secret: &corev1.SecretProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "sec-proj"}}}}}}},
		},
		ImagePullSecrets: []corev1.LocalObjectReference{{Name: "pull"}},
		InitContainers:   []corev1.Container{{EnvFrom: []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "cm-envfrom"}}}}}},
		Containers: []corev1.Container{{
			EnvFrom: []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "sec-envfrom"}}}},
			Env: []corev1.EnvVar{
				{ValueFrom: &corev1.EnvVarSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "cm-key"}}}},
				{ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "sec-key"}}}},
				{Name: "plain", Value: "x"}}}},
	}
	r := RefsOfSpec(spec)
	if got := sorted(r.ConfigMaps); !reflect.DeepEqual(got, []string{"cm-envfrom", "cm-key", "cm-proj", "cm-vol"}) {
		t.Errorf("configmaps %v", got)
	}
	if got := sorted(r.Secrets); !reflect.DeepEqual(got, []string{"pull", "sec-envfrom", "sec-key", "sec-proj", "sec-vol"}) {
		t.Errorf("secrets %v", got)
	}
	if got := sorted(r.PVCs); !reflect.DeepEqual(got, []string{"pvc"}) || r.ServiceAccount != "sa" {
		t.Errorf("pvcs %v sa %q", got, r.ServiceAccount)
	}
	// the deprecated field is the fallback
	if got := RefsOfSpec(corev1.PodSpec{DeprecatedServiceAccount: "old"}).ServiceAccount; got != "old" {
		t.Errorf("fallback sa %q", got)
	}
	if n := len(ContainersOf(spec)); n != 2 {
		t.Errorf("containers %d", n)
	}
}
