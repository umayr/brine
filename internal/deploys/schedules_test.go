package deploys

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/jobclock"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// timetable is a rig whose deployed stack has the job "backup" with a schedule,
// on a clock of the test's.
type timetable struct {
	*rig
	at *clock
	// sent are the times at which a start of a job reached the host.
	sent []time.Time
	// onSend, when set, runs as a start reaches the host.
	onSend func()
}

// 10 March 2031 is a Monday. The records' own times are the machine's, before
// any of these.
const monday = "2031-03-10T10:01:00Z"

func instant(t testing.TB, text string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, text)
	testutil.OK(t, err)
	return at
}

func every(d time.Duration) host.JobSchedule { return host.JobSchedule{Every: d} }

func daily(at string) host.JobSchedule { return host.JobSchedule{At: at} }

var quarterly = every(15 * time.Minute)

// newTimetable is the rig before anything is deployed.
func newTimetable(t *testing.T, start string, schedule host.JobSchedule, with ...func(*Deps)) *timetable {
	t.Helper()
	file := filepath.Join(t.TempDir(), "job-schedules.json")
	r := newRig(t, append([]func(*Deps){func(d *Deps) { d.ScheduleFile = file }}, with...)...)
	tt := &timetable{rig: r, at: &clock{instant(t, start)}}
	r.clock(tt.at)
	r.host.Now = tt.at.now
	// A deploy's plan says which images its jobs run in, which is how Brine
	// knows that the stack has jobs.
	r.host.Images = []*agentapi.PlannedImage{{Services: []string{"web"}, Jobs: []string{"backup"}}}
	r.host.OnApply = func() {
		if r.host.Applied.GetRequest().GetAction() == agentapi.DeployAction_DEPLOY_ACTION_JOB_START {
			tt.sent = append(tt.sent, tt.at.at)
			if tt.onSend != nil {
				tt.onSend()
			}
		}
	}
	tt.has(schedule)
	return tt
}

// scheduled is newTimetable with the stack deployed and its list read.
func scheduled(t *testing.T, start string, schedule host.JobSchedule, with ...func(*Deps)) *timetable {
	t.Helper()
	tt := newTimetable(t, start, schedule, with...)
	tt.redeploy(t)
	return tt
}

// redeploy deploys the stack, whose host keeps the files of it, and runs the
// loop.
func (tt *timetable) redeploy(t *testing.T) {
	t.Helper()
	tt.deploy(t)
	all, err := tt.Requests.Store.List("web")
	testutil.OK(t, err)
	tt.host.Snapshots = nil
	for _, rec := range all {
		if rec.SnapshotID != "" {
			tt.host.Snapshots = append(tt.host.Snapshots, &agentapi.Snapshot{SnapshotId: rec.SnapshotID, Stack: "web", Digest: rec.ArchiveDigest})
		}
	}
	tt.tick(t)
}

// has is what the host's list of jobs says from now on.
func (tt *timetable) has(schedule host.JobSchedule) {
	status := &agentapi.JobStatus{Name: "backup", Manual: true}
	if schedule != (host.JobSchedule{}) {
		status.Schedule = &agentapi.JobSchedule{At: schedule.At, Day: schedule.Day, Zone: schedule.Zone}
		if schedule.Every > 0 {
			status.Schedule.Every = durationpb.New(schedule.Every)
		}
	}
	tt.host.Jobs = &agentapi.Jobs{Known: true, Items: []*agentapi.JobStatus{status}}
}

func (tt *timetable) job() *agentapi.JobStatus { return tt.host.Jobs.Items[0] }

// tick runs passes of the loop until there is nothing left to do now, and says
// when the loop would look next.
func (tt *timetable) tick(t *testing.T) time.Time {
	t.Helper()
	for range 10 {
		select {
		case <-tt.sched.wake:
		default:
		}
		next := tt.schedulePass(t.Context())
		tt.sched.going.Wait()
		select {
		case <-tt.sched.wake:
		default:
			return next
		}
	}
	t.Fatal("the loop does not come to rest")
	return time.Time{}
}

// to sets the clock and runs the loop.
func (tt *timetable) to(t *testing.T, at string) time.Time {
	t.Helper()
	tt.at.at = instant(t, at)
	return tt.tick(t)
}

// restart is Brine stopped and started again.
func (tt *timetable) restart(t *testing.T) {
	t.Helper()
	s, err := New(tt.deps)
	testutil.OK(t, err)
	tt.Service = s
	tt.clock(tt.at)
	s.rezoneSchedules()
	s.askAllSchedules()
	tt.tick(t)
}

