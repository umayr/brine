package webhooks

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
)

func jobSchedule(stack, job, at string, every int) Trigger {
	return Trigger{Name: "Job " + job, StackID: stack, TargetID: "local", Action: ActionJob, Job: job, Enabled: true, Schedule: &DailySchedule{At: at, Zone: "UTC", Every: every}}
}

func saveJob(t *testing.T, s *Service, tr Trigger) Trigger {
	t.Helper()
	saved, secret, err := s.SaveTrigger(context.Background(), tr)
	if err != nil || secret != "" {
		t.Fatal(err, secret != "")
	}
	return saved
}

func jobRows(t *testing.T, s *Service, id string) []IncomingRequest {
	t.Helper()
	rows, err := s.Requests(context.Background(), id)
	testutil.OK(t, err)
	return rows
}

// runAll runs what is queued, and says when each run was due.
func runAll(t *testing.T, s *Service, result TriggerResult) (due []string) {
	t.Helper()
	d := &testDispatcher{execute: func(_ Trigger, r IncomingRequest) TriggerResult {
		due = append(due, r.CreatedAt.Format("15:04"))
		return result
	}}
	for {
		ran, err := s.executeOne(context.Background(), d)
		testutil.OK(t, err)
		if !ran {
			return due
		}
	}
}

var success = TriggerResult{Status: StatusCompleted, Outcome: OutcomeSuccess}

func utc(value string) time.Time {
	at, err := time.Parse("2006-01-02 15:04", value)
	if err != nil {
		panic(err)
	}
	return at
}

func TestJobIntervalsCountFromTheTime(t *testing.T) {
	t.Parallel()
	for every, want := range map[int]string{
		15: "12:05", 30: "11:50", 60: "11:50", 120: "10:50", 180: "09:50", 240: "08:50", 360: "06:50", 720: "00:50",
	} {
		got, err := (DailySchedule{At: "00:50", Zone: "UTC", Every: every}).Latest(utc("2030-01-02 12:19"))
		if err != nil || got.UTC().Format("15:04") != want {
			t.Errorf("every %d: %s %v, want %s", every, got.UTC().Format("15:04"), err, want)
		}
	}
	// At is one of the day's times, not the first: the ones before it run too.
	got, err := (DailySchedule{At: "23:50", Zone: "UTC", Every: 180}).Latest(utc("2030-01-02 03:00"))
	if err != nil || !got.Equal(utc("2030-01-02 02:50")) {
		t.Error(got, err)
	}
	for _, bad := range []DailySchedule{{At: "00:00", Zone: "UTC", Every: 10}, {At: "00:00", Zone: "UTC", Every: -15}, {At: "00:00", Zone: "UTC", Every: 1440}, {At: "00:00", Zone: "UTC", Every: 30, Day: "mon"}} {
		if bad.Valid() {
			t.Errorf("accepted %+v", bad)
		}
	}
}

// Every interval, minute by minute over both changes of the clocks: the newest
// due time never goes back, each comes once, and none is missing for longer
// than the hour that the clocks repeat or skip.
func TestJobIntervalsOverChangesOfTheClocks(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"2026-03-29 01:00", "2026-10-25 01:00"} {
		for _, every := range Intervals {
			schedule := DailySchedule{At: "00:15", Zone: "Europe/London", Every: every}
			seen := map[string]bool{}
			var last time.Time
			for now := utc(change).Add(-30 * time.Hour); now.Before(utc(change).Add(30 * time.Hour)); now = now.Add(time.Minute) {
				slot, err := schedule.Latest(now)
				testutil.OK(t, err)
				if slot.After(now) || slot.Before(last) {
					t.Fatalf("every %d at %s: %s after %s", every, now, slot, last)
				}
				if slot.Equal(last) {
					continue
				}
				key := schedule.key(slot)
				if seen[key] {
					t.Fatalf("every %d: %s is due twice", every, key)
				}
				seen[key] = true
				if gap := slot.Sub(last); !last.IsZero() && gap > time.Duration(every)*time.Minute+time.Hour {
					t.Fatalf("every %d: %s between %s and %s", every, gap, last, slot)
				}
				last = slot
			}
		}
	}
	hourly := DailySchedule{At: "00:15", Zone: "Europe/London", Every: 60}
	for _, tc := range []struct{ now, want string }{
		// 01:15 is skipped, and due when the clocks have gone on.
		{"2026-03-29 01:00", "2026-03-29 01:00"},
		{"2026-03-29 01:20", "2026-03-29 01:15"},
		// 01:15 comes twice and is due once, as a daily time is: here the
		// second time.
		{"2026-10-25 00:15", "2026-10-24 23:15"},
		{"2026-10-25 01:15", "2026-10-25 01:15"},
		{"2026-10-25 02:15", "2026-10-25 02:15"},
	} {
		if got, err := hourly.Latest(utc(tc.now)); err != nil || !got.Equal(utc(tc.want)) {
			t.Errorf("%s: %s %v, want %s", tc.now, got.UTC(), err, tc.want)
		}
	}
}

