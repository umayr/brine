package web

// The Jobs tab over the stack's host. Every answer is the host's: what it did
// not say is never "no jobs" and never "not started".

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/jobclock"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// deployedJobs is StackJobs over what Brine deploys with.
type deployedJobs struct{ h *Handler }

func (d deployedJobs) Has(stack *store.Stack) bool {
	on, deploys := d.h.Deploys.Host(stack)
	if !deploys {
		return false
	}
	if d.h.Deploys.HasSaveSchedules(stack) {
		return true
	}
	names, err := d.h.Deploys.Requests.DeployedJobs(stack.ID, on)
	if err != nil {
		slog.Warn("whether a stack has jobs cannot be told", "stack", stack.Name, "err", err)
	}
	return err != nil || len(names) > 0
}

func (d deployedJobs) Jobs(ctx context.Context, stack *store.Stack) ([]StackJob, error) {
	list, err := d.h.Deploys.Jobs(ctx, stack.ID)
	if err != nil {
		return nil, jobsError(err)
	}
	// The host keeps no deploy, as after a down: its list says nothing.
	if !list.Known && len(list.Jobs) == 0 {
		return nil, ErrJobsNotKnown
	}
	schedule := d.schedule(ctx, stack)
	jobs := make([]StackJob, 0, len(list.Jobs))
	for _, status := range list.Jobs {
		job := StackJob{JobStatus: status}
		if schedule.job == status.Name && status.Name != "" {
			job.Schedule, job.Next, job.Off = schedule.words, schedule.next, schedule.off
		}
		if schedule.unread {
			job.Schedule = scheduleUnread
		}
		if status.Schedule != (host.JobSchedule{}) {
			d.ofRecipe(stack, &job)
		}
		jobs = append(jobs, job)
	}
	return append(jobs, d.saves(stack, list.Saves)...), nil
}

// saves are the saves that the recipe gave a schedule at the last deploy.
func (d deployedJobs) saves(stack *store.Stack, deployed []host.DeployedSave) []StackJob {
	var out []StackJob
	var records []*hostdeploy.Record
	var unread bool
	for _, save := range deployed {
		if save.Schedule == (host.JobSchedule{}) {
			continue
		}
		if out == nil {
			var err error
			if records, err = d.h.Deploys.Records(stack.ID); err != nil {
				slog.Warn("the saves of a stack cannot be read", "stack", stack.Name, "err", err)
				unread = true
			}
		}
		job := StackJob{JobStatus: host.JobStatus{Name: save.Service, Schedule: save.Schedule}, Save: true, SaveUnread: unread}
		d.ofRecipe(stack, &job)
		last, succeeded := deploys.LastSaves(records, save.Service)
		if succeeded != nil {
			job.Succeeded = succeeded.Sent()
		}
		if last != nil {
			run := saveRun(last)
			if run.State.Ended() {
				job.Last = &run
			} else {
				job.Current = &run
			}
		}
		out = append(out, job)
	}
	return out
}

// saveRun is a save as the row of a job says a run.
func saveRun(r *hostdeploy.Record) host.JobRunRecord {
	run := host.JobRunRecord{ID: r.RequestID, Asked: r.Sent(), Started: r.Sent(), State: host.JobRunUnknown}
	switch r.Outcome {
	case hostdeploy.OutcomeSucceeded:
		run.State = host.JobRunSucceeded
	case hostdeploy.OutcomeFailed:
		run.State = host.JobRunFailed
	case hostdeploy.OutcomeDeclined:
		run.State, run.Started = host.JobRunFailed, time.Time{}
		run.Reason = r.Reason
	case hostdeploy.OutcomeCancelled:
		run.State = host.JobRunStopped
	case "", hostdeploy.OutcomeRunning:
		if !r.Fenced {
			run.State = host.JobRunRunning
		}
	}
	return run
}