func (tt *timetable) starts(t *testing.T, want int, when string) {
	t.Helper()
	if len(tt.sent) != want {
		t.Fatalf("%s: %d starts, want %d: %v", when, len(tt.sent), want, tt.sent)
	}
}

func (tt *timetable) state(t *testing.T) Scheduled {
	t.Helper()
	st := tt.stack(t)
	job := tt.job()
	s := job.GetSchedule()
	return tt.ScheduleOf(st, "backup", host.JobSchedule{Every: s.GetEvery().AsDuration(), At: s.GetAt(), Day: s.GetDay(), Zone: s.GetZone()})
}

func (tt *timetable) overdue(t *testing.T) (Overdue, bool) {
	t.Helper()
	o, ok := tt.overdueJobs(tt.stack(t))["backup"]
	return o, ok
}

func unreachable() error { return status.Error(codes.Unavailable, "no route to host") }

func TestEachFormOfAScheduleRunsAtItsTimes(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		schedule      host.JobSchedule
		first, second string
	}{
		"every":           {quarterly, "2031-03-10T10:15:00Z", "2031-03-10T10:30:00Z"},
		"every, from at":  {host.JobSchedule{Every: time.Hour, At: "00:07"}, "2031-03-10T10:07:00Z", "2031-03-10T11:07:00Z"},
		"daily":           {daily("07:40"), "2031-03-11T07:40:00Z", "2031-03-12T07:40:00Z"},
		"weekly":          {host.JobSchedule{At: "07:40", Day: "tuesday"}, "2031-03-11T07:40:00Z", "2031-03-18T07:40:00Z"},
		"its own zone":    {host.JobSchedule{At: "07:40", Zone: "Asia/Tokyo"}, "2031-03-10T22:40:00Z", "2031-03-11T22:40:00Z"},
		"every, in weeks": {host.JobSchedule{Every: 6 * time.Hour}, "2031-03-10T12:00:00Z", "2031-03-10T18:00:00Z"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tt := scheduled(t, monday, c.schedule)
			tt.starts(t, 0, "deployed")
			if next := tt.state(t).Next; !next.Equal(instant(t, c.first)) {
				t.Fatal("next", next)
			}
			for n, at := range []string{c.first, c.second} {
				tt.at.at = instant(t, at).Add(-time.Second)
				if next := tt.tick(t); !next.Equal(instant(t, at)) {
					t.Fatal("sleeps to", next)
				}
				tt.starts(t, n, "before "+at)
				tt.to(t, at)
				tt.tick(t)
				tt.starts(t, n+1, at)
			}
			got := tt.host.Applied
			if got.GetCause() != agentapi.JobRunCause_JOB_RUN_CAUSE_SCHEDULE || got.GetActor() != "schedule" || got.GetRequest().GetJobName() != "backup" {
				t.Fatal(got)
			}
		})
	}
}

func TestATimeRunsOnceAroundTheChangesOfTheClocks(t *testing.T) {
	t.Parallel()
	for name, day := range map[string]string{"forward": "2031-03-30", "back": "2031-10-26"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start := instant(t, day+"T00:00:00Z").Add(-90 * time.Minute)
			tt := scheduled(t, start.Format(time.RFC3339), host.JobSchedule{At: "01:30", Zone: "Europe/London"})
			// Past the previous day's time, to the end of the change.
			for at := start; at.Before(start.Add(6 * time.Hour)); at = at.Add(5 * time.Minute) {
				tt.at.at = at
				tt.tick(t)
			}
			tt.starts(t, 1, day)
		})
	}
}

func TestARestartRunsNoTimeTwice(t *testing.T) {
	t.Parallel()
	tt := scheduled(t, monday, quarterly)
	file := tt.deps.ScheduleFile
	tt.restart(t)
	tt.starts(t, 0, "restarted before the time")
	before, err := os.ReadFile(file)
	testutil.OK(t, err)
	tt.to(t, "2031-03-10T10:15:00Z")
	tt.starts(t, 1, "due")
	tt.restart(t)
	tt.starts(t, 1, "restarted after")
	// Brine ended before it noted what it sent: the host's run says it ran.
	testutil.OK(t, os.WriteFile(file, before, 0o600))
	tt.restart(t)
	tt.starts(t, 1, "restarted with nothing noted")
}

