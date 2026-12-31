package deploys

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

var savable = []string{"db", "files", "media"}

// savetable is a timetable whose stack's services have their data saved by a
// schedule. Its job "backup" has none unless a test gives it one.
type savetable struct {
	*timetable
	// saves are the services of each save that reached the host.
	saves [][]string
	// onSave, when set, runs as a save reaches the host.
	onSave func()
}

func savedAt(service string, s host.JobSchedule) *agentapi.DeployedSave {
	schedule := &agentapi.JobSchedule{At: s.At, Day: s.Day, Zone: s.Zone}
	if s.Every > 0 {
		schedule.Every = durationpb.New(s.Every)
	}
	return &agentapi.DeployedSave{Service: service, Schedule: schedule}
}

// newSavetable is the rig before anything is deployed.
func newSavetable(t *testing.T, start string, saves []*agentapi.DeployedSave, with ...func(*Deps)) *savetable {
	t.Helper()
	sv := &savetable{timetable: newTimetable(t, start, host.JobSchedule{}, with...)}
	sv.host.Images = []*agentapi.PlannedImage{{Services: savable, Jobs: []string{"backup"}, Snapshots: savable}}
	for _, service := range savable {
		sv.host.Steps = append(sv.host.Steps, &agentapi.PlannedSnapshot{Service: service, Action: "save"})
	}
	sv.host.Jobs.Saves = saves
	starts := sv.host.OnApply
	sv.host.OnApply = func() {
		starts()
		if req := sv.host.Applied.GetRequest(); req.GetAction() == agentapi.DeployAction_DEPLOY_ACTION_SAVE {
			sv.saves = append(sv.saves, req.GetServices())
			if sv.onSave != nil {
				sv.onSave()
			}
		}
	}
	return sv
}

// running has the services run on the host.
func (sv *savetable) running() {
	sv.host.Existing = nil
	for _, service := range savable {
		sv.host.Existing = append(sv.host.Existing, &agentapi.Container{Id: "c-" + service, Name: "web-" + service, Stack: "web", State: "running",
			Labels: map[string]string{"dill.stack": "web", "dill.service": service}})
	}
}

// saving is newSavetable with the stack deployed, its services running and its
// list read.
func saving(t *testing.T, start string, saves []*agentapi.DeployedSave, with ...func(*Deps)) *savetable {
	t.Helper()
	sv := newSavetable(t, start, saves, with...)
	sv.redeploy(t)
	sv.running()
	return sv
}

// stamp has the records of the clock's saves say the test's time: a record says
// the machine's, which is before any time here.
func (sv *savetable) stamp(t *testing.T) {
	t.Helper()
	all, err := sv.Requests.Store.List("web")
	testutil.OK(t, err)
	for _, r := range all {
		if r.Scheduled && r.ActionName() == hostdeploy.ActionSave && r.SentAt != nil && r.SentAt.Year() < 2031 {
			at := sv.at.at
			r.SentAt = &at
			testutil.OK(t, sv.Requests.Store.Save(r))
		}
	}
}

func (sv *savetable) to(t *testing.T, at string) {
	t.Helper()
	sv.timetable.to(t, at)
	sv.stamp(t)
}

// sends are the saves that reached the host, each as its services.
func (sv *savetable) sends(t *testing.T, when string, want ...string) {
	t.Helper()
	var got []string
	for _, services := range sv.saves {
		got = append(got, strings.Join(services, "+"))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s: saves %q, want %q", when, got, want)
	}
}

func (sv *savetable) stateOf(t *testing.T, service string) Scheduled {
	t.Helper()
	i := slices.IndexFunc(sv.host.Jobs.Saves, func(s *agentapi.DeployedSave) bool { return s.GetService() == service })
	s := sv.host.Jobs.Saves[i].GetSchedule()
	return sv.SaveScheduleOf(sv.stack(t), service, host.JobSchedule{Every: s.GetEvery().AsDuration(), At: s.GetAt(), Day: s.GetDay(), Zone: s.GetZone()})
}

func (sv *savetable) notMissed(t *testing.T, when string) {
	t.Helper()
	if o := sv.overdueSaves(sv.stack(t)); len(o) > 0 {
		t.Fatalf("%s: missed %v", when, o)
	}
}

func (sv *savetable) missed(t *testing.T, service, why string) {
	t.Helper()
	if o, ok := sv.overdueSaves(sv.stack(t))[service]; !ok || why != "" && o.Why != why {
		t.Fatalf("%s: missed %v %v, want %q", service, o, ok, why)
	}
}

