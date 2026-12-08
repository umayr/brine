package webhooks

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDailyQueueAdmission(t *testing.T) {
	ctx := context.Background()
	s := testService(t, 10)
	now := time.Date(2025, 11, 2, 4, 30, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	grant, key, e := s.SaveTrigger(ctx, Trigger{Name: "daily", StackID: "demo", TargetID: "local", Action: "restart", Enabled: true, Schedule: &DailySchedule{"01:30", "America/New_York"}})
	if e != nil || key != "" {
		t.Fatal("scheduled credential exposed or invalid", e)
	}
	d := &testDispatcher{}
	if _, e := s.RotateTriggerSecret(ctx, grant.ID, grant.Version); !errors.Is(e, ErrConflict) {
		t.Fatal("allowed secret rotation")
	}
	if _, e := acceptRequest(s, grant, "guess", `{"id":"manual"}`, d); !errors.Is(e, ErrUnauthorized) {
		t.Fatal("allowed external admission")
	}
	now = now.Add(time.Hour)
	if e := s.queueSchedules(ctx, now); e != nil {
		t.Fatal(e)
	}
	if ran, e := s.executeOne(ctx, d); e != nil || !ran || d.calls != 1 {
		t.Fatal(ran, e, d.calls)
	}
	now = now.Add(time.Hour)
	if e := s.queueSchedules(ctx, now); e != nil {
		t.Fatal(e)
	}
	if ran, e := s.executeOne(ctx, d); e != nil || ran || d.calls != 1 {
		t.Fatal("repeated DST dispatch", e)
	}
	rows, e := s.Requests(ctx, grant.ID)
	if e != nil || len(rows) != 1 || rows[0].Status != "completed" {
		t.Fatal(rows, e)
	}
	now = now.Add(24 * time.Hour)
	if e := s.queueSchedules(ctx, now); e != nil {
		t.Fatal(e)
	}
	if e := s.cancelPendingSchedules(ctx); e != nil {
		t.Fatal(e)
	}
	if ran, e := s.executeOne(ctx, d); e != nil || ran {
		t.Fatal("replayed after restart")
	}
	rows, e = s.Requests(ctx, grant.ID)
	if e != nil || rows[0].Reason != "schedule_worker_restarted" {
		t.Fatal(rows, e)
	}
	now = now.Add(24 * time.Hour)
	if e := s.queueSchedules(ctx, now); e != nil {
		t.Fatal(e)
	}
	now = now.Add(time.Minute)
	if _, e := s.executeOne(ctx, d); e != nil || d.calls != 1 {
		t.Fatal("late execution")
	}
	rows, _ = s.Requests(ctx, grant.ID)
	if rows[0].Reason != "schedule_window_closed" {
		t.Fatal(rows[0])
	}
}
