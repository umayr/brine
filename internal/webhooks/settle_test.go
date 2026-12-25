package webhooks

import (
	"context"
	"testing"
	"time"
)

// settlingDispatcher sends a deploy that has no answer until release closes.
type settlingDispatcher struct {
	testDispatcher
	release chan struct{}
	settled *TriggerResult // what the record says by now, or nil
}

func (d *settlingDispatcher) Settled(IncomingRequest) bool { return d.settled != nil }

func (d *settlingDispatcher) Settle(ctx context.Context, _ Trigger, r IncomingRequest) (TriggerResult, bool) {
	if d.settled != nil {
		return *d.settled, true
	}
	select {
	case <-ctx.Done():
		return TriggerResult{}, false
	case <-d.release:
		return TriggerResult{Status: "completed", Outcome: "success", OperationID: r.ID}, true
	}
}

func TestSentDeployIsSettledAcrossARestart(t *testing.T) {
	s := testService(t, 10)
	tr, key := testTrigger(t, s)
	d := &settlingDispatcher{release: make(chan struct{})}
	d.execute = func(Trigger, IncomingRequest) TriggerResult {
		return TriggerResult{Status: StatusSent, Deploy: &DeployRef{Stack: "example", ID: "abc"}}
	}
	accepted, e := acceptRequest(s, tr, key, `{"id":"long-deploy"}`, d)
	if e != nil {
		t.Fatal(e)
	}
	// Brine stops while the deploy runs.
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- s.RunTriggers(ctx, d) }()
	await(t, "the deploy's note", func() bool { r := newest(t, s, tr.ID); return r.Status == "running" && r.Deploy != nil })
	cancel()
	if e := <-stopped; e != nil {
		t.Fatal(e)
	}
	// The next one leaves it running, and its operation open, and sends nothing.
	op, e := s.BeginSentOperation(context.Background(), Event{ID: accepted.ID, Stack: Resource{ID: tr.StackID}, Target: Resource{ID: tr.TargetID}, Action: tr.Action})
	if e != nil || op == nil {
		t.Fatal(e)
	}
	if e := s.recoverOperations(context.Background()); e != nil {
		t.Fatal(e)
	}
	if e := s.recoverIncoming(context.Background()); e != nil {
		t.Fatal(e)
	}
	var open int
	if e := s.db.QueryRow("SELECT COUNT(*) FROM lifecycle_records WHERE id=? AND terminal IS NULL", accepted.ID).Scan(&open); e != nil || open != 1 {
		t.Fatal("the operation was closed", open, e)
	}
	if r := newest(t, s, tr.ID); r.Status != "running" {
		t.Fatalf("%+v", r)
	}
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	go func() { stopped <- s.RunTriggers(ctx, d) }()
	close(d.release)
	await(t, "the settled request", func() bool { r := newest(t, s, tr.ID); return r.Status == "completed" && r.Outcome == "success" })
	cancel()
	if e := <-stopped; e != nil || d.calls != 1 {
		t.Fatal(e, d.calls)
	}
}

// An unknown request holds its stack's schedules until its deploy's record is
// settled, however it is, and no longer.
func TestSettledRecordReleasesTheStack(t *testing.T) {
	unknown := TriggerResult{Status: "unknown", Outcome: "unknown", Deploy: &DeployRef{Stack: "a", ID: "abc"}}
	for want, settled := range map[string]TriggerResult{
		"completed": {Status: "completed", Outcome: "success"},
		"resolved":  {Status: "unknown", Outcome: "unknown"}, // a person acknowledged it
	} {
		t.Run(want, func(t *testing.T) {
			ctx, s := context.Background(), testService(t, 10)
			now := time.Date(2030, 1, 1, 2, 0, 0, 0, time.UTC)
			s.now = func() time.Time { return now }
			tr := dailyTrigger(t, s, "a", "03:00")
			d := &settlingDispatcher{}
			d.execute = func(Trigger, IncomingRequest) TriggerResult { return unknown }
			now = now.Add(time.Hour)
			if e := s.with(nil).queueSchedules(ctx, now); e != nil {
				t.Fatal(e)
			}
			if ran, e := s.executeOne(ctx, d); !ran || e != nil {
				t.Fatal(ran, e)
			}
			day := func(status RequestStatus) {
				t.Helper()
				now = now.Add(24 * time.Hour)
				if e := s.with(d).settleUnknown(ctx); e != nil {
					t.Fatal(e)
				}
				if e := s.with(nil).queueSchedules(ctx, now); e != nil {
					t.Fatal(e)
				}
				if got := newest(t, s, tr.ID); got.Status != status {
					t.Fatalf("%+v, want %s", got, status)
				}
			}
			day("cancelled")
			d.settled = &settled
			day("accepted")
			var first string
			if e := s.db.QueryRow("SELECT status FROM incoming_requests ORDER BY created LIMIT 1").Scan(&first); e != nil || first != want {
				t.Fatal(first, e)
			}
		})
	}
}
