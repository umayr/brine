package webhooks

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
)

func TestScheduleMinuteResumesAfterClockRollback(t *testing.T) {
	t.Parallel()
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

func TestInterruptedScheduledRunStaysUnknown(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	now := clock(s, time.Date(2030, 1, 1, 10, 0, 0, 0, time.UTC))
	g, _, err := s.SaveTrigger(ctx, Trigger{Name: "daily", Action: "restart", StackID: "p", TargetID: "local", Enabled: true, Schedule: &DailySchedule{At: "10:01", Zone: "UTC"}})
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Minute)
	queueDue(t, s)
	r, err := s.with(nil).claimIncoming(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.admitIncoming(ctx, &r); err != nil || !ok {
		t.Fatal(ok, err)
	}
	// Simulate manager interruption after durable admission but before a result is saved.
	testutil.OK(t, s.recoverIncoming(ctx))
	rows, err := s.Requests(ctx, g.ID)
	if err != nil || len(rows) != 1 {
		t.Fatal("missing manager row", err)
	}
	if rows[0].Outcome != "unknown" || rows[0].Status != "unknown" {
		t.Fatal("interrupted run is not unknown", rows[0])
	}
	if ran, err := s.executeOne(ctx, &testDispatcher{}); ran || err != nil {
		t.Fatal("replayed after recovery", ran, err)
	}
}

// It reads the log, which is the whole program's, so nothing may run beside it.
func TestUnconfirmedScheduledRunStaysUnknown(t *testing.T) {
	for name, execute := range map[string]func(Trigger, IncomingRequest) TriggerResult{
		"panic": func(Trigger, IncomingRequest) TriggerResult { panic("planted value") },
		"invalid": func(Trigger, IncomingRequest) TriggerResult {
			return TriggerResult{Status: "invalid"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := testService(t, 10)
			now := clock(s, time.Date(2030, 1, 1, 10, 0, 0, 0, time.UTC))
			g, _, err := s.SaveTrigger(ctx, Trigger{Name: "daily", Action: "restart", StackID: "p", TargetID: "local", Enabled: true, Schedule: &DailySchedule{At: "10:01", Zone: "UTC"}})
			if err != nil {
				t.Fatal(err)
			}
			*now = now.Add(time.Minute)
			queueDue(t, s)
			var logs bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(previous) })
			if ran, err := s.executeOne(ctx, &testDispatcher{execute: execute}); !ran || err != nil {
				t.Fatal(ran, err)
			}
			if got := logs.String(); name == "panic" && (!strings.Contains(got, "running restart") || !strings.Contains(got, "schedules_test.go:")) || strings.Contains(got, "planted") {
				t.Fatal("log:", got)
			}
			rows, err := s.Requests(ctx, g.ID)
			if err != nil || len(rows) != 1 {
				t.Fatal("missing manager row", err)
			}
			if rows[0].Outcome != "unknown" || rows[0].Status != "unknown" {
				t.Fatal("unconfirmed run is not unknown", rows[0])
			}
		})
	}
}

func TestDailyQueueAdmission(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	now := clock(s, time.Date(2025, 11, 2, 4, 30, 0, 0, time.UTC))
	grant, key, e := s.SaveTrigger(ctx, Trigger{Name: "daily", StackID: "demo", TargetID: "local", Action: "restart", Enabled: true, Schedule: &DailySchedule{At: "01:30", Zone: "America/New_York"}})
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
	*now = now.Add(time.Hour)
	queueDue(t, s)
	if ran, e := s.executeOne(ctx, d); e != nil || !ran || d.calls != 1 {
		t.Fatal(ran, e, d.calls)
	}
	*now = now.Add(time.Hour)
	queueDue(t, s)
	if ran, e := s.executeOne(ctx, d); e != nil || ran || d.calls != 1 {
		t.Fatal("repeated DST dispatch", e)
	}
	rows, e := s.Requests(ctx, grant.ID)
	if e != nil || len(rows) != 1 || rows[0].Status != "completed" {
		t.Fatal(rows, e)
	}
	// The next day's time, by the zone's new offset, waits too long to run.
	*now = now.Add(24 * time.Hour)
	queueDue(t, s)
	*now = now.Add(LateLimit + time.Minute)
	if ran, e := s.executeOne(ctx, d); e != nil || !ran || d.calls != 1 {
		t.Fatal("late execution", ran, e)
	}
	rows, _ = s.Requests(ctx, grant.ID)
	if rows[0].Status != "cancelled" || rows[0].Reason != "queued_too_long" {
		t.Fatal(rows[0])
	}
}