func TestALostAnswerIsAskedAfterBeforeAnythingIsSent(t *testing.T) {
	t.Parallel()
	tt := scheduled(t, monday, quarterly)
	// The host takes the start and its answer is lost.
	tt.onSend = func() {
		tt.host.ApplyErr = unreachable()
		tt.host.Runs = []*agentapi.JobRun{{Id: tt.host.Applied.GetRequestId(), Job: "backup", State: agentapi.JobRunState_JOB_RUN_STATE_RUNNING,
			Cause: agentapi.JobRunCause_JOB_RUN_CAUSE_SCHEDULE, Asked: timestamppb.New(tt.at.at)}}
	}
	tt.host.Answered = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: "running"}}}
	tt.to(t, "2031-03-10T10:15:00Z")
	tt.to(t, "2031-03-10T10:16:00Z")
	tt.to(t, "2031-03-10T10:18:00Z")
	tt.starts(t, 1, "no answer yet")
	tt.host.ApplyErr, tt.onSend = nil, nil
	tt.host.Answered = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: "succeeded"}}}
	tt.to(t, "2031-03-10T10:25:00Z")
	tt.starts(t, 1, "answered")
	if o, ok := tt.overdue(t); ok || tt.state(t).Why != "" {
		t.Fatal(o, tt.state(t))
	}
	tt.to(t, "2031-03-10T10:30:00Z")
	tt.starts(t, 2, "the next time")
}

func TestAJobThatStillRunsIsNotStarted(t *testing.T) {
	t.Parallel()
	tt := scheduled(t, monday, quarterly)
	tt.job().Current = &agentapi.JobRun{Id: runOne, Job: "backup", State: agentapi.JobRunState_JOB_RUN_STATE_RUNNING}
	tt.to(t, "2031-03-10T10:15:00Z")
	tt.to(t, "2031-03-10T10:16:00Z")
	tt.starts(t, 0, "still running")
	if o, ok := tt.overdue(t); ok || tt.state(t).Why != "job_running" || !tt.state(t).Due.Equal(instant(t, "2031-03-10T10:15:00Z")) {
		t.Fatal(o, tt.state(t))
	}
	// The run that ended does not have the time that passed run.
	tt.job().Current = nil
	tt.to(t, "2031-03-10T10:20:00Z")
	tt.starts(t, 0, "ended")
	tt.to(t, "2031-03-10T10:30:00Z")
	tt.starts(t, 1, "the next time")
}

func TestPauseAndResume(t *testing.T) {
	t.Parallel()
	tt := scheduled(t, monday, quarterly)
	testutil.OK(t, tt.PauseJob(t.Context(), "web", "sam", "backup"))
	paused := tt.at.at
	tt.to(t, "2031-03-10T10:15:00Z")
	tt.restart(t)
	tt.starts(t, 0, "paused")
	if got := tt.state(t); got.Paused == nil || got.Paused.By != "sam" || !got.Paused.At.Equal(paused) || !got.Next.IsZero() {
		t.Fatal(got)
	}
	// A second pause says nothing new.
	testutil.OK(t, tt.PauseJob(t.Context(), "web", "kim", "backup"))
	tt.at.at = instant(t, "2031-03-10T10:40:00Z")
	testutil.OK(t, tt.ResumeJob(t.Context(), "web", "backup"))
	tt.tick(t)
	tt.starts(t, 0, "resumed after 10:30")
	if got := tt.state(t); got.Paused != nil || !got.Next.Equal(instant(t, "2031-03-10T10:45:00Z")) {
		t.Fatal(got)
	}
	tt.to(t, "2031-03-10T10:45:00Z")
	tt.starts(t, 1, "resumed")

	if err := tt.PauseJob(t.Context(), "web", "sam", "other"); !errors.Is(err, ErrNoSchedule) {
		t.Fatal(err)
	}
	if err := tt.ResumeJob(t.Context(), "gone", "backup"); !errors.Is(err, store.ErrStackNotFound) {
		t.Fatal(err)
	}
}

// A pause stays with a job while it has no schedule, or is not listed.
func TestAPauseOutlastsItsSchedule(t *testing.T) {
	t.Parallel()
	tt := scheduled(t, monday, quarterly)
	testutil.OK(t, tt.PauseJob(t.Context(), "web", "sam", "backup"))
	tt.has(host.JobSchedule{})
	tt.redeploy(t)
	tt.has(daily("12:00"))
	tt.redeploy(t)
	tt.to(t, "2031-03-10T12:00:00Z")
	tt.starts(t, 0, "scheduled again")
	if tt.state(t).Paused == nil {
		t.Fatal(tt.state(t))
	}
}

