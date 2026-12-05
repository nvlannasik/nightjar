package k8s

import corev1 "k8s.io/api/core/v1"

// SpecRefs is what a pod spec REFERS TO, by name (a pod can only reference objects of its own
// namespace). One walker for the tools that ask opposite questions of it ("does anything point at
// this object" and "do these pods point at the same one"): a reference hides in a projected
// volume, an envFrom, a single env valueFrom, an imagePullSecret, and missing one is what makes an
// unused scan recommend deleting live config.
type SpecRefs struct {
	ConfigMaps, Secrets, PVCs map[string]struct{}
	ServiceAccount            string
}

// ContainersOf is the init containers then the containers.
func ContainersOf(spec corev1.PodSpec) []corev1.Container {
	return append(append([]corev1.Container{}, spec.InitContainers...), spec.Containers...)
}

func add(set map[string]struct{}, name string) {
	if name != "" {
		set[name] = struct{}{}
	}
}

func (r SpecRefs) volumes(vols []corev1.Volume) {
	for _, v := range vols {
		if v.ConfigMap != nil {
			add(r.ConfigMaps, v.ConfigMap.Name)
		}
		if v.Secret != nil {
			add(r.Secrets, v.Secret.SecretName)
		}
		if v.PersistentVolumeClaim != nil {
			add(r.PVCs, v.PersistentVolumeClaim.ClaimName)
		}
		if v.Projected == nil { // where the interesting ConfigMaps hide once a service-account token is mounted beside them
			continue
		}
		for _, s := range v.Projected.Sources {
			if s.ConfigMap != nil {
				add(r.ConfigMaps, s.ConfigMap.Name)
			}
			if s.Secret != nil {
				add(r.Secrets, s.Secret.Name)
			}
		}
	}
}

func (r SpecRefs) container(c corev1.Container) {
	for _, e := range c.EnvFrom {
		if e.ConfigMapRef != nil {
			add(r.ConfigMaps, e.ConfigMapRef.Name)
		}
		if e.SecretRef != nil {
			add(r.Secrets, e.SecretRef.Name)
		}
	}
	for _, e := range c.Env {
		if e.ValueFrom == nil {
			continue
		}
		if e.ValueFrom.ConfigMapKeyRef != nil {
			add(r.ConfigMaps, e.ValueFrom.ConfigMapKeyRef.Name)
		}
		if e.ValueFrom.SecretKeyRef != nil {
			add(r.Secrets, e.ValueFrom.SecretKeyRef.Name)
		}
	}
}

// RefsOfSpec is refsOfSpec.
func RefsOfSpec(spec corev1.PodSpec) SpecRefs {
	r := SpecRefs{ConfigMaps: map[string]struct{}{}, Secrets: map[string]struct{}{}, PVCs: map[string]struct{}{}, ServiceAccount: spec.ServiceAccountName}
	if r.ServiceAccount == "" {
		r.ServiceAccount = spec.DeprecatedServiceAccount
	}
	r.volumes(spec.Volumes)
	for _, ps := range spec.ImagePullSecrets {
		add(r.Secrets, ps.Name)
	}
	for _, c := range ContainersOf(spec) {
		r.container(c)
	}
	return r
}
