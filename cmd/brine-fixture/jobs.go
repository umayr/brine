package main

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
)

// The stacks of --synthetic-jobs: the first has jobs, and the jobs of the other
// two are not known.
const (
	jobsStack       = "chores"
	jobsUnreadStack = "attic"
	jobsSilentStack = "shed"
)

var jobStacks = []string{jobsStack, jobsUnreadStack, jobsSilentStack}

// fixtureJobs keeps synthetic jobs and runs in memory. Nothing runs.
type fixtureJobs struct {
	mu   sync.Mutex
	jobs []web.StackJob
	// saves are the scheduled saves of services' data.
	saves []web.StackJob
	runs  map[string][]host.JobRunRecord // newest first
	reads map[string]int
	made  int
	// weekly is when the paused job is due once it is resumed.
	weekly time.Time
}

func newFixtureJobs(now time.Time) *fixtureJobs {
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	code := func(n int) *int { return &n }
	// next is the coming time of day, on the weekday where one is given.
	next := func(hour, minute int, day ...time.Weekday) time.Time {
		at := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, time.UTC)
		for !at.After(now) || len(day) > 0 && at.Weekday() != day[0] {
			at = at.AddDate(0, 0, 1)
		}
		return at
	}
	done := func(id, job string, cause host.JobRunCause, before, length time.Duration) host.JobRunRecord {
		return host.JobRunRecord{ID: id, Job: job, Cause: cause, State: host.JobRunSucceeded, Asked: ago(before + length),
			Started: ago(before + length), Ended: ago(before), ExitCode: code(0), Log: host.JobLogKept}
	}
	f := &fixtureJobs{runs: map[string][]host.JobRunRecord{}, reads: map[string]int{}}

	running := host.JobRunRecord{ID: "sync4", Job: "media-sync", Cause: host.JobRunBySchedule, State: host.JobRunRunning, Attempt: 1, Attempts: 1, Asked: ago(4 * time.Minute), Started: ago(4 * time.Minute)}
	stopped := host.JobRunRecord{ID: "sync2", Job: "media-sync", Cause: host.JobRunBySchedule, State: host.JobRunStopped, Asked: ago(2*time.Hour + time.Minute),
		Started: ago(2*time.Hour + time.Minute), Ended: ago(2 * time.Hour), StoppedByDeploy: "deploy-1", Replacement: "sync2b", Log: host.JobLogKept}
	again := done("sync2b", "media-sync", host.JobRunAfterDeploy, 110*time.Minute, 6*time.Minute)
	old := done("sync1", "media-sync", host.JobRunBySchedule, 3*time.Hour, 6*time.Minute)
	old.Log = host.JobLogUnavailable
	f.runs["media-sync"] = []host.JobRunRecord{running, done("sync3", "media-sync", host.JobRunBySchedule, 30*time.Minute, 6*time.Minute), again, stopped, old}

	failed := host.JobRunRecord{ID: "audit2", Job: "check-links", Cause: host.JobRunBySchedule, State: host.JobRunFailed, Reason: host.ReasonExited,
		Attempt: 2, Attempts: 2, Asked: ago(9 * time.Hour), Started: ago(9 * time.Hour), Ended: ago(9*time.Hour - 2*time.Minute), ExitCode: code(1), Log: host.JobLogCut}
	f.runs["check-links"] = []host.JobRunRecord{failed, done("audit1", "check-links", host.JobRunBySchedule, 33*time.Hour, 2*time.Minute)}
	// Before the time that it missed, whatever the time of day is.
	f.runs["dump-databases"] = []host.JobRunRecord{done("dbs1", "dump-databases", host.JobRunBySchedule, 37*time.Hour, 48*time.Second)}
	f.runs["weekly-report"] = []host.JobRunRecord{done("kids1", "weekly-report", host.JobRunBySchedule, 9*24*time.Hour, time.Minute)}
	f.runs["refresh-posters"] = []host.JobRunRecord{{ID: "posters1", Job: "refresh-posters", Cause: host.JobRunByPerson, Actor: "admin", State: host.JobRunFailed,
		Reason: host.ReasonImageUnavailable, About: &host.Resource{Kind: host.Image, Name: "ghcr.io/example/posters:2.1"}, Detail: "manifest unknown", Asked: ago(3 * time.Hour)}}

	job := func(name, schedule string, at time.Time, onDeploy host.JobOnDeploy, usual time.Duration) web.StackJob {
		j := web.StackJob{JobStatus: host.JobStatus{Name: name, Manual: schedule == "", OnDeploy: onDeploy, Usual: usual}, Schedule: schedule, Next: at}
		for _, run := range f.runs[name] {
			if run.State == host.JobRunSucceeded {
				j.Succeeded = run.Ended
				break
			}
		}
		return j
	}
	f.jobs = []web.StackJob{
		job("media-sync", "every 30 min", now.Add(26*time.Minute), host.JobAsk, 6*time.Minute),
		job("check-links", "daily 07:40", next(7, 40), host.JobRestart, 2*time.Minute),
		job("dump-databases", "daily 03:15", next(3, 15), host.JobWait, 48*time.Second),
		job("weekly-report", "sunday 09:00", next(9, 0, time.Sunday), host.JobAsk, time.Minute),
		job("refresh-posters", "", time.Time{}, host.JobAsk, 0),
		// The host lists no run of it: only Brine's records do.
		job(nightlyJob, "daily at 02:00 (UTC)", next(2, 0), host.JobAsk, 0),
	}
	for i := range 4 {
		f.jobs[i].InRecipe, f.jobs[i].Zone = true, "UTC"
	}
	f.jobs[0].Due, f.jobs[0].DueWhy = ago(34*time.Minute), "job_running"
	f.jobs[2].Due, f.jobs[2].DueWhy = next(3, 15).AddDate(0, 0, -1), "host_not_connected"
	f.jobs[3].Paused, f.jobs[3].Next = &deploys.Pause{By: "maya", At: ago(2 * 24 * time.Hour)}, time.Time{}
	f.weekly = next(9, 0, time.Sunday)
	// A service's save may have a job's name.
	for _, service := range []string{"database", "media-sync"} {
		saved := host.JobRunRecord{ID: "save-" + service, State: host.JobRunSucceeded, Asked: ago(20 * time.Hour), Started: ago(20 * time.Hour)}
		f.saves = append(f.saves, web.StackJob{JobStatus: host.JobStatus{Name: service, Last: &saved, Succeeded: saved.Asked}, Save: true,
			Schedule: "daily 04:30", Next: next(4, 30), InRecipe: true, Zone: "UTC"})
	}
	return f
}

