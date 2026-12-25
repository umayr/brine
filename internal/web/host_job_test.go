package web

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

// The stack page offers a job only where the host runs jobs, and a job is
// planned, reviewed and applied like any request, on this machine and on a
// paired host. A retry is offered only after the refusal that calls for it.
func TestStackPageRunsAJob(t *testing.T) {
	for _, local := range []bool{true, false} {
		var r *deployRig
		if local {
			r, _ = newLocalDeployRig(t)
		} else {
			r = newDeployRig(t)
			if w := r.post("/web/stacks/web/host", url.Values{"host": {"h1"}}); w.Code != 200 {
				t.Fatalf("set target: %s", w.Body.String())
			}
		}
		page := func() string { return r.do("GET", "/stacks/web", r.session, nil).Body.String() }
		if body := page(); strings.Contains(body, "host-job-button") {
			t.Fatalf("local=%v: a host without the job action offers it", local)
		}
		r.host.actions = []string{"up", "job"}
		if body := page(); !strings.Contains(body, "host-job-button") || !strings.Contains(body, `hx-get="/web/stacks/web/jobs"`) || strings.Contains(body, `<input class="ui-input ui-input-sm ui-mono" name="job"`) {
			t.Fatalf("local=%v: no job form: %s", local, body)
		}
		// A recipe that cannot be evaluated has unknown jobs, never none.
		if body := r.do("GET", "/web/stacks/web/jobs", r.session, nil).Body.String(); !strings.Contains(body, "data-jobs-unknown") || strings.Contains(body, "data-jobs-none") || strings.Contains(body, "<select") {
			t.Fatalf("local=%v: unreadable recipe: %s", local, body)
		}
		if w := r.do("GET", "/web/stacks/web/jobs", nil, nil); w.Code == 200 {
			t.Fatalf("local=%v: signed out reads the jobs: %d", local, w.Code)
		}

		// A request that is not from the signed-in owner's browser sends nothing.
		form := url.Values{"action": {"job"}, "job": {"seed"}}
		if w := r.do("POST", "/web/stacks/web/host/plan", nil, form); w.Code == 200 || len(r.host.planReqs) != 0 {
			t.Fatalf("local=%v: signed out: %d", local, w.Code)
		}

		r.host.refusal = &agentapi.Refusal{Reason: "invalid_request", Detail: "unknown job"}
		if body := r.post("/web/stacks/web/host/plan", url.Values{"action": {"job"}, "job": {"nothing"}}).Body.String(); !strings.Contains(body, "Unknown job") || strings.Contains(body, "data-retry-job") {
			t.Fatalf("local=%v: unknown job: %s", local, body)
		}
		r.host.refusal = &agentapi.Refusal{Reason: "invalid_request", Detail: "job \"seed\" last outcome is unknown (container web-job-seed): check what it changed, then run `dill job seed --retry`"}
		if body := r.post("/web/stacks/web/host/plan", form).Body.String(); !strings.Contains(body, `data-retry-job="seed"`) || !strings.Contains(body, "may already have run") {
			t.Fatalf("local=%v: no retry offer: %s", local, body)
		}
		if got := r.host.planReqs[len(r.host.planReqs)-1].GetRequest(); got.GetRetryJob() || got.GetJobName() != "seed" || got.GetNoDeps() || got.GetPrune() || got.GetForceRecreate() || got.GetTimeout() != nil || len(got.GetServices()) != 0 {
			t.Fatalf("local=%v: sent %v", local, got)
		}

		r.host.refusal = nil
		form.Set("retry_job", "on")
		review := r.post("/web/stacks/web/host/plan", form).Body.String()
		for _, want := range []string{">Run job seed</h2>", "data-host-job-retry", "Run again on"} {
			if !strings.Contains(review, want) {
				t.Fatalf("local=%v: review lacks %q: %s", local, want, review)
			}
		}
		if !r.host.planReqs[len(r.host.planReqs)-1].GetRequest().GetRetryJob() {
			t.Fatalf("local=%v: the retry was not sent", local)
		}

		// A request with no final answer blocks the next job.
		r.host.noResult = true
		id := requestID(t, review)
		if w := r.post("/web/stacks/web/host/apply", url.Values{"request": {id}}); w.Header().Get("X-Brine-Host-Apply") != "sent" {
			t.Fatalf("local=%v: apply: %s", local, w.Body.String())
		}
		plans := len(r.host.planReqs)
		if body := r.post("/web/stacks/web/host/plan", form).Body.String(); !strings.Contains(body, "An earlier request is not resolved") || len(r.host.planReqs) != plans {
			t.Fatalf("local=%v: unresolved: %s", local, body)
		}
		r.host.status = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Refusal{Refusal: &agentapi.Refusal{Reason: "not_found"}}}
		if body := r.do("GET", "/web/stacks/web/host/history", r.session, nil).Body.String(); !strings.Contains(body, "Run job seed · retry") {
			t.Fatalf("local=%v: history: %s", local, body)
		}
	}
}

// A job is in the stack's records under its own name, and is never a deploy:
// it does not undo a stop, or hide a deploy that failed.
func TestAJobIsNotADeploy(t *testing.T) {
	job := func(outcome hostdeploy.Outcome, ago time.Duration) *hostdeploy.Record {
		rec := hostRecord(hostdeploy.LocalHost, hostdeploy.ActionJob, outcome, "workspace", revID(9), ago, "")
		rec.Request = []byte(`{"action":"DEPLOY_ACTION_JOB","jobName":"seed"}`)
		return rec
	}
	failedJob := job("failed", time.Hour)
	if got := hostAttempts([]*hostdeploy.Record{failedJob, job("succeeded", time.Minute)}, hostdeploy.LocalHost); len(got) != 0 {
		t.Fatalf("a job counts as a deploy: %+v", got)
	}
	if got := recordAction(failedJob); got != "job seed" {
		t.Fatalf("name: %q", got)
	}

	rows := deployRecords([]*hostdeploy.Record{failedJob}, func(string) string { return "this machine" }, time.Now(), time.Hour)
	if len(rows) != 1 || rows[0].Action != "job seed" || rows[0].RecordKind != "Job run" {
		t.Fatalf("activity: %+v", rows)
	}

	failedUp := hostRecord(hostdeploy.LocalHost, "up", "failed", "workspace", revID(1), 2*time.Hour, "")
	var kinds []string
	for _, item := range buildAttention(attentionInput{Now: time.Now(), PendingAfter: time.Hour, Deploys: []stackDeploy{
		{Stack: "demo", Record: failedUp}, {Stack: "demo", Record: job("succeeded", time.Minute)},
	}}) {
		kinds = append(kinds, item.Kind)
	}
	if strings.Join(kinds, ",") != "Deploy failed" {
		t.Fatalf("attention: %v", kinds)
	}
}
