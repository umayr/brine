package web

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
)

// The stack page starts a job, and nothing of what it then says reads as if the
// job had ended.
func TestStackPageSaysAJobWasStarted(t *testing.T) {
	t.Parallel()
	r, _ := newLocalDeployRig(t)
	page := r.do("GET", "/stacks/synthetic/web", r.session, nil).Body.String()
	if !strings.Contains(page, `name="action" value="job_start"`) {
		t.Fatalf("the form does not start the job: %s", page)
	}
	review := r.post("/web/stacks/synthetic/web/host/plan", url.Values{"action": {"job_start"}, "job": {"seed"}}).Body.String()
	if !strings.Contains(review, ">Run job seed</h2>") {
		t.Fatalf("review: %s", review)
	}
	seed := &agentapi.DeployResource{Kind: "job", Name: "seed"}
	r.host.Resources = []*agentapi.ResourceResult{{Resource: seed, Verb: "run", State: "done"}}
	now := timestamppb.Now()
	r.host.Did = []*agentapi.DeployStep{{Kind: "job", Resource: seed, State: "done", Start: now, End: now}}
	if w := r.post("/web/stacks/synthetic/web/host/apply", url.Values{"request": {requestID(t, review)}}); w.Header().Get("X-Brine-Host-Apply") != "sent" {
		t.Fatalf("apply: %s", w.Body.String())
	}
	history := r.do("GET", "/web/stacks/synthetic/web/host/history", r.session, nil).Body.String()
	for _, want := range []string{"data-host-outcome>Started job seed", "Started seed", `<td class="stack-nowrap">start</td>`} {
		if !strings.Contains(history, want) {
			t.Fatalf("history lacks %q: %s", want, history)
		}
	}
	for _, not := range []string{"Ran seed", "Ran job"} {
		if strings.Contains(history, not) {
			t.Fatalf("history says %q: %s", not, history)
		}
	}
}

func TestAJobStartIsWordedAsAStart(t *testing.T) {
	t.Parallel()
	start := func(outcome hostdeploy.Outcome) *hostdeploy.Record {
		rec := hosttest.Record(hostdeploy.LocalHost, hostdeploy.ActionJobStart, outcome, "workspace", hosttest.RevID(9), time.Minute, "")
		rec.Request = []byte(`{"action":"DEPLOY_ACTION_JOB_START","jobName":"seed"}`)
		return rec
	}
	failed, started := start(hostdeploy.OutcomeFailed), start(hostdeploy.OutcomeSucceeded)
	for got, want := range map[string]string{
		findings.RecordAction(started): "start of job seed",
		findings.OutcomeWords(failed):  "Start of job seed failed",
		doneWords(started):             "Started job seed",
		underWay(start("")):            "starting job seed",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}

	rows := deployRecords([]*hostdeploy.Record{started}, func(string) string { return "this machine" }, recordHref, time.Now(), time.Hour)
	if len(rows) != 1 || rows[0].Action != "start of job seed" || rows[0].RecordKind != "Job start" || rows[0].Label != "Started" {
		t.Errorf("activity: %+v", rows)
	}

	// The same events of a deploy are of a job that it waits for.
	event := &agentapi.DeployEvent{Kind: "resource_finished", Verb: "run", Resource: &agentapi.DeployResource{Kind: "job", Name: "seed"}}
	if got := (&progress{starts: true}).line(event); got != "Started job seed" {
		t.Errorf("progress of a start: %q", got)
	}
	if got := (&progress{}).line(event); got != "Ran job seed" {
		t.Errorf("progress of a deploy: %q", got)
	}
}