func TestScheduleNeverOverlapsAnUnresolvedBinding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	now := clock(s, time.Date(2026, 8, 1, 11, 59, 0, 0, time.UTC))
	tr, key := testTrigger(t, s)
	scheduled, _, e := s.SaveTrigger(ctx, Trigger{Name: "maintenance", StackID: tr.StackID, TargetID: tr.TargetID, Action: "restart", Enabled: true, Schedule: &DailySchedule{At: "12:00", Zone: "UTC"}})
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
	*now = now.Add(time.Minute)
	queueDue(t, s)
	r, e := s.Requests(ctx, scheduled.ID)
	if e != nil || len(r) != 1 || r[0].Reason != "schedule_busy" || r[0].Status != "cancelled" {
		t.Fatal(r, e)
	}
	if ran, e := s.executeOne(ctx, d); e != nil || ran || d.calls != 1 {
		t.Fatal("schedule ran despite unresolved operation")
	}
}

func TestDailyScheduleWallTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		at, zone, utc, slot string
	}{
		{"01:30", "America/New_York", "2025-11-02T05:30:00Z", "2025-11-02T05:30:00Z"},
		// The repeated hour has the same time and so the same date.
		{"01:30", "America/New_York", "2025-11-02T06:30:59Z", "2025-11-02T05:30:00Z"},
		// The clocks go from 02:00 to 03:00, which is when 02:30 is due.
		{"02:30", "America/New_York", "2025-03-09T07:30:00Z", "2025-03-09T07:00:00Z"},
		{"02:30", "America/New_York", "2025-03-09T06:59:00Z", "2025-03-08T07:30:00Z"},
		{"02:30", "Europe/Berlin", "2025-03-30T01:00:00Z", "2025-03-30T01:00:00Z"},
		{"00:30", "Asia/Beirut", "2025-03-29T22:10:00Z", "2025-03-29T22:00:00Z"},
		{"02:30", "America/New_York", "2025-03-10T06:30:00Z", "2025-03-10T06:30:00Z"},
		{"00:15", "Asia/Kathmandu", "2025-10-01T18:30:00Z", "2025-10-01T18:30:00Z"},
		{"10:15", "UTC", "2025-10-01T10:14:00Z", "2025-09-30T10:15:00Z"},
		{"23:50", "UTC", "2025-10-01T00:05:00Z", "2025-09-30T23:50:00Z"},
	} {
		now, e := time.Parse(time.RFC3339, tc.utc)
		if e != nil {
			t.Fatal(e)
		}
		slot, e := (DailySchedule{At: tc.at, Zone: tc.zone}).Latest(now)
		if e != nil || slot.UTC().Format(time.RFC3339) != tc.slot {
			t.Errorf("%+v => %s %v", tc, slot.UTC(), e)
		}
	}
}
func TestDailyScheduleStrictInputs(t *testing.T) {
	t.Parallel()
	for _, s := range []DailySchedule{{At: "1:30", Zone: "UTC"}, {At: "24:00", Zone: "UTC"}, {At: "10:00", Zone: "Local"}, {At: "10:00", Zone: "/etc/localtime"}, {At: "00:00"}, {At: "10:00", Zone: "../UTC"}, {At: "10:00", Zone: "Unknown/Zone"},
		{At: "10:00", Zone: "UTC", Day: "monday"}} {
		if _, e := s.location(); e == nil {
			t.Errorf("accepted %+v", s)
		}
	}
}

// with is the queue at work for d.
func (s *Service) with(d TriggerDispatcher) *dispatching { return &dispatching{s.requests, d} }

// executeOne is startOne and then the wait for what it started.
func (s *Service) executeOne(ctx context.Context, d TriggerDispatcher) (bool, error) {
	ran, e := s.with(d).startOne(ctx)
	s.incoming.beside.Wait()
	return ran, e
}

