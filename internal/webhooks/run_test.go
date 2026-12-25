package webhooks

import (
	"context"
	"testing"
	"time"
)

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
	tr, _, e := s.SaveTrigger(context.Background(), Trigger{Name: stack, StackID: stack, TargetID: "local", Action: "restart", Enabled: true, Schedule: &DailySchedule{at, "UTC"}})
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
	ctx := context.Background()
	s := testService(t, 10)
	now := time.Date(2030, 1, 1, 2, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	a, b, c := dailyTrigger(t, s, "a", "03:00"), dailyTrigger(t, s, "b", "03:00"), dailyTrigger(t, s, "c", "03:00")
	now = time.Date(2030, 1, 1, 3, 0, 0, 0, time.UTC)
	if e := s.with(nil).queueSchedules(ctx, now); e != nil {
		t.Fatal(e)
	}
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
	now = now.Add(20 * time.Minute)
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
	for wait, want := range map[time.Duration]RequestStatus{LateLimit: StatusCompleted, LateLimit + time.Second: StatusCancelled} {
		ctx := context.Background()
		s := testService(t, 10)
		now := time.Date(2030, 1, 1, 2, 0, 0, 0, time.UTC)
		s.now = func() time.Time { return now }
		first, second := dailyTrigger(t, s, "a", "03:00"), dailyTrigger(t, s, "a", "03:00")
		slot := time.Date(2030, 1, 1, 3, 0, 0, 0, time.UTC)
		now = slot
		if e := s.with(nil).queueSchedules(ctx, now); e != nil {
			t.Fatal(e)
		}
		started, release := make(chan string, 2), make(chan struct{})
		d := blockingDispatcher{started: started, release: release}
		if ran, e := s.with(d).startOne(ctx); !ran || e != nil {
			t.Fatal(ran, e)
		}
		<-started
		if ran, e := s.with(d).startOne(ctx); ran || e != nil {
			t.Fatal("two requests of one stack ran at once", ran, e)
		}
		now = slot.Add(wait)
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

// A backup that finds its stack busy stays queued and runs when it is free.
func TestScheduleWaitsForOthersWorkOnItsStack(t *testing.T) {
	ctx := context.Background()
	s := testService(t, 10)
	now := time.Date(2030, 1, 1, 9, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	tr := saveBackup(t, s, backupSchedule("demo", "10:00"))
	now = now.Add(time.Hour)
	if e := s.with(nil).queueSchedules(ctx, now); e != nil {
		t.Fatal(e)
	}
	busy := true
	d := busyDispatcher{busy: &busy}
	if ran, e := s.executeOne(ctx, d); ran || e != nil {
		t.Fatal(ran, e)
	}
	if got := newest(t, s, tr.ID); got.Status != "accepted" {
		t.Fatalf("%+v", got)
	}
	busy = false
	now = now.Add(20 * time.Minute)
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
	for late, want := range map[time.Duration]RequestStatus{10 * time.Minute: StatusAccepted, LateLimit + time.Minute: StatusCancelled} {
		ctx := context.Background()
		s := testService(t, 10)
		now := time.Date(2030, 1, 1, 2, 0, 0, 0, time.UTC)
		s.now = func() time.Time { return now }
		tr := dailyTrigger(t, s, "a", "03:00")
		now = time.Date(2030, 1, 1, 3, 0, 0, 0, time.UTC).Add(late)
		for range 2 {
			if e := s.with(nil).queueSchedules(ctx, now); e != nil {
				t.Fatal(e)
			}
		}
		rows, e := s.Requests(ctx, tr.ID)
		if e != nil || len(rows) != 1 || rows[0].Status != want || (want == "cancelled" && rows[0].Reason != "schedule_missed") {
			t.Fatal(late, rows, e)
		}
	}
}

func TestScheduleTheClocksSkippedRunsAfterTheGap(t *testing.T) {
	ctx := context.Background()
	s := testService(t, 10)
	now := time.Date(2030, 3, 9, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	tr, _, e := s.SaveTrigger(ctx, Trigger{Name: "gap", StackID: "a", TargetID: "local", Action: "restart", Enabled: true, Schedule: &DailySchedule{"02:30", "America/New_York"}})
	if e != nil {
		t.Fatal(e)
	}
	now = time.Date(2030, 3, 10, 7, 30, 0, 0, time.UTC)
	if e := s.with(nil).queueSchedules(ctx, now); e != nil {
		t.Fatal(e)
	}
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
	ctx, s := context.Background(), testService(t, 10)
	s.cfg.RunTimeout = 45 * time.Minute
	now := time.Date(2030, 1, 1, 2, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	saveBackup(t, s, backupSchedule("a", "03:00"))
	dailyTrigger(t, s, "b", "03:00")
	now = now.Add(time.Hour)
	if e := s.with(nil).queueSchedules(ctx, now); e != nil {
		t.Fatal(e)
	}
	d := &limitDispatcher{given: map[string]time.Duration{}}
	for range 2 {
		if ran, e := s.executeOne(ctx, d); !ran || e != nil {
			t.Fatal(ran, e)
		}
	}
	if d.given["restart"] != 45*time.Minute || d.given[ActionBackup] != backupRunTimeout {
		t.Fatal(d.given)
	}
}
