package webhooks

import (
	"context"
	"errors"
	"testing"
)

// A run's step is queued like a schedule's request: it needs no stored trigger,
// a backup step needs the schedule it names to stand, and an outcome nobody
// knows holds the stack.
func TestQueueStep(t *testing.T) {
	ctx := context.Background()
	s := testService(t, 10)
	step := Trigger{ID: "run_1", Name: "nightly", StackID: "demo", TargetID: "local", Action: "restart", Enabled: true, NoEndDate: true}
	q, err := s.QueueStep(ctx, step)
	if err != nil || q.Reason != "run_step" || !q.Binding.Step {
		t.Fatalf("%+v %v", q, err)
	}
	d := &testDispatcher{execute: func(Trigger, IncomingRequest) TriggerResult { return TriggerResult{Status: "unknown"} }}
	if ran, err := s.executeOne(ctx, d); !ran || err != nil {
		t.Fatal(ran, err)
	}
	s.incoming.beside.Wait()
	if got, err := s.Request(ctx, q.ID); err != nil || got.Status != "unknown" {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := s.QueueStep(ctx, step); !errors.Is(err, ErrBusy) {
		t.Fatal("an unknown outcome did not hold the stack", err)
	}

	backup := saveBackup(t, s, backupSchedule("other", "10:00"))
	q, err = s.QueueStep(ctx, backup)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteTrigger(ctx, backup.ID, backup.Version); err != nil {
		t.Fatal(err)
	}
	d.calls = 0
	if _, err := s.executeOne(ctx, d); err != nil {
		t.Fatal(err)
	}
	s.incoming.beside.Wait()
	if got, err := s.Request(ctx, q.ID); err != nil || got.Status == "completed" || d.calls != 0 {
		t.Fatalf("ran a removed backup schedule: %+v %v", got, err)
	}
}