func dailyTrigger(t *testing.T, s *Service, stack, at string) Trigger {
	t.Helper()
	tr, _, e := s.SaveTrigger(context.Background(), Trigger{Name: stack, StackID: stack, TargetID: "local", Action: "restart", Enabled: true, Schedule: &DailySchedule{At: at, Zone: "UTC"}})
	if e != nil {
		t.Fatal(e)
	}
	return tr
}

func newest(t *testing.T, s *Service, triggerID string) IncomingRequest {
	t.Helper()
	rows, e := s.Requests(context.Background(), triggerID)
	if e != nil || len(rows) == 0 {
		t.Fatal(rows, e)
	}
	return rows[0]
}

func TestSchedulesOfOneMinuteRunSideBySide(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	now := clock(s, time.Date(2030, 1, 1, 2, 0, 0, 0, time.UTC))
	a, b, c := dailyTrigger(t, s, "a", "03:00"), dailyTrigger(t, s, "b", "03:00"), dailyTrigger(t, s, "c", "03:00")
	*now = time.Date(2030, 1, 1, 3, 0, 0, 0, time.UTC)
	queueDue(t, s)
	started, release := make(chan string, 3), make(chan struct{})
	d := blockingDispatcher{started: started, release: release}
	for range 2 {
		if ran, e := s.with(d).startOne(ctx); !ran || e != nil {
			t.Fatal(ran, e)
		}
	}
	<-started
	<-started
	// An agent takes two uploads at once, so the third waits, past its minute.
	*now = now.Add(20 * time.Minute)
	if ran, e := s.with(d).startOne(ctx); ran || e != nil {
		t.Fatal("a third ran on the target", ran, e)
	}
	close(release)
	s.incoming.beside.Wait()
	if ran, e := s.executeOne(ctx, d); !ran || e != nil {
		t.Fatal("the late one did not run", ran, e)
	}
	for _, tr := range []Trigger{a, b, c} {
		if got := newest(t, s, tr.ID); got.Status != "completed" {
			t.Fatalf("%+v", got)
		}
	}
}

func TestScheduleWaitsForItsStackAtMostAnHour(t *testing.T) {
	t.Parallel()
	for wait, want := range map[time.Duration]RequestStatus{LateLimit: StatusCompleted, LateLimit + time.Second: StatusCancelled} {
		ctx := context.Background()
		s := testService(t, 10)
		now := clock(s, time.Date(2030, 1, 1, 2, 0, 0, 0, time.UTC))
		first, second := dailyTrigger(t, s, "a", "03:00"), dailyTrigger(t, s, "a", "03:00")
		slot := time.Date(2030, 1, 1, 3, 0, 0, 0, time.UTC)
		*now = slot
		queueDue(t, s)
		started, release := make(chan string, 2), make(chan struct{})
		d := blockingDispatcher{started: started, release: release}
		if ran, e := s.with(d).startOne(ctx); !ran || e != nil {
			t.Fatal(ran, e)
		}
		<-started
		if ran, e := s.with(d).startOne(ctx); ran || e != nil {
			t.Fatal("two requests of one stack ran at once", ran, e)
		}
		*now = slot.Add(wait)
		if want == "completed" { // the first ends in time
			close(release)
			s.incoming.beside.Wait()
		}
		// One that has waited too long is recorded even while its stack is busy.
		if ran, e := s.with(instantDispatcher{}).startOne(ctx); !ran || e != nil {
			t.Fatal(ran, e)
		}
		if want == "cancelled" {
			close(release)
		}
		s.incoming.beside.Wait()
		a, b := newest(t, s, first.ID), newest(t, s, second.ID)
		if a.Status != "completed" {
			a, b = b, a
		}
		if a.Status != "completed" || b.Status != want || (want == "cancelled" && b.Reason != "queued_too_long") {
			t.Fatalf("after %s: %+v %+v", wait, a, b)
		}
	}
}

type busyDispatcher struct {
	instantDispatcher
	busy *bool
}

func (d busyDispatcher) Busy(context.Context, Trigger) bool { return *d.busy }

