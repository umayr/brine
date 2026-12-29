package web

import (
	"testing"
	"time"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/hostdeploy"
)

// A job's finished container is named by its stack and job, and is not a second
// item beside the failed request that ran it.
func TestAttentionNamesJobContainers(t *testing.T) {
	t.Parallel()
	job := func(id, stack, name string) engine.ContainerInfo {
		return engine.ContainerInfo{ID: id, Name: "dill-job-" + id, Image: "app:1", State: "exited", Status: "Exited (1) 2 minutes ago",
			Labels: map[string]string{"dill.job-stack": stack, "dill.job-name": name}}
	}
	told := deployAt("web", "this machine", hostdeploy.ActionJob, "failed", time.Hour)
	told.Record.Request = []byte(`{"jobName":"init"}`)
	in := attentionInput{Now: attentionNow, Facts: findings.Facts{PendingAfter: 10 * time.Minute, Deploys: []findings.Deploy{told}, Containers: []engine.ContainerInfo{job("aaa", "web", "init"), job("bbb", "web", "migrate")}}}
	items := buildAttention(in)
	if len(items) != 2 {
		t.Fatalf("items: %v", summarize(items))
	}
	for _, item := range items {
		if item.Href == "/containers/bbb" {
			if item.Title != "web" || item.Kind != "Job failed" || item.Meta != "Job migrate" || item.Reason != "Exited (1) 2 minutes ago" {
				t.Fatalf("job item: %+v", item)
			}
			return
		}
	}
	t.Fatalf("no item for the untold job: %+v", items)
}