func TestAChangedScheduleRunsNoEarlierTime(t *testing.T) {
	t.Parallel()
	tt := scheduled(t, monday, quarterly)
	tt.to(t, "2031-03-10T10:15:00Z")
	tt.starts(t, 1, "due")
	tt.at.at = instant(t, "2031-03-10T10:20:00Z")
	tt.has(daily("10:18"))
	tt.redeploy(t)
	tt.starts(t, 1, "changed after 10:18")
	tt.to(t, "2031-03-10T10:30:00Z")
	tt.starts(t, 1, "the old schedule")
	tt.to(t, "2031-03-11T10:18:00Z")
	tt.starts(t, 2, "the new one")
}

// Only the newest time counts, and only so late.
func TestBrineOffForADay(t *testing.T) {
	t.Parallel()
	tt := scheduled(t, monday, quarterly)
	tt.at.at = instant(t, "2031-03-11T10:20:00Z")
	tt.restart(t)
	tt.starts(t, 1, "back within the limit")
	if o, ok := tt.overdue(t); ok {
		t.Fatal(o)
	}

	tt = scheduled(t, monday, daily("10:15"))
	tt.at.at = instant(t, "2031-03-11T14:00:00Z")
	tt.restart(t)
	tt.starts(t, 0, "back too late")
	o, ok := tt.overdue(t)
	if !ok || o.Why != "missed" || !o.At.Equal(instant(t, "2031-03-11T10:15:00Z")) {
		t.Fatal(o, ok)
	}
	// Kept over a restart, until a scheduled run starts.
	tt.restart(t)
	if _, ok = tt.overdue(t); !ok {
		t.Fatal("forgotten")
	}
	tt.to(t, "2031-03-12T10:15:00Z")
	tt.starts(t, 1, "the next day")
	if o, ok = tt.overdue(t); ok {
		t.Fatal(o)
	}
}

func TestAHostThatIsAwayIsAskedUntilTheLimit(t *testing.T) {
	t.Parallel()
	tt := scheduled(t, monday, daily("10:15"))
	away := func(gone bool) {
		tt.host.JobsErr = nil
		if gone {
			tt.host.JobsErr = unreachable()
		}
	}
	away(true)
	next := tt.to(t, "2031-03-10T10:15:00Z")
	if want := tt.at.at.Add(askEvery); !next.Equal(want) {
		t.Fatal("asks again at", next)
	}
	calls := tt.host.JobCalls.Load()
	tt.tick(t)
	if tt.host.JobCalls.Load() != calls {
		t.Fatal("asked before the pause was over")
	}
	away(false)
	tt.to(t, "2031-03-10T10:16:00Z")
	tt.starts(t, 1, "back within the limit")

	away(true)
	tt.to(t, "2031-03-11T10:15:00Z")
	// The last try is just after the limit.
	for at := tt.at.at; at.Before(instant(t, "2031-03-11T11:15:00Z")); at = tt.at.at {
		tt.at.at = at.Add(5 * time.Minute)
		tt.tick(t)
	}
	tt.to(t, "2031-03-11T11:15:02Z")
	o, ok := tt.overdue(t)
	if !ok || !o.At.Equal(instant(t, "2031-03-11T10:15:00Z")) || o.Why == "" {
		t.Fatal(o, ok)
	}
	away(false)
	tt.to(t, "2031-03-11T11:20:00Z")
	tt.starts(t, 1, "back after the limit")
}

// A paired host that comes back is asked at once.
func TestAHostThatConnectsIsAskedAtOnce(t *testing.T) {
	t.Parallel()
	tt := newTimetable(t, monday, quarterly)
	tt.pair(t)
	tt.redeploy(t)
	// Brine forgets what it read, as one that starts while the host is away.
	tt.forgetSchedules("web")
	tt.host.JobsErr = unreachable()
	tt.askAllSchedules()
	tt.HostSeen("h1", false)
	tt.askSchedules("web")
	tt.to(t, "2031-03-10T10:15:00Z")
	tt.starts(t, 0, "a list never read")
	tt.host.JobsErr = nil
	tt.HostSeen("h1", true)
	tt.tick(t)
	tt.starts(t, 0, "first read")
	tt.to(t, "2031-03-10T10:30:00Z")
	tt.starts(t, 1, "due")
}

// A list that cannot be read is unknown: what was read before stays.
func TestAListThatCannotBeReadKeepsWhatWasRead(t *testing.T) {
	t.Parallel()
	tt := scheduled(t, monday, quarterly)
	tt.host.JobsErr = unreachable()
	tt.redeploy(t)
	if got := tt.state(t); !got.Next.Equal(instant(t, "2031-03-10T10:15:00Z")) || tt.schedules.get("web").Jobs["backup"].Since != instant(t, monday) {
		t.Fatal(got)
	}
}

