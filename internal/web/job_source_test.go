package web

import (
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hosttest"
)

// The Jobs tab over the stack's host: the tab is of what Brine keeps, and what
// the host does not say is never "no jobs" or "not started".
func TestStackJobsOfTheHost(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	const page, tab = "/stacks/local/web", "/web/stacks/local/web/job-tab"
	get := func(path string) string { return r.do("GET", path, r.session, nil).Body.String() }
	hasTab := func() bool { return strings.Contains(get(page), `id="tab-Jobs"`) }
	deploy := func(jobs ...string) {
		image := hosttest.PlannedImage(hosttest.WebImage, "web")
		image.Jobs = jobs
		r.host.Images = []*agentapi.PlannedImage{image}
		r.apply(t, r.post("/web/stacks/local/web/host/plan", url.Values{"action": {"up"}}).Body.String())
	}

	if w := r.post("/web/stacks/local/web/host", url.Values{"host": {"h1"}}); w.Code != 200 {
		t.Fatalf("set target: %s", w.Body.String())
	}
	// Nothing is deployed, then a deploy without a job.
	if hasTab() {
		t.Fatal("a tab before any deploy")
	}
	deploy()
	if hasTab() {
		t.Fatal("a tab after a deploy without jobs")
	}
	deploy("sync")
	r.host.JobsErr = errors.New("connection reset")
	// The host is not asked for the tab, and its silence is not "no jobs".
	if !hasTab() {
		t.Fatal("no tab after a deploy with a job")
	}
	if body := get(tab); !strings.Contains(body, "Host does not answer") {
		t.Fatalf("silent host: %s", body)
	}
	r.host.JobsErr = nil
	if body := get(tab); !strings.Contains(body, "Jobs not known") {
		t.Fatalf("a host that keeps no deploy: %s", body)
	}

	run := strings.Repeat("a", 32)
	r.host.Jobs = &agentapi.Jobs{Known: true, Items: []*agentapi.JobStatus{{Name: "sync", Manual: true}}}
	r.host.Runs = []*agentapi.JobRun{{Id: run, Job: "sync", State: agentapi.JobRunState_JOB_RUN_STATE_RUNNING}}
	body := get(tab)
	if !strings.Contains(body, `data-job="sync"`) || !strings.Contains(body, "by hand") {
		t.Fatalf("list: %s", body)
	}
	// Why the log of a running run cannot be read is the host's.
	r.host.JobsRefusal = nil
	log := tab + "/sync/runs/" + run + "/log"
	if body := get(log); !strings.Contains(body, "No log kept") && !strings.Contains(body, "Log unavailable") {
		t.Fatalf("no log: %s", body)
	}
	r.host.Log = &agentapi.JobLog{Text: "line one", State: agentapi.JobLogState_JOB_LOG_STATE_CUT}
	if body := get(log); !strings.Contains(body, "line one") || !strings.Contains(body, "Only the end is kept") {
		t.Fatalf("log: %s", body)
	}
	// The reason a running run's log cannot be shown reaches the tab.
	st, err := r.store.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	r.host.JobsRefusal = &agentapi.Refusal{Reason: "log_unavailable", Detail: "the run's container is gone"}
	out, err := deployedJobs{r.handler}.Log(t.Context(), st, "sync", run)
	if err != nil || out.State != host.JobLogUnavailable || out.Why != "the run's container is gone" {
		t.Fatalf("unavailable: %+v %v", out, err)
	}
}
