package deploys

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/testutil"
)

type jobAnswers struct {
	agenthost.Deployer
	list host.JobList
	runs []host.JobRunRecord
}

func (j jobAnswers) Jobs(context.Context, string) (host.JobList, error) { return j.list, nil }

func (j jobAnswers) JobRuns(context.Context, string, string) ([]host.JobRunRecord, error) {
	return j.runs, nil
}

// noZero fails on a field left empty, so that one Dill adds is not forgotten.
func noZero(t *testing.T, v any) {
	t.Helper()
	value := reflect.ValueOf(v)
	for i := range value.NumField() {
		if value.Field(i).IsZero() {
			t.Fatalf("set %s.%s here and convert it", value.Type().Name(), value.Type().Field(i).Name)
		}
	}
}

// Every field of a run and of a job survives the way Dill to the agent's
// message to Dill's type again.
func TestJobsSurviveTheAgent(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 4, 5, 6, 7, 8, time.UTC)
	about := &host.Resource{Kind: host.Container, Name: "web_db", Service: "db"}
	run := host.JobRunRecord{
		ID: strings.Repeat("a", 32), Job: "report", Cause: host.JobRunAfterJob, Actor: "owner", State: host.JobRunFailed,
		Reason: "job_failed", About: about, Detail: "exit 3", Deploy: strings.Repeat("b", 32), Attempt: 2, Attempts: 3,
		Asked: at, Started: at.Add(time.Second), Ended: at.Add(time.Minute), ExitCode: new(3), Container: strings.Repeat("c", 64),
		WaitsFor: about, StoppedBy: "owner", StoppedByDeploy: strings.Repeat("d", 32), ReplacementDue: true,
		Replacement: strings.Repeat("e", 32), Log: host.JobLogCut,
	}
	noZero(t, run)
	status := host.JobStatus{
		Name: "report", Manual: true, OnDeploy: host.JobRestart, Timeout: time.Hour, Current: &run, Last: &run,
		Succeeded: at, Usual: time.Minute, Skipped: 2, SkippedAt: at, Removed: true,
		Schedule: host.JobSchedule{Every: 6 * time.Hour, At: "02:15", Zone: "Europe/Berlin"},
	}
	noZero(t, status)
	save := host.DeployedSave{Service: "db", Schedule: host.JobSchedule{At: "03:00"}, WhileRunning: true}
	noZero(t, save)
	list := host.JobList{Known: true, Jobs: []host.JobStatus{status}, Saves: []host.DeployedSave{save}}
	noZero(t, list)

	agent := &agenthost.Service{Version: "test"}
	agent.EnableDeploy(&agenthost.Deploying{Deployer: jobAnswers{list: list, runs: []host.JobRunRecord{run}}})
	jobs, err := agent.ListJobs(t.Context(), &agentapi.ListJobsRequest{Stack: "web"})
	testutil.OK(t, err)
	got, err := jobList(jobs.GetJobs())
	if err != nil || !reflect.DeepEqual(got, list) {
		t.Fatalf("%v\n%+v\n%+v", err, got, list)
	}
	runs, err := agent.ListJobRuns(t.Context(), &agentapi.ListJobRunsRequest{Stack: "web", Job: "report"})
	testutil.OK(t, err)
	records, err := runRecords(runs.GetRuns().GetItems())
	if err != nil || !reflect.DeepEqual(records, []host.JobRunRecord{run}) {
		t.Fatalf("%v\n%+v", err, records)
	}
}

// Each form of a schedule survives the agent, and none stays none. One that no
// recipe can say fails the list.
func TestJobSchedulesThroughTheAgent(t *testing.T) {
	t.Parallel()
	for _, schedule := range []host.JobSchedule{
		{}, {Every: 15 * time.Minute}, {Every: 12 * time.Hour, At: "02:15"}, {At: "07:40"},
		{At: "07:40", Day: "sunday", Zone: "Europe/Berlin"},
	} {
		list := host.JobList{Known: true, Jobs: []host.JobStatus{{Name: "report", Schedule: schedule}},
			Saves: []host.DeployedSave{{Service: "db", Schedule: schedule}}}
		agent := &agenthost.Service{Version: "test"}
		agent.EnableDeploy(&agenthost.Deploying{Deployer: jobAnswers{list: list}})
		jobs, err := agent.ListJobs(t.Context(), &agentapi.ListJobsRequest{Stack: "web"})
		testutil.OK(t, err)
		for _, sent := range []*agentapi.JobSchedule{jobs.GetJobs().GetItems()[0].GetSchedule(), jobs.GetJobs().GetSaves()[0].GetSchedule()} {
			if (sent == nil) != (schedule == host.JobSchedule{}) {
				t.Fatal(schedule, sent)
			}
		}
		got, err := jobList(jobs.GetJobs())
		if err != nil || !reflect.DeepEqual(got, list) {
			t.Fatalf("%v\n%+v\n%+v", err, got, list)
		}
	}
	for name, schedule := range map[string]*agentapi.JobSchedule{
		"nothing": {},
		"period":  {Every: durationpb.New(45 * time.Minute)},
		"time":    {At: "7:40"},
		"day":     {At: "07:40", Day: "someday"},
		"zone":    {At: "07:40", Zone: "Mars/Base"},
		"both":    {Every: durationpb.New(time.Hour), Day: "monday"},
	} {
		_, err := jobList(&agentapi.Jobs{Known: true, Items: []*agentapi.JobStatus{{Name: "report", Schedule: schedule}}})
		if !errors.Is(err, ErrRunUnreadable) {
			t.Error(name, err)
		}
		_, err = jobList(&agentapi.Jobs{Known: true, Saves: []*agentapi.DeployedSave{{Service: "db", Schedule: schedule}}})
		if !errors.Is(err, ErrRunUnreadable) {
			t.Error(name, err)
		}
	}
}

