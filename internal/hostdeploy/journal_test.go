package hostdeploy

import (
	"context"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
)

// recordingJournal keeps what Apply told it: the state the request had when it
// was begun, and the record each drive ended with.
type recordingJournal struct {
	begun  []State
	finals []*Record
}

func (j *recordingJournal) Begin(_ context.Context, rec *Record) func(*Record) {
	j.begun = append(j.begun, rec.State)
	return func(final *Record) { j.finals = append(j.finals, final) }
}

// The journal hears each sent request once, while it is saved as sending, and
// how its answer ended: final when Dill gave one, nil (unknown) when it did not.
func TestApplyTellsTheJournalWhenItSendsAndHowItEnds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		msgs []*agentapi.ApplyResponse
		want Outcome // the final outcome, or "" for no final answer
	}{
		{"succeeded", []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Result{Result: &agentapi.DeployResult{Outcome: string(OutcomeSucceeded)}}}}, OutcomeSucceeded},
		{"declined", []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Refusal{Refusal: &agentapi.Refusal{Reason: "admission_denied"}}}}, OutcomeDeclined},
		{"no answer", nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake()
			s, in := setup(t, f)
			j := &recordingJournal{}
			s.Journal = j
			rec, err := s.Plan(context.Background(), in)
			if err != nil {
				t.Fatal(err)
			}
			f.apply = &applyStream{msgs: c.msgs}
			run, err := s.Apply(context.Background(), applyIn(rec, in))
			if err != nil {
				t.Fatal(err)
			}
			wait(t, run)
			if len(j.begun) != 1 || j.begun[0] != StateSending {
				t.Fatalf("begun: %v", j.begun)
			}
			if len(j.finals) != 1 {
				t.Fatalf("finished %d times", len(j.finals))
			}
			final := j.finals[0]
			if c.want == "" {
				if final != nil && final.Final() {
					t.Fatalf("a final answer was journaled without one: %+v", final)
				}
				return
			}
			if final == nil || !final.Final() || final.Outcome != c.want {
				t.Fatalf("final: %+v", final)
			}
		})
	}
}
