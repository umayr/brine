package main

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/umayr/brine/dill/host"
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
	mu    sync.Mutex
	jobs  []web.StackJob
	runs  map[string][]host.JobRunRecord // newest first
	reads map[string]int
	made  int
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
	f.runs["dump-databases"] = []host.JobRunRecord{done("dbs1", "dump-databases", host.JobRunBySchedule, 13*time.Hour, 48*time.Second)}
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
		job("media-sync", "daily at 12:00 (UTC)", next(12, 0), host.JobAsk, 6*time.Minute),
		job("check-links", "daily at 07:40 (UTC)", next(7, 40), host.JobRestart, 2*time.Minute),
		job("dump-databases", "daily at 03:15 (UTC)", next(3, 15), host.JobWait, 48*time.Second),
		job("weekly-report", "weekly on Sunday at 09:00 (UTC)", next(9, 0, time.Sunday), host.JobAsk, time.Minute),
		job("refresh-posters", "", time.Time{}, host.JobAsk, 0),
	}
	f.jobs[0].Skipped, f.jobs[0].SkippedAt = 1, ago(34*time.Minute)
	f.jobs[3].Off, f.jobs[3].Next = "schedule off", time.Time{}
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
	out := slices.Clone(f.jobs)
	for i := range out {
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