// Every value of the agent's enums is read, and one that says nothing is never
// a run that succeeded or ended.
func TestUnspecifiedJobValues(t *testing.T) {
	t.Parallel()
	if len(jobRunStates) != len(agentapi.JobRunState_name)-1 || len(jobRunCauses) != len(agentapi.JobRunCause_name)-1 ||
		len(jobOnDeploys) != len(agentapi.JobOnDeploy_name)-1 || len(jobLogStates) != len(agentapi.JobLogState_name)-1 {
		t.Fatal("a value of the agent's is not read")
	}
	if _, err := runRecord(&agentapi.JobRun{Id: "x"}); !errors.Is(err, ErrRunUnreadable) {
		t.Fatal(err)
	}
	if got := logState(agentapi.JobLogState_JOB_LOG_STATE_UNSPECIFIED); got != host.JobLogUnavailable {
		t.Fatal(got)
	}
	r := newRig(t)
	r.host.Runs = []*agentapi.JobRun{{Id: strings.Repeat("a", 32), Job: "seed"}}
	if _, err := r.JobRuns(t.Context(), "web", "seed"); !errors.Is(err, ErrRunUnreadable) {
		t.Fatal(err)
	}
	r.host.Jobs = &agentapi.Jobs{Known: true, Items: []*agentapi.JobStatus{{Name: "seed", Last: r.host.Runs[0]}}}
	if _, err := r.Jobs(t.Context(), "web"); !errors.Is(err, ErrRunUnreadable) {
		t.Fatal(err)
	}
}

func refusedFor(err error, reason string) bool {
	refused := (*hostdeploy.Refused)(nil)
	return errors.As(err, &refused) && string(refused.Reason()) == reason
}

// What a call about jobs can come to.
func TestJobCallErrors(t *testing.T) {
	t.Parallel()
	run := strings.Repeat("a", 32)
	for name, call := range map[string]func(*rig) error{
		"list": func(r *rig) error { _, err := r.Jobs(t.Context(), "web"); return err },
		"runs": func(r *rig) error { _, err := r.JobRuns(t.Context(), "web", "seed"); return err },
		"log":  func(r *rig) error { _, _, err := r.JobLog(t.Context(), "web", "seed", run); return err },
		"stop": func(r *rig) error { return r.StopJob(t.Context(), "web", "owner", run) },
	} {
		r := newRig(t)
		for _, err := range []error{errors.New("connection reset"), agentapi.NewError(agentapi.ReasonEngineUnavailable, "late"), agentapi.NewError(agentapi.ReasonInternal, "broke")} {
			r.host.JobsErr = err
			if got := call(r); !errors.Is(got, ErrHostSilent) {
				t.Errorf("%s, %v: %v", name, err, got)
			}
		}
		r.host.JobsErr = agentapi.NewError(agentapi.ReasonAccessDenied, "read only")
		if got := call(r); !refusedFor(got, "access_denied") || errors.Is(got, ErrHostSilent) {
			t.Errorf("%s: %v", name, got)
		}
		r.host.JobsErr, r.host.JobsRefusal = nil, &agentapi.Refusal{Reason: "busy"}
		if got := call(r); !refusedFor(got, "busy") {
			t.Errorf("%s: %v", name, got)
		}
	}

	r := newRig(t)
	// No log of a run there is, and no run.
	r.host.Runs = []*agentapi.JobRun{{Id: run, Job: "seed", State: agentapi.JobRunState_JOB_RUN_STATE_RUNNING, Log: agentapi.JobLogState_JOB_LOG_STATE_NONE}}
	if text, state, err := r.JobLog(t.Context(), "web", "seed", run); err != nil || state != host.JobLogNone || text != "" {
		t.Fatal(state, err)
	}
	for _, id := range []string{strings.Repeat("b", 32), "not an id"} {
		if _, _, err := r.JobLog(t.Context(), "web", "seed", id); !errors.Is(err, ErrNoRun) {
			t.Fatal(id, err)
		}
		if _, err := r.JobRun(t.Context(), "web", "seed", id); !errors.Is(err, ErrNoRun) {
			t.Fatal(id, err)
		}
	}
	r.host.Log = &agentapi.JobLog{Text: "done\n", State: agentapi.JobLogState_JOB_LOG_STATE_KEPT}
	if text, state, err := r.JobLog(t.Context(), "web", "seed", run); err != nil || state != host.JobLogKept || text != "done\n" {
		t.Fatal(state, err)
	}
	r.host.JobsRefusal = &agentapi.Refusal{Reason: "log_unavailable"}
	if _, state, err := r.JobLog(t.Context(), "web", "seed", run); err != nil || state != host.JobLogUnavailable {
		t.Fatal(state, err)
	}
	r.host.JobsRefusal = &agentapi.Refusal{Reason: "not_found"}
	if err := r.StopJob(t.Context(), "web", "owner", run); !errors.Is(err, ErrNoRun) {
		t.Fatal(err)
	}
	r.host.JobsRefusal, r.host.Stopped = nil, nil
	testutil.OK(t, r.StopJob(t.Context(), "web", strings.Repeat("é", 150), run))
	if got := r.host.Stopped[0]; got.GetStack() != "web" || got.GetRunId() != run || got.GetBy() != strings.Repeat("é", 100) {
		t.Fatalf("stop: %v", got)
	}
}