func TestJobScheduleRules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	for name, change := range map[string]func(*Trigger){
		"no schedule":        func(tr *Trigger) { tr.Schedule = nil },
		"no job":             func(tr *Trigger) { tr.Job = "" },
		"limit":              func(tr *Trigger) { tr.MaxAgeHours = 3 },
		"interval":           func(tr *Trigger) { tr.Schedule.Every = 45 },
		"shorter for deploy": func(tr *Trigger) { tr.Action, tr.Job = "deploy", "" },
	} {
		tr := jobSchedule("demo", "sync", "00:00", 30)
		change(&tr)
		if _, _, err := s.SaveTrigger(ctx, tr); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	backup := backupSchedule("demo", "03:00")
	backup.Schedule.Every = 30
	if _, _, err := s.SaveTrigger(ctx, backup); !errors.Is(err, ErrInvalid) {
		t.Fatal("a backup every half hour", err)
	}
	saved := saveJob(t, s, jobSchedule("demo", "sync", "00:00", 30))
	if !saved.NoEndDate || !saved.ExpiresAt.IsZero() || saved.MaxAgeHours != 0 {
		t.Fatalf("%+v", saved)
	}
	saveJob(t, s, jobSchedule("demo", "prune", "00:00", 30))
	saveJob(t, s, jobSchedule("other", "sync", "00:00", 30))
	if _, _, err := s.SaveTrigger(ctx, jobSchedule("demo", "sync", "01:00", 0)); !errors.Is(err, ErrJobTaken) {
		t.Fatal("a second schedule of one job", err)
	}
	if _, _, err := s.SaveTrigger(ctx, backupSchedule("demo", "03:00")); err != nil {
		t.Fatal("a backup of another job", err)
	}
	if _, _, err := s.SaveTrigger(ctx, jobSchedule("demo", "backup", "01:00", 0)); !errors.Is(err, ErrJobTaken) {
		t.Fatal("the stack's backup job", err)
	}
	stored, err := s.BackupTrigger(ctx, "demo")
	testutil.OK(t, err)
	stored.Job = "sync"
	if _, _, err := s.SaveTrigger(ctx, *stored); !errors.Is(err, ErrJobTaken) {
		t.Fatal("a backup of a scheduled job", err)
	}
	other := saved
	other.Job = "else"
	if _, _, err := s.SaveTrigger(ctx, other); !errors.Is(err, ErrConflict) {
		t.Fatal("a schedule's job changed", err)
	}
	if _, err := s.RotateTriggerSecret(ctx, saved.ID, saved.Version); !errors.Is(err, ErrConflict) {
		t.Fatal("a job schedule has no credential", err)
	}
	if got, err := s.JobSchedules(ctx, "demo"); err != nil || len(got) != 2 || got[0].Job != "prune" {
		t.Fatal(got, err)
	}
}

func TestJobRunsOncePerDueTimeAlsoAfterARestart(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "private")
	now := utc("2030-01-01 09:00")
	open := func() *Service {
		return openService(t, Config{Directory: dir, MaxPending: 10, Now: func() time.Time { return now }})
	}
	s := open()
	tr := saveJob(t, s, jobSchedule("demo", "sync", "00:15", 60))
	now = utc("2030-01-01 09:15")
	queueDue(t, s)
	if due := runAll(t, s, success); len(due) != 1 {
		t.Fatal(due)
	}
	testutil.OK(t, s.Close())
	s = open()
	now = now.Add(time.Minute)
	queueDue(t, s)
	if due := runAll(t, s, success); len(due) != 0 {
		t.Fatal("ran again after a restart", due)
	}
	// Off for a day: the newest due time alone.
	testutil.OK(t, s.Close())
	now = utc("2030-01-02 14:40")
	s = open()
	queueDue(t, s)
	if due := runAll(t, s, success); len(due) != 1 || due[0] != "14:15" {
		t.Fatal(due)
	}
	if rows := jobRows(t, s, tr.ID); len(rows) != 1 {
		t.Fatal("kept", rows)
	}
	// The clocks are set back: nothing runs twice.
	now = utc("2030-01-02 13:20")
	queueDue(t, s)
	if due := runAll(t, s, success); len(due) != 0 {
		t.Fatal(due)
	}
}