func dbAndFiles() []*agentapi.DeployedSave {
	return []*agentapi.DeployedSave{savedAt("db", quarterly), savedAt("files", quarterly)}
}

func TestSavesDueAtOneMomentAreOneRequest(t *testing.T) {
	t.Parallel()
	sv := saving(t, monday, append(dbAndFiles(), savedAt("media", every(time.Hour))))
	sv.sends(t, "deployed")
	sv.to(t, "2031-03-10T10:15:00Z")
	sv.sends(t, "two due", "db+files")
	sv.to(t, "2031-03-10T11:00:00Z")
	sv.sends(t, "all three due", "db+files", "db+files+media")
	req := sv.host.Applied.GetRequest()
	if req.GetAction() != agentapi.DeployAction_DEPLOY_ACTION_SAVE {
		t.Fatal(req)
	}
	records, err := sv.Records("web")
	testutil.OK(t, err)
	n := 0
	for _, r := range records {
		if r.ActionName() == hostdeploy.ActionSave {
			n++
			if !r.Scheduled || r.Actor != scheduleActor {
				t.Fatal("who asked", r.Scheduled, r.Actor)
			}
		}
	}
	if n != 2 {
		t.Fatal(n, "records")
	}
}

func TestSavesOfOtherTimesGoApart(t *testing.T) {
	t.Parallel()
	sv := saving(t, monday, []*agentapi.DeployedSave{savedAt("db", quarterly), savedAt("files", host.JobSchedule{Every: time.Hour, At: "00:07"})})
	sv.to(t, "2031-03-10T10:15:00Z")
	sv.sends(t, "in the order of their times", "files", "db")
}

func TestASaveOfATimeRunsOnce(t *testing.T) {
	t.Parallel()
	sv := saving(t, monday, dbAndFiles())
	before, err := os.ReadFile(sv.deps.ScheduleFile)
	testutil.OK(t, err)
	sv.to(t, "2031-03-10T10:15:00Z")
	sv.to(t, "2031-03-10T10:16:00Z")
	sv.restart(t)
	sv.sends(t, "restarted after", "db+files")
	// Brine ended before it noted what it sent: its record says it ran.
	testutil.OK(t, os.WriteFile(sv.deps.ScheduleFile, before, 0o600))
	sv.restart(t)
	sv.sends(t, "restarted with nothing noted", "db+files")
	sv.notMissed(t, "restarted")
	sv.to(t, "2031-03-10T10:30:00Z")
	sv.sends(t, "the next time", "db+files", "db+files")
}

func TestALostSaveIsAskedAfterBeforeAnythingIsSent(t *testing.T) {
	t.Parallel()
	sv := saving(t, monday, dbAndFiles())
	// The host takes the save and its answer is lost.
	sv.onSave = func() { sv.host.ApplyErr = unreachable() }
	sv.host.Answered = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: "running"}}}
	sv.to(t, "2031-03-10T10:15:00Z")
	sv.to(t, "2031-03-10T10:16:00Z")
	sv.to(t, "2031-03-10T10:18:00Z")
	sv.sends(t, "no answer yet", "db+files")
	sv.host.ApplyErr, sv.onSave = nil, nil
	sv.host.Answered = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: "succeeded"}}}
	sv.to(t, "2031-03-10T10:25:00Z")
	sv.sends(t, "answered", "db+files")
	sv.notMissed(t, "answered")
	sv.to(t, "2031-03-10T10:30:00Z")
	sv.sends(t, "the next time", "db+files", "db+files")
}

func TestADeployHoldsSavesBack(t *testing.T) {
	t.Parallel()
	sv := saving(t, monday, dbAndFiles())
	hold := func(waits bool) {
		testutil.OK(t, sv.held.change("web", func(w *stackWaits) error {
			w.Deploy = nil
			if waits {
				w.Deploy = &Held{Runs: []hostdeploy.HeldRun{{ID: runOne, Job: "migrate"}}}
			}
			return nil
		}))
	}
	hold(true)
	sv.to(t, "2031-03-10T10:15:00Z")
	sv.to(t, "2031-03-10T10:16:00Z")
	sv.sends(t, "held")
	hold(false)
	sv.to(t, "2031-03-10T10:20:00Z")
	sv.sends(t, "over", "db+files")
	hold(true)
	sv.to(t, "2031-03-10T10:30:00Z")
	sv.to(t, "2031-03-10T10:45:00Z")
	sv.notMissed(t, "left for a deploy")
	sv.sends(t, "left", "db+files")
}

