package hostdeploy

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
)

// A scheduled job runs only on what was approved and deployed with its schedule
// in place, and its plans leave a person's review open.
func TestScheduledJobRunsOnlyOnWhatWasApproved(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.apply = done()
	s, in, _ := protect(t, f)
	scheduled := []string{}
	s.ScheduledJobs = func(context.Context, store.StackID) ([]string, error) { return scheduled, nil }
	ctx := context.Background()
	job := in
	job.Action, job.Job, job.Scheduled = ActionJob, "sync", true
	waits := func(when string) {
		t.Helper()
		f.apply = done()
		if _, err := s.Automate(ctx, job, nil); !errors.Is(err, ErrBackupWaits) {
			t.Fatalf("%s: %v", when, err)
		}
	}
	person := signedIn(t, auth.RoleOwner)
	deploy := func() {
		t.Helper()
		rec := planAs(t, s, ctx, in)
		waits("while a plan waits")
		if w, err := s.Waiting(in.Stack); err != nil || w == nil || w.RequestID != rec.RequestID {
			t.Fatalf("the waiting plan is gone: %v %v", w, err)
		}
		f.apply = done()
		run, err := s.Apply(person, applyIn(rec, in))
		if err != nil {
			t.Fatal(err)
		}
		wait(t, run)
	}

	waits("never deployed")
	deploy()
	// The schedule was made after that deploy, so nobody has approved it.
	scheduled = []string{"sync"}
	waits("scheduled after the deploy")
	deploy()
	f.apply = done()
	if out, err := s.Automate(ctx, job, nil); err != nil || !out.Sent || !out.Record.Scheduled {
		t.Fatalf("after an approved deploy: %+v %v", out, err)
	}
	other := job
	other.Job = "drop-database"
	f.apply = done()
	if _, err := s.Automate(ctx, other, nil); !errors.Is(err, ErrBackupWaits) {
		t.Fatalf("a job with no schedule then: %v", err)
	}
	changed := job
	changed.Variables = map[string]string{"BRINE_VAR_A": "2"}
	f.apply = done()
	if _, err := s.Automate(ctx, changed, nil); !errors.Is(err, ErrBackupWaits) {
		t.Fatalf("other variables: %v", err)
	}
}

// Jobs on schedules run many times a day: their records are counted by job, so
// they push out no deploy, and failed and unknown ones stay longest.
func TestPruneCountsScheduledRunsApart(t *testing.T) {
	t.Parallel()
	s, _ := setup(t, newFake())
	h := &history{t: t, s: s}
	scheduled := func(job string) func(*Record) {
		return func(r *Record) {
			r.Scheduled = true
			r.Request = []byte(fmt.Sprintf(`{"jobName":%q}`, job))
		}
	}
	deploy := h.add(ActionStart, OutcomeSucceeded)
	quiet := h.add(ActionJob, OutcomeSucceeded, scheduled("weekly"))
	failed := h.add(ActionJob, OutcomeFailed, scheduled("sync"))
	unknown := h.add(ActionJob, OutcomeUnknown, scheduled("sync"))
	old := h.add(ActionJob, OutcomeSucceeded, scheduled("sync"))
	var newest *Record
	for range 3 * keptRecords {
		newest = h.add(ActionJob, OutcomeSucceeded, scheduled("sync"))
	}
	ids := pruned(t, s)
	for name, r := range map[string]*Record{"deploy": deploy, "another job's newest": quiet, "failed": failed, "unknown": unknown, "newest": newest} {
		if !has(ids, r) {
			t.Error("removed", name)
		}
	}
	if has(ids, old) || len(ids) != 5 {
		t.Error(len(ids), ids)
	}
	for range keptFailedRuns {
		h.add(ActionJob, OutcomeFailed, scheduled("sync"))
	}
	// Only the newest that did not succeed are kept.
	if ids = pruned(t, s); has(ids, failed) || !has(ids, deploy) || !has(ids, quiet) {
		t.Error(ids)
	}
}