// What was missed by more than the hour of a longer interval is recorded once.
func TestJobMissedTime(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	now := clock(s, utc("2030-01-01 00:00"))
	tr := saveJob(t, s, jobSchedule("demo", "sync", "00:50", 180))
	*now = utc("2030-01-01 05:00")
	queueDue(t, s)
	*now = now.Add(time.Minute)
	queueDue(t, s)
	if rows := jobRows(t, s, tr.ID); len(rows) != 1 || rows[0].Reason != ReasonScheduleMissed || rows[0].CreatedAt != utc("2030-01-01 03:50") {
		t.Fatal(rows)
	}
	*now = utc("2030-01-01 06:50")
	queueDue(t, s)
	if due := runAll(t, s, success); len(due) != 1 || due[0] != "06:50" {
		t.Fatal(due)
	}
}

func TestJobStillRunningLeavesTimesOutQuietly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	now := clock(s, utc("2030-01-01 09:50"))
	tr := saveJob(t, s, jobSchedule("demo", "sync", "00:00", 15))
	*now = utc("2030-01-01 10:00")
	queueDue(t, s)
	running, err := s.with(nil).claimIncoming(ctx)
	testutil.OK(t, err)
	for _, at := range []string{"10:15", "10:30"} {
		*now = utc("2030-01-01 " + at)
		queueDue(t, s)
	}
	if rows := jobRows(t, s, tr.ID); len(rows) != 1 {
		t.Fatal("a time was recorded while it ran", rows)
	}
	if _, err := s.RunJobNow(ctx, tr.ID); !errors.Is(err, ErrBusy) {
		t.Fatal("two runs of one job", err)
	}
	*now = utc("2030-01-01 10:40")
	testutil.OK(t, s.finishIncoming(running, success))
	// 10:30 came while it ran.
	queueDue(t, s)
	if due := runAll(t, s, success); len(due) != 0 {
		t.Fatal(due)
	}
	*now = utc("2030-01-01 10:45")
	queueDue(t, s)
	if due := runAll(t, s, success); len(due) != 1 || due[0] != "10:45" {
		t.Fatal(due)
	}
	if n, err := count(ctx, s.db, "SELECT COUNT(*) FROM events WHERE json_extract(CAST(payload AS TEXT),'$.type')='schedule.skipped'"); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestTwoJobsOfAStackAtOneTimeRunOneAfterTheOther(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	now := clock(s, utc("2030-01-01 02:00"))
	a, b := saveJob(t, s, jobSchedule("demo", "a", "03:00", 0)), saveJob(t, s, jobSchedule("demo", "b", "03:00", 0))
	*now = utc("2030-01-01 03:00")
	queueDue(t, s)
	first, err := s.with(nil).claimIncoming(ctx)
	testutil.OK(t, err)
	if _, err := s.with(nil).claimIncoming(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatal("two runs on one stack", err)
	}
	testutil.OK(t, s.finishIncoming(first, success))
	if due := runAll(t, s, success); len(due) != 1 {
		t.Fatal(due)
	}
	for _, id := range []string{a.ID, b.ID} {
		if r := newest(t, s, id); r.Outcome != OutcomeSuccess {
			t.Fatal(r)
		}
	}
}

// A job holds back no deploy: what comes from outside is queued behind the one
// that runs, and before those that wait.
func TestJobHoldsBackNoDeploy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	now := clock(s, utc("2030-01-01 02:00"))
	hook, key := testTrigger(t, s)
	saveJob(t, s, jobSchedule(hook.StackID, "a", "03:00", 0))
	saveJob(t, s, jobSchedule(hook.StackID, "b", "03:00", 0))
	backup := saveBackup(t, s, backupSchedule(hook.StackID, "23:00"))
	*now = utc("2030-01-01 03:00")
	queueDue(t, s)
	running, err := s.with(nil).claimIncoming(ctx)
	testutil.OK(t, err)
	if _, err := acceptRequest(s, hook, key, `{"id":"ci"}`, &testDispatcher{}); err != nil {
		t.Fatal("refused while a job ran", err)
	}
	if _, err := s.BackUpNow(ctx, backup.ID); !errors.Is(err, ErrBusy) {
		t.Fatal("the deploy that is queued holds the backup", err)
	}
	testutil.OK(t, s.finishIncoming(running, success))
	next, err := s.with(nil).claimIncoming(ctx)
	testutil.OK(t, err)
	if next.TriggerID != hook.ID {
		t.Fatal("a job went before the deploy", next.Binding.Action)
	}
}