func (f *fixtureJobs) Has(stack *store.Stack) bool { return slices.Contains(jobStacks, stack.Name) }

func (f *fixtureJobs) Jobs(_ context.Context, stack *store.Stack) ([]web.StackJob, error) {
	switch stack.Name {
	case jobsUnreadStack:
		return nil, fmt.Errorf("synthetic records that cannot be read")
	case jobsSilentStack:
		return nil, web.ErrJobsNoAnswer
	case jobsStack:
	default:
		return nil, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := slices.Concat(f.jobs, f.saves)
	for i := range out[:len(f.jobs)] {
		for _, run := range f.runs[out[i].Name] {
			if !run.State.Ended() {
				out[i].Current = &run
			} else {
				out[i].Last = &run
				break
			}
		}
	}
	return out, nil
}

func (f *fixtureJobs) Runs(_ context.Context, _ *store.Stack, job string) ([]host.JobRunRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.runs[job]), nil
}

// Log grows by a line with each read of a run that has not ended.
func (f *fixtureJobs) Log(_ context.Context, _ *store.Stack, job, run string) (web.JobOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.runs[job] {
		if r.ID != run {
			continue
		}
		text := job + ": reading example.com\n" + job + ": 212 entries\n"
		if !r.State.Ended() {
			f.reads[run]++
			for i := range f.reads[run] {
				text += fmt.Sprintf("%s: step %d\n", job, i+1)
			}
		}
		return web.JobOutput{Text: text, State: host.JobLogKept}, nil
	}
	return web.JobOutput{State: host.JobLogNone}, nil
}