// ofRecipe is the schedule that the recipe gave the job, or the save, at the
// last deploy.
func (d deployedJobs) ofRecipe(stack *store.Stack, job *StackJob) {
	of := d.h.Deploys.ScheduleOf
	if job.Save {
		of = d.h.Deploys.SaveScheduleOf
	}
	known := of(stack, job.Name, job.JobStatus.Schedule)
	job.InRecipe, job.Schedule, job.Off = true, recipeSchedule(job.JobStatus.Schedule), ""
	job.Zone, job.Next, job.Paused = known.Zone, known.Next, known.Paused
	job.Due, job.DueWhy = known.Due, known.Why
	if loc, err := jobclock.Zone(known.Zone); err == nil && !known.Due.IsZero() {
		job.Due = known.Due.In(loc)
	}
	if known.Why != "" && known.Due.IsZero() {
		job.Off = scheduleUnread
	}
}

// recipeSchedule is a recipe's schedule in words.
func recipeSchedule(s host.JobSchedule) string {
	switch {
	case s.Every > 0 && s.At != "":
		return "every " + jobEvery(s.Every) + " from " + s.At
	case s.Every > 0:
		return "every " + jobEvery(s.Every)
	}
	return cmp.Or(s.Day, "daily") + " " + s.At
}

func jobEvery(d time.Duration) string {
	if d%time.Hour == 0 {
		return strconv.Itoa(int(d/time.Hour)) + " h"
	}
	return strconv.Itoa(int(d/time.Minute)) + " min"
}

func (d deployedJobs) Pause(ctx context.Context, stack *store.Stack, job, actor string) error {
	return scheduleRefusal(d.h.Deploys.PauseJob(ctx, stack.ID, actor, job))
}

func (d deployedJobs) Resume(ctx context.Context, stack *store.Stack, job string) error {
	return scheduleRefusal(d.h.Deploys.ResumeJob(ctx, stack.ID, job))
}

func (d deployedJobs) PauseSave(ctx context.Context, stack *store.Stack, service, actor string) error {
	return scheduleRefusal(d.h.Deploys.PauseSave(ctx, stack.ID, actor, service))
}

func (d deployedJobs) ResumeSave(ctx context.Context, stack *store.Stack, service string) error {
	return scheduleRefusal(d.h.Deploys.ResumeSave(ctx, stack.ID, service))
}

// scheduleRefusal is why a schedule was not paused or resumed. Nothing of it
// happens on the host, so an error is always one of nothing done.
func scheduleRefusal(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, deploys.ErrNoSaveSchedule):
		return JobRefusal("The save has no schedule.")
	case errors.Is(err, deploys.ErrNoSchedule):
		return JobRefusal("The job has no schedule.")
	case errors.Is(err, deploys.ErrSchedulesUnread):
		return JobRefusal("The saved schedules cannot be read, so nothing was changed.")
	}
	slog.Warn("a schedule was not changed", "err", err)
	return JobRefusal("It could not be saved, so nothing was changed.")
}

func (d deployedJobs) Runs(ctx context.Context, stack *store.Stack, job string) ([]host.JobRunRecord, error) {
	runs, err := d.h.Deploys.JobRuns(ctx, stack.ID, job)
	return runs, jobsError(err)
}

func (d deployedJobs) Log(ctx context.Context, stack *store.Stack, job, run string) (JobOutput, error) {
	text, state, why, err := d.h.Deploys.JobOutput(ctx, stack.ID, job, run)
	if err != nil {
		return JobOutput{}, jobsError(err)
	}
	return JobOutput{Text: text, State: state, Why: why}, nil
}

func (d deployedJobs) Run(ctx context.Context, stack *store.Stack, job, actor string) error {
	_, err := d.h.Deploys.StartJob(ctx, stack.ID, actor, job)
	switch {
	case err == nil:
		return nil
	// The host may or may not have started it.
	case errors.Is(err, deploys.ErrHostSilent):
		return jobsError(err)
	}
	// Every other error of a start says that nothing was started.
	slog.Warn("a job was not started", "stack", stack.Name, "job", job, "err", err)
	if hostdeploy.NeedsRetry(err, job) {
		return ErrJobRetry
	}
	return jobRefusal(err)
}

