package web

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
)

// The stack page offers a job only where the host runs jobs, and a job is
// planned, reviewed and applied like any request, on this machine and on a
// paired host. A retry is offered only after the refusal that calls for it.
func TestStackPageRunsAJob(t *testing.T) {
	t.Parallel()
	for _, local := range []bool{true, false} {
		var r *deployRig
		if local {
			r, _ = newLocalDeployRig(t)
		} else {
			r = newDeployRig(t)
			if w := r.post("/web/stacks/synthetic/web/host", url.Values{"host": {"h1"}}); w.Code != 200 {
				t.Fatalf("set target: %s", w.Body.String())
			}
		}
		page := func() string { return r.do("GET", "/stacks/synthetic/web", r.session, nil).Body.String() }
		if body := page(); !strings.Contains(body, `id="host-job-form"`) || strings.Contains(body, "host-job-button") || !strings.Contains(body, `hx-get="`+r.onHost("/web/stacks/synthetic/web/jobs")+`"`) || strings.Contains(body, `<input class="ui-input ui-input-sm ui-mono" name="job"`) {
			t.Fatalf("local=%v: no job form: %s", local, body)
		}
		// A recipe that cannot be evaluated has unknown jobs, never none.
		if body := r.do("GET", "/web/stacks/synthetic/web/jobs", r.session, nil).Body.String(); !strings.Contains(body, "data-jobs-unknown") || strings.Contains(body, "data-jobs-none") || strings.Contains(body, "<select") {
			t.Fatalf("local=%v: unreadable recipe: %s", local, body)
		}
		if w := r.do("GET", "/web/stacks/synthetic/web/jobs", nil, nil); w.Code == 200 {
			t.Fatalf("local=%v: signed out reads the jobs: %d", local, w.Code)
		}

		// A request that is not from the signed-in owner's browser sends nothing.
		form := url.Values{"action": {"job_start"}, "job": {"seed"}}
		if w := r.do("POST", "/web/stacks/synthetic/web/host/plan", nil, form); w.Code == 200 || len(r.host.PlanReqs) != 0 {
			t.Fatalf("local=%v: signed out: %d", local, w.Code)
		}

		r.host.Refusal = &agentapi.Refusal{Reason: "invalid_request", Detail: "unknown job"}
		if body := r.post("/web/stacks/synthetic/web/host/plan", url.Values{"action": {"job_start"}, "job": {"nothing"}}).Body.String(); !strings.Contains(body, "Unknown job") || strings.Contains(body, "retry_job") {
			t.Fatalf("local=%v: unknown job: %s", local, body)
		}
		r.host.Refusal = &agentapi.Refusal{Reason: "invalid_request", Detail: "job \"seed\" last outcome is unknown (container web-job-seed): check what it changed, then run `dill job seed --retry`"}
		if body := r.post("/web/stacks/synthetic/web/host/plan", form).Body.String(); !strings.Contains(body, `&#34;retry_job&#34;:&#34;on&#34;`) || !strings.Contains(body, "may already have run") {
			t.Fatalf("local=%v: no retry offer: %s", local, body)
		}
		if got := r.host.PlanReqs[len(r.host.PlanReqs)-1].GetRequest(); got.GetRetryJob() || got.GetJobName() != "seed" || got.GetNoDeps() || got.GetPrune() || got.GetForceRecreate() || got.GetTimeout() != nil || len(got.GetServices()) != 0 {
			t.Fatalf("local=%v: sent %v", local, got)
		}

		r.host.Refusal = nil
		form.Set("retry_job", "on")
		review := r.post("/web/stacks/synthetic/web/host/plan", form).Body.String()
		for _, want := range []string{">Run job seed</h2>", "data-host-job-retry", "Run again on"} {
			if !strings.Contains(review, want) {
				t.Fatalf("local=%v: review lacks %q: %s", local, want, review)
			}
		}
		if !r.host.PlanReqs[len(r.host.PlanReqs)-1].GetRequest().GetRetryJob() {
			t.Fatalf("local=%v: the retry was not sent", local)
		}

		// A request with no final answer blocks the next job.
		r.host.NoResult = true
		id := requestID(t, review)
		if w := r.post("/web/stacks/synthetic/web/host/apply", url.Values{"request": {id}}); w.Header().Get("X-Brine-Host-Apply") != "sent" {
			t.Fatalf("local=%v: apply: %s", local, w.Body.String())
		}
		plans := len(r.host.PlanReqs)
		if body := r.post("/web/stacks/synthetic/web/host/plan", form).Body.String(); !strings.Contains(body, "Blocked by an earlier request") || len(r.host.PlanReqs) != plans {
			t.Fatalf("local=%v: unresolved: %s", local, body)
		}
		r.host.Answered = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Refusal{Refusal: &agentapi.Refusal{Reason: "not_found"}}}
		if body := r.do("GET", "/web/stacks/synthetic/web/host/history", r.session, nil).Body.String(); !strings.Contains(body, `data-host-outcome>Start of job seed`) || !strings.Contains(body, "<dt>Retry</dt>") {
			t.Fatalf("local=%v: history: %s", local, body)
		}
	}
}

// A job is in the stack's records under its own name, and is never a deploy:
// it does not undo a stop, or hide a deploy that failed.
func TestAJobIsNotADeploy(t *testing.T) {
	t.Parallel()
	job := func(outcome hostdeploy.Outcome, ago time.Duration) *hostdeploy.Record {
		rec := hosttest.Record(hostdeploy.LocalHost, hostdeploy.ActionJob, outcome, "workspace", hosttest.RevID(9), ago, "")
		rec.Request = []byte(`{"action":"DEPLOY_ACTION_JOB","jobName":"seed"}`)
		return rec
	}
	failedJob := job("failed", time.Hour)
	if got := findings.RecordAction(failedJob); got != "job seed" {
		t.Fatalf("name: %q", got)
	}

	rows := deployRecords([]*hostdeploy.Record{failedJob}, func(string) string { return "this machine" }, recordHref, time.Now(), time.Hour)
	if len(rows) != 1 || rows[0].Action != "job seed" || rows[0].RecordKind != "Job run" {
		t.Fatalf("activity: %+v", rows)
	}

	failedUp := hosttest.Record(hostdeploy.LocalHost, "up", "failed", "workspace", hosttest.RevID(1), 2*time.Hour, "")
	var kinds []string
	for _, item := range buildAttention(attentionInput{Now: time.Now(), Facts: findings.Facts{PendingAfter: time.Hour, Deploys: []findings.Deploy{
		{Stack: "demo", Record: failedUp}, {Stack: "demo", Record: job("succeeded", time.Minute)},
	}}}) {
		kinds = append(kinds, item.Kind)
	}
	if strings.Join(kinds, ",") != "Deploy failed" {
		t.Fatalf("attention: %v", kinds)
	}
}