func TestASaveWaitsForTheStackUntilTheLimit(t *testing.T) {
	t.Parallel()
	sv := saving(t, monday, dbAndFiles())
	release, err := sv.Hold(t.Context(), "web")
	testutil.OK(t, err)
	sv.to(t, "2031-03-10T10:15:00Z")
	sv.sends(t, "the stack is taken")
	if got := sv.stateOf(t, "db"); got.Why != whyBusy {
		t.Fatal(got)
	}
	release()
	sv.to(t, "2031-03-10T10:17:00Z")
	sv.sends(t, "free", "db+files")

	release, err = sv.Hold(t.Context(), "web")
	testutil.OK(t, err)
	defer release()
	sv.to(t, "2031-03-10T10:30:00Z")
	sv.to(t, "2031-03-10T10:45:01Z")
	sv.missed(t, "db", whyBusy)
	sv.missed(t, "files", whyBusy)
}

func TestADeclinedSaveIsAskedAgain(t *testing.T) {
	t.Parallel()
	sv := saving(t, monday, dbAndFiles())
	sv.host.ApplyRefusal = &agentapi.Refusal{Reason: "stack_busy"}
	sv.to(t, "2031-03-10T10:15:00Z")
	sv.sends(t, "declined", "db+files")
	sv.host.ApplyRefusal = nil
	sv.to(t, "2031-03-10T10:16:00Z")
	sv.sends(t, "asked again", "db+files", "db+files")
	sv.notMissed(t, "asked again")
}

func TestARunOfAJobLeavesASaveOutWithoutSayingMissed(t *testing.T) {
	t.Parallel()
	for name, hold := range map[string]func(*savetable){
		"the host declines": func(sv *savetable) { sv.host.ApplyRefusal = &agentapi.Refusal{Reason: "job_running"} },
		"the plan says": func(sv *savetable) {
			sv.job().Current = &agentapi.JobRun{Id: runOne, Job: "backup", State: agentapi.JobRunState_JOB_RUN_STATE_RUNNING}
			sv.host.PlanRuns = []*agentapi.PlannedRun{planned(runOne, "backup", agentapi.JobOnDeploy_JOB_ON_DEPLOY_WAIT)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sv := saving(t, monday, dbAndFiles())
			hold(sv)
			sv.to(t, "2031-03-10T10:15:00Z")
			sv.to(t, "2031-03-10T10:16:00Z")
			if got := sv.stateOf(t, "db"); got.Why != whyRuns {
				t.Fatal(got)
			}
			sent := len(sv.saves)
			sv.to(t, "2031-03-10T10:30:01Z")
			sv.notMissed(t, "a job runs")
			sv.host.ApplyRefusal, sv.host.PlanRuns, sv.job().Current = nil, nil, nil
			sv.to(t, "2031-03-10T10:45:00Z")
			if len(sv.saves) <= sent {
				t.Fatal("not saved once the job ended", sv.saves)
			}
		})
	}
}

func TestNothingRunningIsNotSavedAndNotMissed(t *testing.T) {
	t.Parallel()
	sv := saving(t, monday, dbAndFiles())
	sv.host.Existing = nil
	sv.to(t, "2031-03-10T10:15:00Z")
	sv.running()
	sv.to(t, "2031-03-10T10:16:00Z")
	sv.sends(t, "stopped then")
	sv.notMissed(t, "stopped")
	sv.to(t, "2031-03-10T10:30:00Z")
	sv.sends(t, "the next time", "db+files")
}

func TestARefusedSaveIsFinalForItsTime(t *testing.T) {
	t.Parallel()
	var audited []bool
	var named [][]string
	sv := saving(t, monday, dbAndFiles(), func(d *Deps) {
		d.AuditSave = func(_ *store.Stack, services []string) func(bool) {
			named = append(named, services)
			return func(ok bool) { audited = append(audited, ok) }
		}
	})
	sv.host.ReadOnly = true
	sv.to(t, "2031-03-10T10:15:00Z")
	sv.missed(t, "db", "")
	sv.missed(t, "files", "")
	sv.host.ReadOnly = false
	sv.to(t, "2031-03-10T10:16:00Z")
	sv.sends(t, "refused")
	sv.to(t, "2031-03-10T10:30:00Z")
	sv.sends(t, "the next time", "db+files")
	sv.notMissed(t, "saved since")
	if !slices.Equal(audited, []bool{false, true}) || !slices.Equal(named[1], []string{"db", "files"}) {
		t.Fatal(audited, named)
	}
}