func (d deployedJobs) Stop(ctx context.Context, stack *store.Stack, job, run, actor string) error {
	err := d.h.Deploys.StopJob(ctx, stack.ID, actor, run)
	var refused *hostdeploy.Refused
	switch {
	case err == nil:
		return nil
	case errors.Is(err, deploys.ErrHostSilent):
		return jobsError(err)
	case errors.Is(err, deploys.ErrNoRun), errors.As(err, &refused), errors.Is(err, hostdeploy.ErrNotDeployable):
		return jobRefusal(err)
	}
	if code, _ := hostdeploy.HeldReason(err); code != "" {
		return jobRefusal(err)
	}
	return err
}

// jobsError is an error of a read in the words of StackJobs.
func jobsError(err error) error {
	if errors.Is(err, deploys.ErrHostSilent) {
		return fmt.Errorf("%w: %w", ErrJobsNoAnswer, err)
	}
	return err
}

// jobRefusal is why nothing was done, as one sentence.
func jobRefusal(err error) JobRefusal {
	var refused *hostdeploy.Refused
	var blocked *hostdeploy.BlockedError
	_, held := hostdeploy.HeldReason(err)
	switch {
	case errors.Is(err, deploys.ErrJobRunning):
		return JobRefusal(findings.RefusalSentences[string(host.ReasonJobRunning)])
	case errors.Is(err, deploys.ErrNoRun):
		return "That run has already ended."
	case errors.Is(err, hostdeploy.ErrNeedsApproval):
		return JobRefusal(approvalWhy(err))
	case held != "":
		return JobRefusal(sentence(held) + ".")
	case errors.As(err, &blocked):
		return "An earlier request on this stack has no final answer yet."
	case errors.As(err, &refused):
		code := refused.Refusal.GetReason()
		if said, ok := findings.RefusalSentences[code]; ok {
			return JobRefusal(said)
		}
		return JobRefusal("The host refused: " + strings.ReplaceAll(code, "_", " ") + ".")
	case errors.Is(err, hostdeploy.ErrNotDeployable):
		return "This host cannot deploy right now."
	}
	return JobRefusal(sentence(strings.TrimSuffix(safeError(err), ".")) + ".")
}

const scheduleUnread = "schedule not readable"

// jobSchedule is the stack's backup schedule where it runs a job.
type jobSchedule struct {
	job, words, off string
	next            time.Time
	// unread says that the schedules could not be read.
	unread bool
}

// schedule is what was saved in the Backups tab, in the tab's words. One that
// will not run has no next time and says why.
func (d deployedJobs) schedule(ctx context.Context, stack *store.Stack) jobSchedule {
	h := d.h
	if h.Webhooks == nil {
		return jobSchedule{unread: h.WebhooksFailed}
	}
	trigger, err := h.Webhooks.BackupTrigger(ctx, webhooks.StackID(stack.ID, stack.CreatedAt))
	if err != nil {
		slog.Warn("the schedule of a stack cannot be read", "stack", stack.Name, "err", err)
		return jobSchedule{unread: true}
	}
	if trigger == nil || trigger.Job == "" || trigger.Schedule == nil {
		return jobSchedule{}
	}
	at := *trigger.Schedule
	out := jobSchedule{job: trigger.Job, words: scheduleWords(at.Day, at.At, at.Zone)}
	targets, ok := h.Triggers.(backupTargets)
	switch {
	case !trigger.Enabled:
		out.off = "schedule off"
	case ok && targets.BackupTargetID(stack) != trigger.TargetID:
		out.off = "schedule for another target"
	default:
		if out.next, err = at.Next(time.Now()); err != nil {
			slog.Warn("the next time of a schedule cannot be told", "stack", stack.Name, "err", err)
		}
	}
	return out
}

// scheduleWords are those of the Backups tab's line of a schedule.
func scheduleWords(day, at, zone string) string {
	return scheduleDays(day) + " at " + at + " (" + zone + ")"
}