func TestNothingIsAskedWithoutAScheduleThatIsDue(t *testing.T) {
	t.Parallel()
	calls := func(tt *timetable) int { return int(tt.host.JobCalls.Load()) + len(tt.host.PlanReqs) + tt.host.Applies }

	tt := scheduled(t, monday, host.JobSchedule{})
	tt.host.Jobs = &agentapi.Jobs{Known: true}
	before := calls(tt)
	for _, at := range []string{"2031-03-10T10:15:00Z", "2031-03-11T10:15:00Z", "2031-04-10T10:15:00Z"} {
		if next := tt.to(t, at); !next.IsZero() {
			t.Fatal("would wake at", next)
		}
	}
	if got := calls(tt); got != before {
		t.Fatal("calls", got-before)
	}

	// A stack with no job is not asked at all, also when Brine starts and its
	// host connects.
	tt = newTimetable(t, monday, host.JobSchedule{})
	tt.host.Images = nil
	tt.pair(t)
	tt.redeploy(t)
	tt.restart(t)
	tt.HostSeen("h1", false)
	tt.HostSeen("h1", true)
	tt.tick(t)
	if got := tt.host.JobCalls.Load(); got != 0 {
		t.Fatal("asked of a stack without jobs", got)
	}

	tt = scheduled(t, monday, daily("12:00"))
	before = calls(tt)
	tt.to(t, "2031-03-10T11:00:00Z")
	tt.to(t, "2031-03-10T11:59:59Z")
	if got := calls(tt); got != before {
		t.Fatal("calls between the times", got-before)
	}
}

// Brine's own machine connects only once, so it is asked again while it says it
// is busy.
func TestAListIsReadAgainFromABusyHost(t *testing.T) {
	t.Parallel()
	tt := newTimetable(t, monday, quarterly)
	tt.host.JobsRefusal = &agentapi.Refusal{Reason: "engine_unavailable"}
	tt.redeploy(t)
	tt.host.JobsRefusal = nil
	tt.to(t, "2031-03-10T10:02:00Z")
	if got := tt.schedules.get("web").Jobs["backup"].Since; got != instant(t, "2031-03-10T10:02:00Z") {
		t.Fatal("not read again", got)
	}
}

// A stack deployed before Brine kept schedules is read when Brine starts.
func TestSchedulesAreReadWhenBrineStarts(t *testing.T) {
	t.Parallel()
	tt := newTimetable(t, monday, quarterly)
	tt.redeploy(t)
	testutil.OK(t, os.RemoveAll(tt.deps.ScheduleFile))
	tt.restart(t)
	tt.to(t, "2031-03-10T10:15:00Z")
	tt.starts(t, 1, "due")
}

func TestWhatWaitsForAJobHoldsItsTimesBack(t *testing.T) {
	t.Parallel()
	hold := func(tt *timetable, job string) {
		testutil.OK(t, tt.held.change("web", func(w *stackWaits) error {
			w.Deploy = nil
			if job != "" {
				w.Deploy = &Held{Runs: []hostdeploy.HeldRun{{ID: runOne, Job: job}}}
			}
			return nil
		}))
	}
	t.Run("a deploy", func(t *testing.T) {
		t.Parallel()
		tt := scheduled(t, monday, quarterly)
		hold(tt, "backup")
		tt.to(t, "2031-03-10T10:15:00Z")
		tt.to(t, "2031-03-10T10:16:00Z")
		tt.starts(t, 0, "held")
		hold(tt, "")
		tt.to(t, "2031-03-10T10:20:00Z")
		tt.starts(t, 1, "over")
		hold(tt, "backup")
		tt.to(t, "2031-03-10T10:30:00Z")
		tt.to(t, "2031-03-10T10:45:00Z")
		if o, ok := tt.overdue(t); ok {
			t.Fatal("a time left for a deploy is overdue", o)
		}
	})
	t.Run("a deploy, and then the host is away", func(t *testing.T) {
		t.Parallel()
		tt := scheduled(t, monday, quarterly)
		hold(tt, "backup")
		tt.to(t, "2031-03-10T10:15:00Z")
		hold(tt, "")
		tt.host.JobsErr = unreachable()
		tt.to(t, "2031-03-10T10:30:01Z")
		tt.to(t, "2031-03-10T10:45:02Z")
		if o, ok := tt.overdue(t); !ok || o.Why == whyHeld {
			t.Fatal("missed, and not for the deploy", o, ok)
		}
	})
	t.Run("another job's", func(t *testing.T) {
		t.Parallel()
		tt := scheduled(t, monday, quarterly)
		hold(tt, "report")
		tt.to(t, "2031-03-10T10:15:00Z")
		tt.starts(t, 1, "not in its chain")
	})
	t.Run("a job in its chain", func(t *testing.T) {
		t.Parallel()
		tt := scheduled(t, monday, quarterly)
		tt.host.Answer = func(r *agentapi.DeployRequest) []*agentapi.PlannedChange {
			return []*agentapi.PlannedChange{
				{Verb: "run", Resource: &agentapi.DeployResource{Kind: "job", Name: "migrate"}},
				{Verb: "run", Resource: &agentapi.DeployResource{Kind: "job", Name: "backup"}},
			}
		}
		hold(tt, "migrate")
		tt.to(t, "2031-03-10T10:15:00Z")
		tt.starts(t, 0, "held")
		hold(tt, "")
		tt.to(t, "2031-03-10T10:16:00Z")
		tt.starts(t, 1, "over")
	})
	t.Run("a review", func(t *testing.T) {
		t.Parallel()
		tt := scheduled(t, monday, quarterly, func(d *Deps) { d.Standing = &standing{} })
		tt.job().Current = &agentapi.JobRun{Id: runOne, Job: "backup"}
		tt.host.PlanRuns = []*agentapi.PlannedRun{planned(runOne, "backup", agentapi.JobOnDeploy_JOB_ON_DEPLOY_WAIT)}
		reviewAndWait(t, tt.rig)
		tt.job().Current, tt.host.PlanRuns = nil, nil
		tt.to(t, "2031-03-10T10:15:00Z")
		tt.starts(t, 0, "held")
	})
}