// A save that ran and failed is told of by its record, so its time is not sent
// again.
func TestAFailedSaveIsNotSentAgain(t *testing.T) {
	t.Parallel()
	sv := saving(t, monday, dbAndFiles())
	sv.host.Outcome = "failed"
	sv.to(t, "2031-03-10T10:15:00Z")
	sv.to(t, "2031-03-10T10:20:00Z")
	sv.sends(t, "failed", "db+files")
	sv.notMissed(t, "it ran")
}

func TestASaveByHandMakesUpForAMissedTime(t *testing.T) {
	t.Parallel()
	sv := saving(t, monday, dbAndFiles())
	sv.host.ReadOnly = true
	sv.to(t, "2031-03-10T10:15:00Z")
	sv.host.ReadOnly = false
	out, err := sv.automate(t.Context(), "web", hostdeploy.PlanInput{Actor: "admin", Action: hostdeploy.ActionSave}, nil)
	if err != nil || !out.Sent {
		t.Fatal(out, err)
	}
	sv.missed(t, "db", "")
	// The record says the machine's time, which is before the one missed.
	sent := instant(t, "2031-03-10T10:20:00Z")
	out.Record.SentAt = &sent
	testutil.OK(t, sv.Requests.Store.Save(out.Record))
	sv.notMissed(t, "saved by hand")
}

func TestPauseAndResumeASave(t *testing.T) {
	t.Parallel()
	sv := saving(t, monday, dbAndFiles())
	testutil.OK(t, sv.PauseSave(t.Context(), "web", "sam", "db"))
	if !sv.savesBySchedule(sv.stack(t)) {
		t.Fatal("the save of files is no backup")
	}
	testutil.OK(t, sv.PauseSave(t.Context(), "web", "sam", "files"))
	if sv.savesBySchedule(sv.stack(t)) || !sv.HasSaveSchedules(sv.stack(t)) {
		t.Fatal("paused saves are a backup, or are not there to be resumed")
	}
	testutil.OK(t, sv.ResumeSave(t.Context(), "web", "files"))
	sv.restart(t)
	sv.to(t, "2031-03-10T10:15:00Z")
	sv.sends(t, "db is paused", "files")
	if got := sv.stateOf(t, "db"); got.Paused == nil || got.Paused.By != "sam" || !got.Next.IsZero() {
		t.Fatal(got)
	}
	sv.at.at = instant(t, "2031-03-10T10:40:00Z")
	testutil.OK(t, sv.ResumeSave(t.Context(), "web", "db"))
	if got := sv.stateOf(t, "db"); got.Paused != nil || !got.Next.Equal(instant(t, "2031-03-10T10:45:00Z")) {
		t.Fatal(got)
	}
	if err := sv.PauseSave(t.Context(), "web", "sam", "backup"); !errors.Is(err, ErrNoSaveSchedule) {
		t.Fatal(err)
	}
	if err := sv.ResumeSave(t.Context(), "gone", "db"); !errors.Is(err, store.ErrStackNotFound) {
		t.Fatal(err)
	}
}

// A job and a service of one name have each their own schedule.
func TestAJobAndASaveOfOneNameAreKeptApart(t *testing.T) {
	t.Parallel()
	sv := newSavetable(t, monday, []*agentapi.DeployedSave{savedAt("backup", quarterly)})
	sv.host.Images = []*agentapi.PlannedImage{{Services: []string{"backup"}, Jobs: []string{"backup"}, Snapshots: []string{"backup"}}}
	sv.host.Steps = []*agentapi.PlannedSnapshot{{Service: "backup", Action: "save"}}
	sv.job().Schedule = &agentapi.JobSchedule{Every: durationpb.New(15 * time.Minute)}
	sv.redeploy(t)
	sv.host.Existing = []*agentapi.Container{{Id: "c", Name: "web-backup", Stack: "web", State: "running",
		Labels: map[string]string{"dill.stack": "web", "dill.service": "backup"}}}
	testutil.OK(t, sv.PauseSave(t.Context(), "web", "sam", "backup"))
	sv.to(t, "2031-03-10T10:15:00Z")
	sv.starts(t, 1, "the job is not paused")
	sv.sends(t, "the save is")
	if sv.state(t).Paused != nil {
		t.Fatal("the job is paused with the save")
	}
	testutil.OK(t, sv.ResumeSave(t.Context(), "web", "backup"))
	testutil.OK(t, sv.PauseJob(t.Context(), "web", "sam", "backup"))
	sv.to(t, "2031-03-10T10:30:00Z")
	sv.starts(t, 1, "the job is paused")
	sv.sends(t, "the save is not", "backup")
}

