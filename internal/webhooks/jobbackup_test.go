package webhooks

import (
	"context"
	"errors"
	"testing"
	"time"
)

func backupSchedule(stack, at string) Trigger {
	return Trigger{Name: "Backup of " + stack, StackID: stack, TargetID: "local", Action: ActionBackup, Job: "backup", Enabled: true, Schedule: &DailySchedule{At: at, Zone: "UTC"}}
}

func saveBackup(t *testing.T, s *Service, tr Trigger) Trigger {
	t.Helper()
	saved, secret, err := s.SaveTrigger(context.Background(), tr)
	if err != nil || secret != "" {
		t.Fatal(err, secret != "")
	}
	return saved
}

func lastBackup(t *testing.T, s *Service, id string) IncomingRequest {
	t.Helper()
	r, err := s.LastBackup(context.Background(), id)
	if err != nil || r == nil {
		t.Fatal("no run recorded", err)
	}
	return *r
}

func TestBackupScheduleRules(t *testing.T) {
	ctx := context.Background()
	s := testService(t, 10)
	now := time.Date(2030, 1, 1, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	for name, change := range map[string]func(*Trigger){
		"no job":      func(tr *Trigger) { tr.Job = "" },
		"no schedule": func(tr *Trigger) { tr.Schedule = nil },
		"bad limit":   func(tr *Trigger) { tr.MaxAgeHours = -1 },
		"job elsewhere": func(tr *Trigger) {
			tr.Action = "deploy"
		},
	} {
		tr := backupSchedule("demo", "10:05")
		change(&tr)
		if _, _, err := s.SaveTrigger(ctx, tr); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	saved := saveBackup(t, s, backupSchedule("demo", "10:05"))
	if !saved.NoEndDate || !saved.ExpiresAt.IsZero() || saved.MaxAgeHours != DefaultBackupMaxAgeHours {
		t.Fatalf("%+v", saved)
	}
	if _, _, err := s.SaveTrigger(ctx, backupSchedule("demo", "11:00")); !errors.Is(err, ErrConflict) {
		t.Fatal("a second backup of one stack", err)
	}
	if _, err := s.RotateTriggerSecret(ctx, saved.ID, saved.Version); !errors.Is(err, ErrConflict) {
		t.Fatal("a backup has no credential", err)
	}
	// It still runs long after a trigger would have expired.
	now = time.Date(2031, 1, 1, 10, 5, 0, 0, time.UTC)
	if err := s.with(nil).queueSchedules(ctx, now); err != nil {
		t.Fatal(err)
	}
	d := &testDispatcher{}
	if _, err := s.executeOne(ctx, d); err != nil {
		t.Fatal(err)
	}
	s.incoming.beside.Wait()
	if d.calls != 1 {
		t.Fatal("did not run", d.calls)
	}
}

func TestBackupRunsAreRecordedAsWhatTheyAre(t *testing.T) {
	ctx := context.Background()
	s := testService(t, 10)
	now := time.Date(2030, 1, 1, 9, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	tr := saveBackup(t, s, backupSchedule("demo", "10:00"))
	tick := func(at time.Time) {
		t.Helper()
		now = at
		if err := s.with(nil).queueSchedules(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	execute := func(result TriggerResult) {
		t.Helper()
		var id string
		d := &testDispatcher{execute: func(_ Trigger, r IncomingRequest) TriggerResult { id = r.BackupID; return result }}
		if _, err := s.executeOne(ctx, d); err != nil {
			t.Fatal(err)
		}
		s.incoming.beside.Wait()
		if id == "" || id != lastBackup(t, s, tr.ID).BackupID {
			t.Fatal("the job's ID is not the recorded one", id)
		}
	}

	// Brine saw no minute at or before 10:00: the run is recorded and not made up.
	tick(time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC))
	got := lastBackup(t, s, tr.ID)
	if got.Status != "cancelled" || got.Reason != "schedule_missed" || got.BackupID != "" || got.CreatedAt.Hour() != 10 {
		t.Fatalf("missed: %+v", got)
	}
	d := &testDispatcher{}
	if ran, err := s.executeOne(ctx, d); ran || err != nil {
		t.Fatal("a missed run was caught up", ran, err)
	}

	tick(time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC))
	execute(TriggerResult{Status: "completed", Outcome: "success"})
	first := lastBackup(t, s, tr.ID)
	if first.Outcome != "success" {
		t.Fatalf("%+v", first)
	}

	// An unknown outcome is kept and holds the stack: nothing is sent again.
	tick(time.Date(2030, 1, 3, 10, 0, 0, 0, time.UTC))
	execute(TriggerResult{Status: "unknown"})
	unknown := lastBackup(t, s, tr.ID)
	if unknown.Status != "unknown" || unknown.Outcome != "unknown" || unknown.BackupID == first.BackupID {
		t.Fatalf("%+v", unknown)
	}
	if _, err := s.BackUpNow(ctx, tr.ID); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	tick(time.Date(2030, 1, 4, 10, 0, 0, 0, time.UTC))
	if got := lastBackup(t, s, tr.ID); got.Status != "cancelled" || got.Reason != "schedule_busy" {
		t.Fatalf("busy: %+v", got)
	}
	if ran, err := s.executeOne(ctx, d); ran || err != nil {
		t.Fatal("sent while unresolved", ran, err)
	}

	// The newest run and the newest success outlast the journal's retention.
	now = now.Add(60 * 24 * time.Hour)
	if err := s.prune(ctx); err != nil {
		t.Fatal(err)
	}
	if got := lastBackup(t, s, tr.ID); got.Reason != "schedule_busy" {
		t.Fatalf("pruned: %+v", got)
	}
	if got, err := s.LastBackupSuccess(ctx, tr.ID); err != nil || got == nil || got.ID != first.ID {
		t.Fatal("the last success was pruned", got, err)
	}
	if rows, err := s.Requests(ctx, tr.ID); err != nil || len(rows) != 3 {
		t.Fatal("expected the success, the unresolved and the newest", len(rows), err)
	}
}

// A long backup neither blocks the queue nor, when Brine stops or restarts, is
// taken for finished or sent again.
func TestBackupRunsBesideTheQueue(t *testing.T) {
	ctx := context.Background()
	s := testService(t, 10)
	now := time.Date(2030, 1, 1, 9, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	a, b := saveBackup(t, s, backupSchedule("a", "10:00")), saveBackup(t, s, backupSchedule("b", "10:00"))
	now = now.Add(time.Hour)
	if err := s.with(nil).queueSchedules(ctx, now); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	started := make(chan string, 2)
	d := blockingDispatcher{started: started, release: release}
	for range 2 {
		if ran, err := s.with(d).startOne(ctx); !ran || err != nil {
			t.Fatal(ran, err)
		}
	}
	<-started
	<-started
	for _, tr := range []Trigger{a, b} {
		if got := lastBackup(t, s, tr.ID); got.Status != "running" {
			t.Fatalf("%+v", got)
		}
	}
	// A restart while they run.
	if err := s.recoverIncoming(ctx); err != nil {
		t.Fatal(err)
	}
	close(release)
	s.incoming.beside.Wait()
	for _, tr := range []Trigger{a, b} {
		if got := lastBackup(t, s, tr.ID); got.Status != "unknown" || got.Reason != "restart_requires_inspection" {
			t.Fatalf("%+v", got)
		}
	}
	if ran, err := s.executeOne(ctx, d); ran || err != nil {
		t.Fatal("replayed", ran, err)
	}
}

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