// A schedule that finds its stack busy stays queued and runs when it is free.
func TestScheduleWaitsForOthersWorkOnItsStack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	now := clock(s, time.Date(2030, 1, 1, 9, 0, 0, 0, time.UTC))
	tr := dailyTrigger(t, s, "demo", "10:00")
	*now = now.Add(time.Hour)
	queueDue(t, s)
	busy := true
	d := busyDispatcher{busy: &busy}
	if ran, e := s.executeOne(ctx, d); ran || e != nil {
		t.Fatal(ran, e)
	}
	if got := newest(t, s, tr.ID); got.Status != "accepted" {
		t.Fatalf("%+v", got)
	}
	busy = false
	*now = now.Add(20 * time.Minute)
	if ran, e := s.executeOne(ctx, d); !ran || e != nil {
		t.Fatal(ran, e)
	}
	if got := newest(t, s, tr.ID); got.Status != "completed" {
		t.Fatalf("%+v", got)
	}
}

type instantDispatcher struct{}

func (instantDispatcher) Validate(context.Context, Trigger) error { return nil }
func (instantDispatcher) Execute(context.Context, Trigger, IncomingRequest) TriggerResult {
	return TriggerResult{Status: "completed", Outcome: "success"}
}

func TestScheduleTimeThatPassedUnseen(t *testing.T) {
	t.Parallel()
	for late, want := range map[time.Duration]RequestStatus{10 * time.Minute: StatusAccepted, LateLimit + time.Minute: StatusCancelled} {
		ctx := context.Background()
		s := testService(t, 10)
		now := clock(s, time.Date(2030, 1, 1, 2, 0, 0, 0, time.UTC))
		tr := dailyTrigger(t, s, "a", "03:00")
		*now = time.Date(2030, 1, 1, 3, 0, 0, 0, time.UTC).Add(late)
		for range 2 {
			queueDue(t, s)
		}
		rows, e := s.Requests(ctx, tr.ID)
		if e != nil || len(rows) != 1 || rows[0].Status != want || (want == "cancelled" && rows[0].Reason != "schedule_missed") {
			t.Fatal(late, rows, e)
		}
	}
}

func TestScheduleTheClocksSkippedRunsAfterTheGap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	now := clock(s, time.Date(2030, 3, 9, 12, 0, 0, 0, time.UTC))
	tr, _, e := s.SaveTrigger(ctx, Trigger{Name: "gap", StackID: "a", TargetID: "local", Action: "restart", Enabled: true, Schedule: &DailySchedule{At: "02:30", Zone: "America/New_York"}})
	if e != nil {
		t.Fatal(e)
	}
	*now = time.Date(2030, 3, 10, 7, 30, 0, 0, time.UTC)
	queueDue(t, s)
	if got := newest(t, s, tr.ID); got.Status != "accepted" || got.Reason != "schedule_due" {
		t.Fatalf("%+v", got)
	}
}

// limitDispatcher keeps how long each action was given.
type limitDispatcher struct {
	testDispatcher
	given map[string]time.Duration
}

func (d *limitDispatcher) Execute(ctx context.Context, t Trigger, r IncomingRequest) TriggerResult {
	deadline, _ := ctx.Deadline()
	d.given[t.Action] = time.Until(deadline).Round(time.Minute)
	return TriggerResult{Status: "completed", Outcome: "success"}
}

func TestRequestsGetTheDeployLimit(t *testing.T) {
	t.Parallel()
	ctx, s := context.Background(), testService(t, 10)
	s.cfg.RunTimeout = 45 * time.Minute
	now := clock(s, time.Date(2030, 1, 1, 2, 0, 0, 0, time.UTC))
	dailyTrigger(t, s, "b", "03:00")
	*now = now.Add(time.Hour)
	queueDue(t, s)
	d := &limitDispatcher{given: map[string]time.Duration{}}
	if ran, e := s.executeOne(ctx, d); !ran || e != nil {
		t.Fatal(ran, e)
	}
	if d.given["restart"] != 45*time.Minute {
		t.Fatal(d.given)
	}
}

// blockingDispatcher holds each request until it is released.
type blockingDispatcher struct {
	started chan string
	release chan struct{}
}

func (blockingDispatcher) Validate(context.Context, Trigger) error { return nil }
func (d blockingDispatcher) Execute(_ context.Context, t Trigger, _ IncomingRequest) TriggerResult {
	d.started <- t.StackID
	<-d.release
	return TriggerResult{Status: "completed", Outcome: "success"}
}