func TestASaveIsAtItsZonesTime(t *testing.T) {
	t.Parallel()
	sv := saving(t, monday, []*agentapi.DeployedSave{savedAt("db", host.JobSchedule{At: "07:40", Zone: "Asia/Tokyo"})})
	if got := sv.stateOf(t, "db"); got.Zone != "Asia/Tokyo" || !got.Next.Equal(instant(t, "2031-03-10T22:40:00Z")) {
		t.Fatal(got)
	}
	sv.to(t, "2031-03-10T22:40:00Z")
	sv.sends(t, "due", "db")
}

func TestAScheduleFileThatCannotBeReadSavesNothing(t *testing.T) {
	t.Parallel()
	sv := newSavetable(t, monday, dbAndFiles())
	testutil.OK(t, os.WriteFile(sv.deps.ScheduleFile, []byte("{"), 0o600))
	sv.restart(t)
	sv.redeploy(t)
	sv.running()
	sv.to(t, "2031-03-10T10:15:00Z")
	sv.sends(t, "due")
	if err := sv.PauseSave(t.Context(), "web", "sam", "db"); !errors.Is(err, ErrSchedulesUnread) {
		t.Fatal(err)
	}
	if got := sv.stateOf(t, "db"); got.Why != "schedule_state_unavailable" || !got.Next.IsZero() {
		t.Fatal(got)
	}
	// What may have saves by a schedule still counts as having them.
	if !sv.savesBySchedule(sv.stack(t)) {
		t.Fatal("no saves")
	}
	if data, err := os.ReadFile(sv.deps.ScheduleFile); err != nil || string(data) != "{" {
		t.Fatalf("written over: %q %v", data, err)
	}
}

// What v0.49.0 wrote of a paused job and a missed one reads as before, and saves
// are noted beside it.
func TestTheScheduleFileOfV0490ReadsAsBefore(t *testing.T) {
	t.Parallel()
	sv := newSavetable(t, monday, dbAndFiles())
	sv.job().Schedule = &agentapi.JobSchedule{Every: durationpb.New(15 * time.Minute)}
	born, err := sv.stack(t).CreatedAt.MarshalText()
	testutil.OK(t, err)
	written := `{"web":{"born":"` + string(born) + `","host":"local","jobs":{` +
		`"backup":{"schedule":{"every":900000000000},"zone":"UTC","since":"2031-03-01T00:00:00Z","paused":{"at":"2031-03-02T00:00:00Z","by":"sam"},` +
		`"done":"2031-03-02T00:00:00Z","why":"job_running","missed":"2031-03-01T12:00:00Z","missed_why":"host_no_answer"}}}}`
	testutil.OK(t, os.WriteFile(sv.deps.ScheduleFile, []byte(written), 0o600))
	sv.restart(t)
	old := sv.schedulesOf(sv.stack(t)).Jobs["backup"]
	want := scheduledJob{Schedule: quarterly, Zone: "UTC", Since: instant(t, "2031-03-01T00:00:00Z"),
		Paused: &Pause{At: instant(t, "2031-03-02T00:00:00Z"), By: "sam"}, Done: instant(t, "2031-03-02T00:00:00Z"), Why: "job_running",
		Missed: instant(t, "2031-03-01T12:00:00Z"), MissedWhy: "host_no_answer"}
	if old.Paused == nil || *old.Paused != *want.Paused || old.Schedule != want.Schedule || old.Zone != want.Zone ||
		!old.Since.Equal(want.Since) || !old.Done.Equal(want.Done) || old.Why != want.Why || !old.Missed.Equal(want.Missed) || old.MissedWhy != want.MissedWhy {
		t.Fatalf("read: %+v", old)
	}
	sv.redeploy(t)
	sv.running()
	sv.to(t, "2031-03-10T10:15:00Z")
	sv.starts(t, 0, "still paused")
	sv.sends(t, "saved", "db+files")
	if got := sv.state(t); got.Paused == nil || got.Paused.By != "sam" {
		t.Fatal(got)
	}
}