func TestAScheduledStartReplacesNoOpenReview(t *testing.T) {
	t.Parallel()
	tt := scheduled(t, monday, quarterly)
	review, err := tt.Review(t.Context(), tt.stack(t), hostdeploy.PlanInput{Stack: "web", Actor: "admin", Action: hostdeploy.ActionUp}, nil)
	testutil.OK(t, err)
	tt.to(t, "2031-03-10T10:15:00Z")
	tt.starts(t, 1, "due")
	if _, err := tt.Requests.Store.Load("web", review.RequestID); err != nil {
		t.Fatal(err)
	}
	run, _, err := tt.Apply(t.Context(), tt.stack(t), hostdeploy.ApplyInput{RequestID: review.RequestID, Actor: "admin"}, false)
	testutil.OK(t, err)
	for p := run.Wait(t.Context(), 0); !p.Done; p = run.Wait(t.Context(), p.Next) {
	}
	if rec, err := tt.Requests.Store.Load("web", review.RequestID); err != nil || !rec.Succeeded() {
		t.Fatal(rec, err)
	}
}

func TestARefusalIsFinalForItsTime(t *testing.T) {
	t.Parallel()
	var audited []bool
	tt := scheduled(t, monday, quarterly, func(d *Deps) {
		d.AuditStart = func(*store.Stack, string) func(bool) {
			return func(ok bool) { audited = append(audited, ok) }
		}
	})
	tt.host.ReadOnly = true
	tt.to(t, "2031-03-10T10:15:00Z")
	o, ok := tt.overdue(t)
	if !ok || o.Why == "" || tt.state(t).Why != o.Why {
		t.Fatal(o, ok, tt.state(t))
	}
	tt.host.ReadOnly = false
	tt.to(t, "2031-03-10T10:16:00Z")
	tt.starts(t, 0, "refused")
	tt.to(t, "2031-03-10T10:30:00Z")
	tt.starts(t, 1, "the next time")
	if len(audited) != 2 || audited[0] || !audited[1] {
		t.Fatal(audited)
	}
}

func TestABusyHostIsAskedAgain(t *testing.T) {
	t.Parallel()
	tt := scheduled(t, monday, quarterly)
	tt.host.ApplyRefusal = &agentapi.Refusal{Reason: "stack_busy"}
	tt.to(t, "2031-03-10T10:15:00Z")
	tt.starts(t, 1, "declined")
	tt.host.ApplyRefusal = nil
	tt.to(t, "2031-03-10T10:16:00Z")
	tt.starts(t, 2, "asked again")
	if o, ok := tt.overdue(t); ok {
		t.Fatal(o)
	}
}

