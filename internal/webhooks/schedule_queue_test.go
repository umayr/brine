package webhooks

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/umayr/brine/internal/procedure"
)

func TestScheduleMinuteResumesAfterClockRollback(t *testing.T) {
	start := time.Date(2026, time.January, 1, 23, 15, 0, 0, time.UTC)
	last := start
	for _, tc := range []struct {
		name  string
		delta time.Duration
		want  bool
	}{
		{"same minute", 30 * time.Second, false},
		{"rewind", -2 * time.Hour, false},
		{"same rewound minute", -2*time.Hour + 30*time.Second, false},
		{"next minute below former high-water mark", -2*time.Hour + time.Minute, true},
		{"no repeat", -2*time.Hour + time.Minute, false},
		{"forward jump", 2 * time.Hour, true},
	} {
		if got := advanceScheduleMinute(&last, start.Add(tc.delta)); got != tc.want {
			t.Fatalf("%s: got %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestInterruptedScheduledProcedureKeepsRunnerID(t *testing.T) {
	ctx := context.Background()
	s := testService(t, 10)
	now := time.Date(2030, 1, 1, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	g, _, err := s.SaveTrigger(ctx, Trigger{Name: "Procedure", Action: "procedure", StackID: "p", TargetID: "runner", Enabled: true, Schedule: &DailySchedule{"10:01", "UTC"}})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err = s.queueSchedules(ctx, now); err != nil {
		t.Fatal(err)
	}
	r, tg, err := s.claimIncoming(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.admitIncoming(ctx, &r, tg); err != nil || !ok {
		t.Fatal(ok, err)
	}
	// Simulate manager interruption after durable admission but before a result is saved.
	if err = s.recoverIncoming(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Requests(ctx, g.ID)
	if err != nil || len(rows) != 1 {
		t.Fatal("missing manager row", err)
	}
	id := procedure.SlotID(g.ID, "daily:2030-01-01")
	if rows[0].OperationID != id || rows[0].Outcome != "unknown" || rows[0].Status != "unknown" {
		t.Fatal("lost uncertain run correlation", rows[0])
	}
	if ran, err := s.executeOne(ctx, &testDispatcher{}); ran || err != nil {
		t.Fatal("replayed after recovery", ran, err)
	}
}

func TestUnconfirmedScheduledProcedureKeepsAdmittedRunnerID(t *testing.T) {
	for name, execute := range map[string]func(Trigger, IncomingRequest) TriggerResult{
		"panic": func(Trigger, IncomingRequest) TriggerResult { panic("fixture") },
		"invalid": func(Trigger, IncomingRequest) TriggerResult {
			return TriggerResult{Status: "invalid"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := testService(t, 10)
			now := time.Date(2030, 1, 1, 10, 0, 0, 0, time.UTC)
			s.now = func() time.Time { return now }
			g, _, err := s.SaveTrigger(ctx, Trigger{Name: "Procedure", Action: "procedure", StackID: "p", TargetID: "runner", Enabled: true, Schedule: &DailySchedule{"10:01", "UTC"}})
			if err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Minute)
			if err := s.queueSchedules(ctx, now); err != nil {
				t.Fatal(err)
			}
			if ran, err := s.executeOne(ctx, &testDispatcher{execute: execute}); !ran || err != nil {
				t.Fatal(ran, err)
			}
			rows, err := s.Requests(ctx, g.ID)
			if err != nil || len(rows) != 1 {
				t.Fatal("missing manager row", err)
			}
			id := procedure.SlotID(g.ID, "daily:2030-01-01")
			if rows[0].OperationID != id || rows[0].Outcome != "unknown" || rows[0].Status != "unknown" {
				t.Fatal("lost uncertain run correlation", rows[0])
			}
		})
	}
}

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