// deployed is a rig whose stack was deployed, with the files kept on the host.
func deployed(t *testing.T, with ...func(*Deps)) (*rig, *hostdeploy.Record) {
	t.Helper()
	r := newRig(t, with...)
	r.deploy(t)
	all, err := r.Requests.Store.List("web")
	testutil.OK(t, err)
	r.host.Snapshots = []*agentapi.Snapshot{{SnapshotId: all[0].SnapshotID, Stack: "web", Digest: all[0].ArchiveDigest}}
	return r, all[0]
}

// A job is started as last deployed with the files of that deploy, or from the
// current ones, and either way the record is only of the start.
func TestStartJobFromEitherSource(t *testing.T) {
	t.Parallel()
	r, last := deployed(t)
	testutil.OK(t, r.stacks.WriteFile("web", "compose.pkl", "amends \"x\"\n// never deployed\n"))
	uploads := r.host.Uploads
	run, err := r.StartJob(t.Context(), "web", "owner", "seed")
	testutil.OK(t, err)
	sent := r.host.Applied
	if sent.GetRequestId() != run || sent.GetRequest().GetAction() != agentapi.DeployAction_DEPLOY_ACTION_JOB_START ||
		sent.GetRequest().GetJobName() != "seed" || r.host.Uploads != uploads || sent.GetRequest().GetRecipe().GetSnapshotId() != last.SnapshotID ||
		sent.GetCause() != agentapi.JobRunCause_JOB_RUN_CAUSE_PERSON || sent.GetActor() != "owner" {
		t.Fatalf("as deployed: %v", sent)
	}
	rec, err := r.Requests.Store.Load("web", run)
	testutil.OK(t, err)
	if rec.Base != last.RequestID || rec.Unresolved() || rec.Succeeded() {
		t.Fatalf("record: %+v", rec)
	}

	run, err = Started(r.Job(t.Context(), "web", "owner", "seed", false))
	testutil.OK(t, err)
	sent = r.host.Applied
	if sent.GetRequestId() != run || sent.GetRequest().GetAction() != agentapi.DeployAction_DEPLOY_ACTION_JOB_START || r.host.Uploads != uploads+1 {
		t.Fatalf("current files: %v", sent)
	}
	if rec, err = r.Requests.Store.Load("web", run); err != nil || rec.Base != "" || rec.RunsDeployed() {
		t.Fatalf("record: %+v %v", rec, err)
	}
	// Neither start holds the stack.
	r.deploy(t)
}