func TestAScheduleFileThatCannotBeReadStartsNothing(t *testing.T) {
	t.Parallel()
	tt := newTimetable(t, monday, quarterly)
	testutil.OK(t, os.WriteFile(tt.deps.ScheduleFile, []byte("{"), 0o600))
	tt.restart(t)
	tt.redeploy(t)
	tt.to(t, "2031-03-10T10:15:00Z")
	tt.starts(t, 0, "due")
	if err := tt.PauseJob(t.Context(), "web", "sam", "backup"); !errors.Is(err, ErrSchedulesUnread) {
		t.Fatal(err)
	}
	if got := tt.state(t); got.Why != "schedule_state_unavailable" || !got.Next.IsZero() {
		t.Fatal(got)
	}
	if data, err := os.ReadFile(tt.deps.ScheduleFile); err != nil || string(data) != "{" {
		t.Fatalf("written over: %q %v", data, err)
	}
}

// A new stack of an old name has nothing of the old one's schedules.
func TestAStackMadeAgainStartsAfresh(t *testing.T) {
	t.Parallel()
	tt := scheduled(t, monday, quarterly)
	testutil.OK(t, tt.PauseJob(t.Context(), "web", "sam", "backup"))
	testutil.OK(t, tt.stacks.Delete("web"))
	testutil.Create(t, tt.stacks, "web", "amends \"x\"\n")
	tt.to(t, "2031-03-10T10:15:00Z")
	tt.starts(t, 0, "the old stack's schedule")
	tt.redeploy(t)
	if got := tt.state(t); got.Paused != nil {
		t.Fatal("paused as the old one was", got)
	}
	tt.to(t, "2031-03-10T10:30:00Z")
	tt.starts(t, 1, "its own")
}

func TestAtMostTwoStartsGoToAHost(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	first, ok := r.startSlot(ctx, "h1")
	_, ok2 := r.startSlot(ctx, "h1")
	other, ok3 := r.startSlot(ctx, "h2")
	if !ok || !ok2 || !ok3 {
		t.Fatal("no slot")
	}
	other()
	third := make(chan bool, 1)
	go func() {
		_, ok := r.startSlot(ctx, "h1")
		third <- ok
	}()
	select {
	case <-third:
		t.Fatal("a third start at once")
	case <-time.After(20 * time.Millisecond):
	}
	first()
	if !<-third {
		t.Fatal("no slot after one ended")
	}
	cancel()
	if _, ok := r.startSlot(ctx, "h1"); ok {
		t.Fatal("a slot after the end")
	}
}

func TestTheLoopSleepsAndWakes(t *testing.T) {
	t.Parallel()
	tt := newTimetable(t, monday, quarterly)
	sleeps, timer := make(chan time.Duration, 10), make(chan time.Time)
	tt.waiter.after = func(d time.Duration) <-chan time.Time {
		sleeps <- d
		return timer
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); tt.RunSchedules(ctx) }()
	tt.deploy(t)
	// The deploy wakes it, and it reads the list: then it sleeps a while.
	if d := <-sleeps; d <= 0 || d > scheduleSleep {
		t.Fatal(d)
	}
	cancel()
	<-done
}

func zoneOf(t *testing.T, file, tz string) *jobclock.Setting {
	t.Helper()
	return jobclock.OpenZone(file, tz, tz != "")
}

func TestTheTimeZoneOfAScheduleThatNamesNone(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), jobclock.ZoneFile)
	tt := scheduled(t, monday, daily("07:40"), func(d *Deps) { d.Zone = zoneOf(t, file, "America/Toronto") })
	is := func(zone string, from jobclock.From, next string) {
		t.Helper()
		name, got, err := tt.TimeZone()
		testutil.OK(t, err)
		if name != zone || got != from {
			t.Fatal(name, got)
		}
		if state := tt.state(t); state.Zone != zone || !state.Next.Equal(instant(t, next)) {
			t.Fatal(state)
		}
	}
	// Toronto has moved to summer time, London not yet.
	is("America/Toronto", jobclock.FromContainer, "2031-03-10T11:40:00Z")

	// Set at 11:45, after London's 07:40: the change has nothing run.
	tt.at.at = instant(t, "2031-03-10T11:45:00Z")
	tt.tick(t)
	tt.starts(t, 1, "Toronto's time")
	testutil.OK(t, tt.SetTimeZone("Europe/London"))
	tt.tick(t)
	is("Europe/London", jobclock.FromSettings, "2031-03-11T07:40:00Z")
	tt.starts(t, 1, "set")
	tt.to(t, "2031-03-11T07:40:00Z")
	tt.starts(t, 2, "London's time")

	tt.at.at = instant(t, "2031-03-11T12:00:00Z")
	testutil.OK(t, tt.SetTimeZone(""))
	tt.tick(t)
	is("America/Toronto", jobclock.FromContainer, "2031-03-12T11:40:00Z")
	tt.starts(t, 2, "cleared, after Toronto's 07:40")

	// TZ is another after a restart: 07:40 in Tokyo was at 22:40 the day before,
	// and does not run.
	tt.at.at = instant(t, "2031-03-11T23:00:00Z")
	tt.deps.Zone = zoneOf(t, file, "Asia/Tokyo")
	tt.restart(t)
	is("Asia/Tokyo", jobclock.FromContainer, "2031-03-12T22:40:00Z")
	tt.starts(t, 2, "TZ changed")

	tt.deps.Zone = zoneOf(t, file, "Mars/Olympus")
	tt.restart(t)
	is("UTC", jobclock.FromNone, "2031-03-12T07:40:00Z")

	err := tt.SetTimeZone("Mars/Olympus")
	if !errors.Is(err, jobclock.ErrZone) || hostdeploy.ReasonOf(err) != "" && hostdeploy.ReasonOf(err) != "invalid_time_zone" {
		t.Fatal(err)
	}
}

