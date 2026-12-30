package hostdeploy

import (
	"slices"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
)

func TestDeployedJobsAreThoseOfTheRecords(t *testing.T) {
	t.Parallel()
	s, _ := setup(t, newFake())
	h := &history{t: t, s: s}
	sent := func(jobs ...string) func(*Record) {
		return func(r *Record) {
			at := r.CreatedAt
			r.SentAt = &at
			r.Plan = encode(&agentapi.DeployPlan{Images: &agentapi.PlanImages{Items: []*agentapi.PlannedImage{{Jobs: jobs}}}})
		}
	}
	want := func(step string, jobs ...string) {
		t.Helper()
		got, err := s.DeployedJobs("web", "h1")
		if err != nil || !slices.Equal(got, jobs) {
			t.Fatalf("%s: %v %v, want %v", step, got, err, jobs)
		}
	}
	want("never deployed")
	h.add(ActionUp, OutcomeSucceeded, sent("sync"))
	want("deployed", "sync")
	h.add(ActionUp, OutcomeDeclined, sent("declined"))
	want("declined", "sync")
	h.add(ActionUp, OutcomeUnknown, sent("maybe"))
	want("an end not known", "maybe", "sync")
	h.add(ActionUp, OutcomeSucceeded, sent("next"))
	want("deployed again", "next")
	h.add(ActionDown, OutcomeSucceeded, sent())
	want("down")
	h.add(ActionUp, OutcomeSucceeded, func(r *Record) {
		at := r.CreatedAt
		r.SentAt = &at
		r.Plan = encode(&agentapi.DeployPlan{})
	})
	if got, err := s.DeployedJobs("web", "h1"); err == nil {
		t.Fatalf("a plan without its jobs: %v, want an error", got)
	}
	h.add(ActionUp, OutcomeSucceeded, sent("later"))
	want("deployed since", "later")
}
