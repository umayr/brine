package hostdeploy

import (
	"fmt"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/testutil"
)

// A scheduled start says its cause, and replaces no review that a person has
// open.
func TestAScheduledStartLeavesAnOpenReview(t *testing.T) {
	t.Parallel()
	f := newFake()
	s, in := setup(t, f)
	ctx := t.Context()
	open, err := s.Plan(ctx, in)
	testutil.OK(t, err)

	start := in
	start.Action, start.Job, start.Actor, start.Scheduled = ActionJobStart, "sync", "schedule", true
	succeeds := func() {
		f.apply = &applyStream{msgs: []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Result{Result: result(OutcomeSucceeded, "").GetResult()}}}}
	}
	succeeds()
	out, err := s.Automate(ctx, start, nil)
	if err != nil || !out.Sent || !out.Record.Scheduled {
		t.Fatal(out.Record, err)
	}
	if f.lastReq.GetCause() != agentapi.JobRunCause_JOB_RUN_CAUSE_SCHEDULE || f.lastReq.GetActor() != "schedule" {
		t.Error(f.lastReq.GetCause(), f.lastReq.GetActor())
	}
	if _, err := s.Store.Load("web", open.RequestID); err != nil {
		t.Error("the open review is gone", err)
	}
	// A person's start still takes its place.
	succeeds()
	start.Actor, start.Scheduled = "sam", false
	if out, err = s.Automate(ctx, start, nil); err != nil || out.Record.Scheduled || f.lastReq.GetCause() != agentapi.JobRunCause_JOB_RUN_CAUSE_PERSON {
		t.Fatal(out.Record, err)
	}
	if _, err := s.Store.Load("web", open.RequestID); err == nil {
		t.Error("a person's start left the review")
	}
}

// Scheduled starts are counted by job and apart, so that they push no deploy out
// of History.
func TestPruneCountsScheduledStartsApart(t *testing.T) {
	t.Parallel()
	var all []*Record // newest first
	add := func(id, job string, scheduled bool, outcome Outcome) {
		r := &Record{RequestID: id, Host: LocalHost, State: StateRecorded, Outcome: outcome, Action: ActionUp,
			CreatedAt: time.Unix(int64(1_000_000-len(all)), 0)}
		if job != "" {
			r.Action, r.Scheduled = ActionJobStart, scheduled
			data, err := protojson.Marshal(&agentapi.DeployRequest{JobName: job})
			testutil.OK(t, err)
			r.Request = data
		}
		all = append(all, r)
	}
	for _, job := range []string{"sync", "prune"} {
		for n := range 100 {
			outcome := OutcomeSucceeded
			if n%2 == 1 {
				outcome = OutcomeDeclined
			}
			add(fmt.Sprintf("%s-%d", job, n), job, true, outcome)
		}
	}
	for n := range keptRecords + 1 {
		add(fmt.Sprintf("up-%d", n), "", false, OutcomeSucceeded)
	}
	kept := needed(all, Noted{})
	for _, job := range []string{"sync", "prune"} {
		var mine int
		for n := range 100 {
			if kept[fmt.Sprintf("%s-%d", job, n)] {
				mine++
				if n != 0 && n%2 == 0 {
					t.Errorf("%s-%d succeeded and is not the newest", job, n)
				}
			}
		}
		if mine != 1+keptFailedRuns {
			t.Errorf("%s: kept %d", job, mine)
		}
	}
	for n := range keptRecords {
		if !kept[fmt.Sprintf("up-%d", n)] {
			t.Errorf("up-%d was pushed out", n)
		}
	}
}