// A schedule with its own zone follows no setting.
func TestAScheduleWithItsOwnZoneFollowsNoSetting(t *testing.T) {
	t.Parallel()
	tt := scheduled(t, monday, host.JobSchedule{At: "12:00", Zone: "UTC"})
	tt.at.at = instant(t, "2031-03-10T12:01:00Z")
	testutil.OK(t, tt.SetTimeZone("Asia/Tokyo"))
	tt.tick(t)
	tt.starts(t, 1, "due")
}

// A run by hand that succeeds makes up for the time that was missed, and the
// next one that is missed is told of again.
func TestARunByHandMakesUpForAMissedTime(t *testing.T) {
	t.Parallel()
	tt := scheduled(t, monday, daily("10:15"))
	tt.SetRunsEvery(0)
	overdue := func() bool {
		stacks := []*store.Stack{tt.stack(t)}
		tt.runsChanged("web")
		tt.JobRunsSeen(stacks, nil)
		tt.WaitForJobRuns()
		_, is := tt.JobRunsSeen(stacks, nil)["web"].Overdue["backup"]
		return is
	}
	miss := func(day string) {
		tt.host.JobsErr = unreachable()
		tt.to(t, day+"T10:15:00Z")
		tt.to(t, day+"T11:15:02Z")
		tt.host.JobsErr = nil
	}
	miss("2031-03-10")
	if !overdue() {
		t.Fatal("a missed time is not told of")
	}
	tt.job().Succeeded = timestamppb.New(instant(t, "2031-03-10T09:00:00Z"))
	if !overdue() {
		t.Fatal("a success before it counts")
	}
	tt.job().Succeeded = timestamppb.New(instant(t, "2031-03-10T12:00:00Z"))
	if overdue() {
		t.Fatal("told of after a run succeeded")
	}
	miss("2031-03-11")
	if !overdue() {
		t.Fatal("the next missed time is not told of")
	}
}

// A stack stopped for maintenance has its jobs left out: none is started, and
// none is missed. The next time after it is back is started as ever.
func TestAStackStoppedForMaintenanceStartsNoJobAndMissesNone(t *testing.T) {
	t.Parallel()
	tt := scheduled(t, monday, quarterly)
	stopped := true
	tt.Maintained = func(st *store.Stack) bool { return stopped }
	tt.to(t, "2031-03-10T10:15:00Z")
	tt.to(t, "2031-03-10T11:15:00Z")
	tt.starts(t, 0, "while stopped")
	if o, ok := tt.overdue(t); ok {
		t.Fatal("a time left out is overdue", o)
	}
	if why := tt.state(t).Why; why != whyMaintenance {
		t.Fatalf("why %q", why)
	}
	stopped = false
	tt.to(t, "2031-03-10T11:30:00Z")
	tt.starts(t, 1, "back")
}

// A Stop all that comes while a due job is being planned stops that start too.
func TestStopAllWhileADueJobIsPlannedStartsNone(t *testing.T) {
	t.Parallel()
	tt := scheduled(t, monday, quarterly)
	asks := 0
	tt.Maintained = func(*store.Stack) bool { asks++; return asks > 1 }
	tt.to(t, "2031-03-10T10:15:00Z")
	tt.starts(t, 0, "stopped while it was planned")
	if why := tt.state(t).Why; why != whyMaintenance {
		t.Fatalf("why %q", why)
	}
	records, err := tt.Records("web")
	testutil.OK(t, err)
	if slices.ContainsFunc(records, func(r *hostdeploy.Record) bool { return r.State == hostdeploy.StateReviewed }) {
		t.Error("a plan is left open")
	}
}