func (f *fixtureJobs) Run(_ context.Context, _ *store.Stack, job, actor string) error {
	if job == "refresh-posters" {
		return web.JobRefusal("The image ghcr.io/example/posters:2.1 is not pulled, so nothing was run.")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.made++
	at := time.Now()
	f.runs[job] = append([]host.JobRunRecord{{ID: fmt.Sprintf("made%d", f.made), Job: job, Cause: host.JobRunByPerson, Actor: actor,
		State: host.JobRunRunning, Asked: at, Started: at}}, f.runs[job]...)
	return nil
}

func (f *fixtureJobs) Stop(_ context.Context, _ *store.Stack, job, run, actor string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, r := range f.runs[job] {
		if r.ID == run {
			f.runs[job][i].State, f.runs[job][i].StoppedBy, f.runs[job][i].Ended, f.runs[job][i].Log = host.JobRunStopped, actor, time.Now(), host.JobLogKept
		}
	}
	return nil
}

func (f *fixtureJobs) Pause(_ context.Context, _ *store.Stack, job, actor string) error {
	return f.schedule(f.jobs, job, paused(actor))
}

func (f *fixtureJobs) PauseSave(_ context.Context, _ *store.Stack, service, actor string) error {
	return f.schedule(f.saves, service, paused(actor))
}

func paused(actor string) func(*web.StackJob) {
	return func(j *web.StackJob) { j.Paused = &deploys.Pause{By: actor, At: time.Now()} }
}

func (f *fixtureJobs) Resume(_ context.Context, _ *store.Stack, job string) error {
	return f.schedule(f.jobs, job, func(j *web.StackJob) {
		j.Paused = nil
		if j.Next.IsZero() {
			j.Next = f.weekly
		}
	})
}

func (f *fixtureJobs) ResumeSave(_ context.Context, _ *store.Stack, service string) error {
	return f.schedule(f.saves, service, func(j *web.StackJob) { j.Paused = nil })
}

func (f *fixtureJobs) schedule(of []web.StackJob, name string, change func(*web.StackJob)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range of {
		if of[i].Name == name && of[i].InRecipe {
			change(&of[i])
			return nil
		}
	}
	return web.JobRefusal("It has no schedule.")
}

const nightlyJob = "copy-offsite"

// seedNightlyRuns records two nights of a schedule that ran nightlyJob, as
// Brine keeps them: the older failed, the newer succeeded.
func seedNightlyRuns(records *hostdeploy.Store, stack store.StackID, now time.Time) error {
	for i, night := range []struct {
		ago     time.Duration
		outcome hostdeploy.Outcome
		state   host.StepState
		exit    int32
	}{{30 * time.Hour, hostdeploy.OutcomeFailed, host.StepFailed, 1}, {6 * time.Hour, hostdeploy.OutcomeSucceeded, host.StepDone, 0}} {
		sent := now.Add(-night.ago)
		request, err := protojson.Marshal(&agentapi.DeployRequest{JobName: nightlyJob})
		if err != nil {
			return err
		}
		step := &agentapi.DeployStep{Kind: string(host.StepJob), Resource: &agentapi.DeployResource{Kind: string(host.JobRun), Name: nightlyJob},
			State: string(night.state), Start: timestamppb.New(sent), End: timestamppb.New(sent.Add(48 * time.Second)), ExitCode: &night.exit}
		if night.state == host.StepFailed {
			step.Cause = string(host.ReasonExited)
		}
		result, err := protojson.Marshal(&agentapi.DeployResult{Steps: []*agentapi.DeployStep{step}})
		if err != nil {
			return err
		}
		if err := records.Save(&hostdeploy.Record{Version: 1, RequestID: fmt.Sprintf("%032x", 0x90+i), Stack: jobsStack, StackID: stack,
			Host: hostdeploy.LocalHost, Actor: deploys.BackupActor, Action: hostdeploy.ActionJob, CreatedAt: now, SentAt: &sent, Source: "workspace",
			State: hostdeploy.StateRecorded, Outcome: night.outcome, Request: request, Result: result}); err != nil {
			return err
		}
	}
	return nil
}
