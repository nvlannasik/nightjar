package list

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// pvcRow: Pending = no volume bound yet (check the StorageClass provisioner).
type pvcRow struct {
	Name         string                              `json:"name"`
	Namespace    string                              `json:"namespace"`
	Status       corev1.PersistentVolumeClaimPhase   `json:"status,omitempty"`
	Capacity     *string                             `json:"capacity,omitempty"`
	StorageClass *string                             `json:"storageClass,omitempty"`
	AccessModes  []corev1.PersistentVolumeAccessMode `json:"accessModes,omitempty"`
	Age          *mcpserver.JSTime                   `json:"age,omitempty"`
}

// pvRow is cluster-scoped: the phase (Failed/Released = trouble, Available = unclaimed) and the
// claim it is bound to (null when none).
type pvRow struct {
	Name          string                               `json:"name"`
	Status        corev1.PersistentVolumePhase         `json:"status,omitempty"`
	Capacity      *string                              `json:"capacity,omitempty"`
	StorageClass  string                               `json:"storageClass,omitempty"`
	ReclaimPolicy corev1.PersistentVolumeReclaimPolicy `json:"reclaimPolicy,omitempty"`
	Claim         *string                              `json:"claim"`
	AccessModes   []corev1.PersistentVolumeAccessMode  `json:"accessModes,omitempty"`
	Age           *mcpserver.JSTime                    `json:"age,omitempty"`
}

// storageClassRow: the provisioner and default flag; a PVC stuck Pending often means no default
// class or a broken provisioner.
type storageClassRow struct {
	Name              string                                `json:"name"`
	Provisioner       string                                `json:"provisioner"`
	Default           bool                                  `json:"default"`
	ReclaimPolicy     *corev1.PersistentVolumeReclaimPolicy `json:"reclaimPolicy,omitempty"`
	VolumeBindingMode *storagev1.VolumeBindingMode          `json:"volumeBindingMode,omitempty"`
}

// storageOf is `capacity?.storage` as the string client-node kept.
func storageOf(r corev1.ResourceList) *string {
	q, ok := r[corev1.ResourceStorage]
	if !ok {
		return nil
	}
	s := q.String()
	return &s
}

func storageTools(c *k8s.Clients, _ mcpserver.Config) []mcpserver.Tool {
	return []mcpserver.Tool{
		k8s.DefNS(c, "k8s_list_pvcs", "Failed to list PVCs", k8s.Path("/api/v1", "persistentvolumeclaims"), func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
			res, err := kc.CoreV1().PersistentVolumeClaims(k8s.Namespace(a)).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return k8s.MapItems(res.Items, func(p *corev1.PersistentVolumeClaim) pvcRow {
				return pvcRow{p.Name, p.Namespace, p.Status.Phase, storageOf(p.Status.Capacity), p.Spec.StorageClassName, p.Spec.AccessModes, k8s.Age(p.CreationTimestamp)}
			}), nil
		}),
		k8s.Def(c, "k8s_list_pvs", "Failed to list PersistentVolumes", func(ctx context.Context, kc kubernetes.Interface, _ mcpserver.Args) (any, error) {
			res, err := kc.CoreV1().PersistentVolumes().List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return k8s.MapItems(res.Items, func(pv *corev1.PersistentVolume) pvRow {
				var claim *string
				if ref := pv.Spec.ClaimRef; ref != nil {
					s := ref.Namespace + "/" + ref.Name
					claim = &s
				}
				return pvRow{pv.Name, pv.Status.Phase, storageOf(pv.Spec.Capacity), pv.Spec.StorageClassName,
					pv.Spec.PersistentVolumeReclaimPolicy, claim, pv.Spec.AccessModes, k8s.Age(pv.CreationTimestamp)}
			}), nil
		}),
		k8s.Def(c, "k8s_list_storageclasses", "Failed to list StorageClasses", func(ctx context.Context, kc kubernetes.Interface, _ mcpserver.Args) (any, error) {
			res, err := kc.StorageV1().StorageClasses().List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return k8s.MapItems(res.Items, func(sc *storagev1.StorageClass) storageClassRow {
				return storageClassRow{sc.Name, sc.Provisioner, sc.Annotations["storageclass.kubernetes.io/is-default-class"] == "true",
					sc.ReclaimPolicy, sc.VolumeBindingMode}
			}), nil
		}),
	}
}