func TestJobAfterAnUnknownOutcomeWaitsForAPerson(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	now := clock(s, utc("2030-01-01 09:50"))
	sync, prune := saveJob(t, s, jobSchedule("demo", "sync", "00:00", 15)), saveJob(t, s, jobSchedule("demo", "prune", "00:05", 15))
	*now = utc("2030-01-01 10:00")
	queueDue(t, s)
	runAll(t, s, TriggerResult{Status: StatusUnknown})
	for _, at := range []string{"10:05", "10:15", "10:20", "10:35"} {
		*now = utc("2030-01-01 " + at)
		queueDue(t, s)
		if due := runAll(t, s, success); len(due) != 0 {
			t.Fatal("ran after an unknown outcome", due)
		}
	}
	// The job's own says it; the other one says once that it waits.
	if rows := jobRows(t, s, sync.ID); len(rows) != 1 || rows[0].Status != StatusUnknown {
		t.Fatal(rows)
	}
	rows := jobRows(t, s, prune.ID)
	if len(rows) != 1 || rows[0].Reason != ReasonScheduleBusy {
		t.Fatal(rows)
	}
	unknown := newest(t, s, sync.ID)
	*now = utc("2030-01-01 10:40")
	testutil.OK(t, s.ResolveRequest(ctx, unknown.ID, unknown.UpdatedAt))
	queueDue(t, s)
	runAll(t, s, success)
	*now = utc("2030-01-01 10:45")
	queueDue(t, s)
	if due := runAll(t, s, success); len(due) != 1 || due[0] != "10:45" {
		t.Fatal(due)
	}
}

// Every 15 minutes for 30 days: one success is kept, and every failure.
func TestJobRunsAreThinned(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	now := clock(s, utc("2030-01-01 00:00"))
	tr := saveJob(t, s, jobSchedule("demo", "sync", "00:00", 15))
	tick := func(result TriggerResult) {
		*now = now.Add(15 * time.Minute)
		queueDue(t, s)
		runAll(t, s, result)
	}
	for range 3 {
		tick(TriggerResult{Status: StatusCompleted, Outcome: "failure"})
		for range 50 {
			tick(success)
		}
	}
	if rows := jobRows(t, s, tr.ID); len(rows) != 4 || rows[0].Outcome != OutcomeSuccess {
		t.Fatal(len(rows))
	}
	// The same refusal, of which nothing was sent, is kept once.
	for range 5 {
		tick(TriggerResult{Status: StatusRejected, Reason: "unknown_job"})
	}
	if rows := jobRows(t, s, tr.ID); len(rows) != 5 || rows[0].Reason != "unknown_job" {
		t.Fatal(len(rows))
	}
	// Retention keeps the newest, and the newest success.
	*now = now.Add(90 * 24 * time.Hour)
	testutil.OK(t, s.prune(ctx))
	if rows := jobRows(t, s, tr.ID); len(rows) != 2 {
		t.Fatal(len(rows), rows)
	}
	if r, err := s.LastRan(ctx, tr.ID); err != nil || r == nil || r.Reason != "unknown_job" {
		t.Fatal(r, err)
	}
}

func TestRunJobNow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	clock(s, utc("2030-01-01 00:00"))
	tr := saveJob(t, s, jobSchedule("demo", "sync", "12:00", 0))
	other := saveJob(t, s, jobSchedule("demo", "prune", "12:00", 0))
	r, err := s.RunJobNow(ctx, tr.ID)
	testutil.OK(t, err)
	if r.Reason != ReasonJobRequested || r.BackupID != "" || r.Binding.Job != "sync" {
		t.Fatal(r)
	}
	if _, err := s.RunJobNow(ctx, tr.ID); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	if _, err := s.RunJobNow(ctx, other.ID); err != nil {
		t.Fatal("another job of the stack waits its turn", err)
	}
	other.Enabled = false
	other = saveJob(t, s, other)
	if _, err := s.RunJobNow(ctx, other.ID); !errors.Is(err, ErrConflict) {
		t.Fatal("ran a schedule that is off", err)
	}
}

// What an earlier Brine saved reads as it did: a schedule has no interval, and
// is saved as it was.
func TestScheduleSavedBeforeIntervals(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	now := clock(s, utc("2030-01-01 00:00"))
	saved := saveBackup(t, s, backupSchedule("demo", "03:00"))
	var config string
	testutil.OK(t, s.db.QueryRow("SELECT CAST(config AS TEXT) FROM triggers WHERE id=?", saved.ID).Scan(&config))
	if strings.Contains(config, "every") {
		t.Fatal(config)
	}
	var old DailySchedule
	testutil.OK(t, json.Unmarshal([]byte(`{"at":"03:00","zone":"UTC"}`), &old))
	if old != *saved.Schedule {
		t.Fatal(old)
	}
	*now = utc("2030-01-01 03:00")
	queueDue(t, s)
	if r := lastBackup(t, s, saved.ID); r.IdempotencyKey != "daily:2030-01-01" {
		t.Fatal(r.IdempotencyKey)
	}
}
