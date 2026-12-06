package capacity

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
)

// The slice of each kind the scan reads, decoded from the wire (managedFields and the rest are never kept).

type templated struct { // Deployment, StatefulSet, DaemonSet, Job
	Metadata objMeta `json:"metadata"`
	Spec     struct {
		Replicas *int `json:"replicas"`
		Template struct {
			Spec corev1.PodSpec `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
	Status struct {
		DesiredNumberScheduled *int `json:"desiredNumberScheduled"`
	} `json:"status"`
}

type podObj struct {
	Metadata objMeta        `json:"metadata"`
	Spec     corev1.PodSpec `json:"spec"`
}

type cronObj struct {
	Metadata objMeta `json:"metadata"`
	Spec     struct {
		JobTemplate struct {
			Spec struct {
				Template struct {
					Spec corev1.PodSpec `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
		} `json:"jobTemplate"`
	} `json:"spec"`
}

type cmObj struct {
	Metadata objMeta `json:"metadata"`
}

type secretObj struct {
	Metadata objMeta `json:"metadata"`
	Type     string  `json:"type"`
}

type pvcObj struct {
	Metadata objMeta `json:"metadata"`
	Spec     struct {
		Resources resources `json:"resources"`
	} `json:"spec"`
	Status struct {
		Phase    string            `json:"phase"`
		Capacity map[string]string `json:"capacity"`
	} `json:"status"`
}

type nameRef struct {
	Name string `json:"name"`
}

type saObj struct {
	Metadata         objMeta   `json:"metadata"`
	Secrets          []nameRef `json:"secrets"`
	ImagePullSecrets []nameRef `json:"imagePullSecrets"`
}

type svcObj struct {
	Metadata objMeta `json:"metadata"`
	Spec     struct {
		Type string `json:"type"`
	} `json:"spec"`
}

type epObj struct {
	Metadata objMeta `json:"metadata"`
	Subsets  []struct {
		Addresses         []struct{} `json:"addresses"`
		NotReadyAddresses []struct{} `json:"notReadyAddresses"`
	} `json:"subsets"`
}

type ingObj struct {
	Metadata objMeta `json:"metadata"`
	Spec     struct {
		TLS []struct {
			SecretName string `json:"secretName"`
		} `json:"tls"`
	} `json:"spec"`
}

type cluster struct {
	pods                         listed[podObj]
	deploys, sets, daemons, jobs listed[templated]
	cronjobs                     listed[cronObj]
	cms                          listed[cmObj]
	secrets                      listed[secretObj]
	pvcs                         listed[pvcObj]
	sas                          listed[saObj]
	svcs                         listed[svcObj]
	eps                          listed[epObj]
	ingresses                    listed[ingObj]
}

func (o *cluster) complete() bool {
	for _, c := range []bool{o.pods.complete, o.deploys.complete, o.sets.complete, o.daemons.complete, o.jobs.complete, o.cronjobs.complete,
		o.cms.complete, o.secrets.complete, o.pvcs.complete, o.sas.complete, o.svcs.complete, o.eps.complete, o.ingresses.complete} {
		if !c {
			return false
		}
	}
	return true
}

func fetch[T any](ctx context.Context, kc kubernetes.Interface, dst *listed[T], path string) func() error {
	return func() (err error) { *dst, err = listAll[T](ctx, kc, path, nil); return }
}

// readCluster lists everything cluster-wide, then the caller filters in memory: one code path
// instead of two, and the namespaced case is a filter rather than a second set of call sites.
func readCluster(ctx context.Context, kc kubernetes.Interface) (*cluster, error) {
	o := &cluster{}
	err := parallel(
		fetch(ctx, kc, &o.pods, "/api/v1/pods"),
		fetch(ctx, kc, &o.deploys, "/apis/apps/v1/deployments"),
		fetch(ctx, kc, &o.sets, "/apis/apps/v1/statefulsets"),
		fetch(ctx, kc, &o.daemons, "/apis/apps/v1/daemonsets"),
		fetch(ctx, kc, &o.jobs, "/apis/batch/v1/jobs"),
		fetch(ctx, kc, &o.cronjobs, "/apis/batch/v1/cronjobs"),
		fetch(ctx, kc, &o.cms, "/api/v1/configmaps"),
		fetch(ctx, kc, &o.secrets, "/api/v1/secrets"),
		fetch(ctx, kc, &o.pvcs, "/api/v1/persistentvolumeclaims"),
		fetch(ctx, kc, &o.sas, "/api/v1/serviceaccounts"),
		fetch(ctx, kc, &o.svcs, "/api/v1/services"),
		fetch(ctx, kc, &o.eps, "/api/v1/endpoints"),
		fetch(ctx, kc, &o.ingresses, "/apis/networking.k8s.io/v1/ingresses"),
	)
	return o, err
}
