package list

import (
	"context"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

type jobRow struct {
	Name           string            `json:"name"`
	Namespace      string            `json:"namespace"`
	Status         string            `json:"status"`
	Succeeded      int32             `json:"succeeded"`
	Failed         int32             `json:"failed"`
	StartTime      *mcpserver.JSTime `json:"startTime,omitempty"`
	CompletionTime *mcpserver.JSTime `json:"completionTime,omitempty"`
}

type cronJobRow struct {
	Name         string            `json:"name"`
	Namespace    string            `json:"namespace"`
	Schedule     string            `json:"schedule"`
	Suspended    bool              `json:"suspended"`
	LastSchedule *mcpserver.JSTime `json:"lastSchedule,omitempty"`
	ActiveJobs   int               `json:"activeJobs"`
}

func shapeJob(j *batchv1.Job) jobRow {
	status := "failed"
	switch {
	case j.Status.Active != 0:
		status = "active"
	case j.Status.Succeeded != 0:
		status = "succeeded"
	}
	return jobRow{j.Name, j.Namespace, status, j.Status.Succeeded, j.Status.Failed, k8s.AgeP(j.Status.StartTime), k8s.AgeP(j.Status.CompletionTime)}
}

func shapeCronJob(cj *batchv1.CronJob) cronJobRow {
	return cronJobRow{cj.Name, cj.Namespace, cj.Spec.Schedule, cj.Spec.Suspend != nil && *cj.Spec.Suspend, k8s.AgeP(cj.Status.LastScheduleTime), len(cj.Status.Active)}
}

func batchTools(c *k8s.Clients, _ mcpserver.Config) []mcpserver.Tool {
	return []mcpserver.Tool{
		k8s.DefNS(c, "k8s_list_jobs", "Failed to list jobs", k8s.Path("/apis/batch/v1", "jobs"), func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
			res, err := kc.BatchV1().Jobs(k8s.Namespace(a)).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return k8s.MapItems(res.Items, shapeJob), nil
		}),
		k8s.DefNS(c, "k8s_list_cronjobs", "Failed to list cronjobs", k8s.Path("/apis/batch/v1", "cronjobs"), func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
			res, err := kc.BatchV1().CronJobs(k8s.Namespace(a)).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			return k8s.MapItems(res.Items, shapeCronJob), nil
		}),
	}
}
