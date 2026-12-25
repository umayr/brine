package webhooks

import (
	"context"
	"testing"
	"time"
)

func TestScheduleNeverOverlapsAnUnresolvedBinding(t *testing.T) {
	ctx := context.Background()
	s := testService(t, 10)
	now := time.Date(2026, 8, 1, 11, 59, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	tr, key := testTrigger(t, s)
	scheduled, _, e := s.SaveTrigger(ctx, Trigger{Name: "maintenance", StackID: tr.StackID, TargetID: tr.TargetID, Action: "restart", Enabled: true, Schedule: &DailySchedule{"12:00", "UTC"}})
	if e != nil {
		t.Fatal(e)
	}
	d := &testDispatcher{execute: func(Trigger, IncomingRequest) TriggerResult {
		return TriggerResult{Status: "unknown", Outcome: "unknown", Reason: "unconfirmed"}
	}}
	if _, e = acceptRequest(s, tr, key, `{"id":"unresolved"}`, d); e != nil {
		t.Fatal(e)
	}
	if _, e = s.executeOne(ctx, d); e != nil {
		t.Fatal(e)
	}
	now = now.Add(time.Minute)
	if e = s.with(nil).queueSchedules(ctx, now); e != nil {
		t.Fatal(e)
	}
	r, e := s.Requests(ctx, scheduled.ID)
	if e != nil || len(r) != 1 || r[0].Reason != "schedule_busy" || r[0].Status != "cancelled" {
		t.Fatal(r, e)
	}
	if ran, e := s.executeOne(ctx, d); e != nil || ran || d.calls != 1 {
		t.Fatal("schedule ran despite unresolved operation")
	}
}