func TestStartJobRefusals(t *testing.T) {
	t.Parallel()
	change := func(t *testing.T, r *rig, rec *hostdeploy.Record, f func(*hostdeploy.Record)) {
		t.Helper()
		f(rec)
		testutil.OK(t, r.Requests.Store.Save(rec))
	}
	for name, c := range map[string]struct {
		set  func(*testing.T, *rig, *hostdeploy.Record)
		want error
	}{
		"last deploy unsuccessful": {func(t *testing.T, r *rig, rec *hostdeploy.Record) {
			change(t, r, rec, func(rec *hostdeploy.Record) { rec.Outcome = hostdeploy.OutcomeFailed })
		}, hostdeploy.ErrSaveDeployFailed},
		"recovered since": {func(t *testing.T, r *rig, rec *hostdeploy.Record) {
			after := *rec
			after.RequestID, after.Action = hostdeploy.NewRequestID(), hostdeploy.ActionRecover
			at := rec.SentAt.Add(time.Millisecond)
			after.SentAt, after.CreatedAt = &at, at
			testutil.OK(t, r.Requests.Store.Save(&after))
		}, hostdeploy.ErrSaveRecovered},
		"files gone": {func(_ *testing.T, r *rig, _ *hostdeploy.Record) { r.host.Snapshots = nil }, hostdeploy.ErrSaveFilesGone},
		"other engine": {func(t *testing.T, r *rig, rec *hostdeploy.Record) {
			change(t, r, rec, func(rec *hostdeploy.Record) { rec.EngineID = "docker:two" })
		}, hostdeploy.ErrEngineChanged},
		"variables changed": {func(t *testing.T, r *rig, rec *hostdeploy.Record) {
			change(t, r, rec, func(rec *hostdeploy.Record) { rec.VariablesDigest = "other" })
		}, hostdeploy.ErrSaveVariables},
		"secrets changed": {func(t *testing.T, r *rig, rec *hostdeploy.Record) {
			change(t, r, rec, func(rec *hostdeploy.Record) { rec.BindingsRevision++ })
		}, hostdeploy.ErrSaveSecrets},
		"the job runs": {func(_ *testing.T, r *rig, _ *hostdeploy.Record) {
			r.host.Refusal = &agentapi.Refusal{Reason: "job_running"}
		}, ErrJobRunning},
		"the job began to run": {func(_ *testing.T, r *rig, _ *hostdeploy.Record) {
			r.host.ApplyRefusal = &agentapi.Refusal{Reason: "job_running"}
		}, ErrJobRunning},
		"declined as it runs": {func(_ *testing.T, r *rig, _ *hostdeploy.Record) {
			r.host.Outcome, r.host.Reason = hostdeploy.OutcomeDeclined, "job_running"
		}, ErrJobRunning},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, last := deployed(t)
			c.set(t, r, last)
			if run, err := r.StartJob(t.Context(), "web", "owner", "seed"); !errors.Is(err, c.want) || run != "" {
				t.Fatalf("%q %v", run, err)
			}
		})
	}
	t.Run("never deployed", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		if _, err := r.StartJob(t.Context(), "web", "owner", "seed"); !errors.Is(err, hostdeploy.ErrSaveNeverDeployed) || r.host.Applies != 0 {
			t.Fatal(err)
		}
	})
	t.Run("failed to start", func(t *testing.T) {
		t.Parallel()
		r, _ := deployed(t)
		r.host.Outcome, r.host.Reason = hostdeploy.OutcomeFailed, "image_unavailable"
		if run, err := r.StartJob(t.Context(), "web", "owner", "seed"); !refusedFor(err, "image_unavailable") || run != "" {
			t.Fatalf("%q %v", run, err)
		}
	})
	t.Run("no answer", func(t *testing.T) {
		t.Parallel()
		r, _ := deployed(t)
		r.host.NoResult = true
		if run, err := r.StartJob(t.Context(), "web", "owner", "seed"); !errors.Is(err, ErrHostSilent) || !hostdeploy.ValidRequestID(run) {
			t.Fatalf("%q %v", run, err)
		}
	})
}

// On a stack that needs a second person, a job as last deployed needs nobody,
// and one from the current files is reviewed as a deploy is.
func TestStartJobOnAProtectedStack(t *testing.T) {
	t.Parallel()
	r, last := deployed(t)
	testutil.OK(t, r.stacks.SetApproval("web", true, "owner"))
	testutil.OK(t, r.stacks.WriteFile("web", "compose.pkl", "amends \"x\"\n// never deployed\n"))
	applies := r.host.Applies
	if _, err := r.Job(t.Context(), "web", "owner", "seed", false); !errors.Is(err, hostdeploy.ErrNeedsApproval) || r.host.Applies != applies {
		t.Fatal(err)
	}
	if _, err := r.StartJob(t.Context(), "web", "owner", "seed"); err != nil || r.host.Applies != applies+1 {
		t.Fatal(err)
	}
	// A deploy that nobody approved, made while approval was needed, is not run.
	at := time.Now().UTC()
	last.SentAt, last.ApprovedBy = &at, ""
	testutil.OK(t, r.Requests.Store.Save(last))
	if _, err := r.StartJob(t.Context(), "web", "owner", "seed"); !errors.Is(err, hostdeploy.ErrDeployedChanged) || r.host.Applies != applies+1 {
		t.Fatal(err)
	}
}
