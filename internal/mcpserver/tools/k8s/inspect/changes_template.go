package inspect

import (
	"bytes"
	"encoding/json"

	corev1 "k8s.io/api/core/v1"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// A pod template as the timeline reads it. A ReplicaSet's comes back from client-node as a typed
// model (a probe prints with its keys in the model's order); a ControllerRevision's is
// `data: any`, plain JSON in the API's order. typed says which.

type wireTemplate struct {
	Metadata struct {
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
	Spec struct {
		Containers []wireContainer `json:"containers"`
		Volumes    []struct {
			ConfigMap *struct {
				Name string `json:"name"`
			} `json:"configMap"`
			Projected *struct {
				Sources []struct {
					ConfigMap *struct {
						Name string `json:"name"`
					} `json:"configMap"`
				} `json:"sources"`
			} `json:"projected"`
		} `json:"volumes"`
	} `json:"spec"`
}

type wireContainer struct {
	Name    string          `json:"name"`
	Image   *string         `json:"image"`
	Command json.RawMessage `json:"command"`
	Args    json.RawMessage `json:"args"`
	Env     []struct {
		Name      string  `json:"name"`
		Value     *string `json:"value"`
		ValueFrom *struct {
			SecretKeyRef    *wireKeyRef `json:"secretKeyRef"`
			ConfigMapKeyRef *wireKeyRef `json:"configMapKeyRef"`
			FieldRef        *struct {
				FieldPath *string `json:"fieldPath"`
			} `json:"fieldRef"`
		} `json:"valueFrom"`
	} `json:"env"`
	EnvFrom []struct {
		ConfigMapRef *struct {
			Name string `json:"name"`
		} `json:"configMapRef"`
	} `json:"envFrom"`
	Resources struct {
		Requests map[string]json.RawMessage `json:"requests"`
		Limits   map[string]json.RawMessage `json:"limits"`
	} `json:"resources"`
	ReadinessProbe json.RawMessage `json:"readinessProbe"`
	LivenessProbe  json.RawMessage `json:"livenessProbe"`
}

type wireKeyRef struct {
	Name *string `json:"name"`
	Key  *string `json:"key"`
}

// jsonOf is json(v): JSON.stringify of a value, nil for undefined.
func jsonOf(raw json.RawMessage, typed bool, probe bool) *string {
	if len(raw) == 0 {
		return nil
	}
	if bytes.Equal(raw, []byte("null")) {
		if typed { // a model has no null to print: undefined
			return nil
		}
		s := "null"
		return &s
	}
	var out []byte
	var err error
	if typed && probe {
		var p corev1.Probe
		if err = json.Unmarshal(raw, &p); err == nil {
			out, err = k8s.ModelJSON(&p, raw)
		}
	} else {
		var n json.RawMessage
		n, err = mcpserver.Normalize(raw)
		out = n
	}
	if err != nil {
		return nil
	}
	s := string(out)
	return &s
}

// quantities reads a requests/limits map; a value is a string on the wire.
func quantities(m map[string]json.RawMessage) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		var s string
		if json.Unmarshal(v, &s) != nil {
			s = string(v)
		}
		out[k] = s
	}
	return out
}

func parseTemplate(raw json.RawMessage, typed bool) podTemplate {
	var w wireTemplate
	_ = json.Unmarshal(raw, &w) // a template that does not parse reads as an empty one
	t := podTemplate{annotations: w.Metadata.Annotations}
	for _, c := range w.Spec.Containers {
		tc, cms := parseContainer(c, typed)
		t.containers = append(t.containers, tc)
		t.configMaps = append(t.configMaps, cms...)
	}
	for _, v := range w.Spec.Volumes {
		if v.ConfigMap != nil && v.ConfigMap.Name != "" {
			t.configMaps = append(t.configMaps, v.ConfigMap.Name)
		}
		if v.Projected == nil {
			continue
		}
		for _, s := range v.Projected.Sources {
			if s.ConfigMap != nil && s.ConfigMap.Name != "" {
				t.configMaps = append(t.configMaps, s.ConfigMap.Name)
			}
		}
	}
	return t
}

// parseContainer is the container the diff reads, and the ConfigMap names it references.
func parseContainer(c wireContainer, typed bool) (tmplContainer, []string) {
	tc := tmplContainer{name: c.Name, image: c.Image,
		command: jsonOf(c.Command, typed, false), args: jsonOf(c.Args, typed, false),
		requests: quantities(c.Resources.Requests), limits: quantities(c.Resources.Limits),
		readiness: jsonOf(c.ReadinessProbe, typed, true), liveness: jsonOf(c.LivenessProbe, typed, true)}
	var cms []string
	for _, e := range c.Env {
		te := tmplEnv{name: e.Name, value: e.Value}
		if f := e.ValueFrom; f != nil {
			cms = append(cms, te.fromSource(f.SecretKeyRef, f.ConfigMapKeyRef)...)
			if f.FieldRef != nil {
				te.fieldRef, te.fieldPath = true, f.FieldRef.FieldPath
			}
		}
		tc.env = append(tc.env, te)
	}
	for _, f := range c.EnvFrom {
		if f.ConfigMapRef != nil && f.ConfigMapRef.Name != "" {
			cms = append(cms, f.ConfigMapRef.Name)
		}
	}
	return tc, cms
}

// fromSource records the secret / ConfigMap reference and returns the ConfigMap name it names.
func (te *tmplEnv) fromSource(secret, cm *wireKeyRef) []string {
	if secret != nil {
		te.secretRef = &[2]*string{secret.Name, secret.Key}
	}
	if cm == nil {
		return nil
	}
	te.configRef = &[2]*string{cm.Name, cm.Key}
	if cm.Name != nil && *cm.Name != "" {
		return []string{*cm.Name}
	}
	return nil
}
