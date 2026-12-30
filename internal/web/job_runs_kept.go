package web

// The runs that only Brine's records have. A backup schedule runs its job as a
// request of Brine's, which the host does not list among the job's runs. Once
// schedules are the recipe's, remove this file and the line of New that calls
// withKeptRuns.

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// keptRunsShown is as many runs of a job as the host lists.
const keptRunsShown = 20

type keptRuns struct {
	StackJobs
	h *Handler
}

func withKeptRuns(h *Handler, of StackJobs) StackJobs { return keptRuns{of, h} }

// records are those of Brine's that ran the job on the stack's host. With an
// error they are those that could be read.
func (k keptRuns) records(stack *store.Stack, job string) ([]*hostdeploy.Record, error) {
	on, ok := k.h.Deploys.Host(stack)
	if !ok {
		return nil, nil
	}
	all, err := k.h.Deploys.Records(stack.ID)
	if err != nil {
		slog.Warn("the runs that Brine recorded cannot be read", "stack", stack.Name, "job", job, "err", err)
	}
	return slices.DeleteFunc(all, func(r *hostdeploy.Record) bool {
		if r.Host != on || r.SentAt == nil || r.State == hostdeploy.StateReviewed || r.ActionName() != hostdeploy.ActionJob {
			return true
		}
		name, _ := r.Job()
		return name != job
	}), err
}

// Jobs has each job's current and last run and last success follow the newest of
// the host's and the records'. Runs says where the records cannot be read.
func (k keptRuns) Jobs(ctx context.Context, stack *store.Stack) ([]StackJob, error) {
	jobs, err := k.StackJobs.Jobs(ctx, stack)
	if err != nil {
		return nil, err
	}
	jobs = slices.Clone(jobs)
	for i := range jobs {
		job := &jobs[i]
		records, _ := k.records(stack, job.Name)
		for _, record := range records {
			run := keptRun(record, job.Name)
			switch {
			case !run.State.Ended():
				// The host's own run is the one that can be stopped.
				if job.Current == nil || job.Unstoppable && run.Asked.After(job.Current.Asked) {
					job.Current, job.Unstoppable = &run, true
				}
				continue
			case job.Last == nil || run.Asked.After(job.Last.Asked):
				job.Last = &run
			}
			if at := run.Ended; run.State == host.JobRunSucceeded {
				if at.IsZero() {
					at = run.Asked
				}
				if at.After(job.Succeeded) {
					job.Succeeded = at
				}
			}
		}
	}
	return jobs, nil
}

// Runs are the host's and the records', newest first. A host that does not
// answer is not stood in for.
func (k keptRuns) Runs(ctx context.Context, stack *store.Stack, job string) ([]host.JobRunRecord, error) {
	runs, err := k.StackJobs.Runs(ctx, stack, job)
	if err != nil {
		return runs, err
	}
	records, err := k.records(stack, job)
	listed := map[string]bool{}
	for _, run := range runs {
		listed[run.ID] = true
	}
	runs = slices.Clone(runs)
	for _, record := range records {
		if !listed[record.RequestID] {
			runs = append(runs, keptRun(record, job))
		}
	}
	slices.SortStableFunc(runs, func(a, b host.JobRunRecord) int { return b.Asked.Compare(a.Asked) })
	return runs[:min(len(runs), keptRunsShown)], err
}

// Log of a recorded run is what History shows of it: what the host still has of
// a job that failed.
func (k keptRuns) Log(ctx context.Context, stack *store.Stack, job, run string) (JobOutput, error) {
	records, _ := k.records(stack, job)
	at := slices.IndexFunc(records, func(r *hostdeploy.Record) bool { return r.RequestID == run })
	if at < 0 {
		return k.StackJobs.Log(ctx, stack, job, run)
	}
	if !records[at].Unresolved() {
		for _, out := range k.h.Deploys.Requests.Output(ctx, records[at]) {
			switch {
			case out.Kind != string(host.JobRun) || out.Name != job:
			case out.Unavailable:
				return JobOutput{State: host.JobLogUnavailable}, nil
			default:
				return JobOutput{Text: strings.Join(out.Lines, "\n"), State: host.JobLogKept}, nil
			}
		}
	}
	return JobOutput{State: host.JobLogNone}, nil
}

func (k keptRuns) Stop(ctx context.Context, stack *store.Stack, job, run, actor string) error {
	records, _ := k.records(stack, job)
	if slices.ContainsFunc(records, func(r *hostdeploy.Record) bool { return r.RequestID == run }) {
		return JobRefusal("This run cannot be stopped from here.")
	}
	return k.StackJobs.Stop(ctx, stack, job, run, actor)
}

// keptRun is a record of a request that ran job, as a run of it.
func keptRun(r *hostdeploy.Record, job string) host.JobRunRecord {
	run := host.JobRunRecord{ID: r.RequestID, Job: job, Cause: host.JobRunByPerson, Actor: r.Actor, Asked: r.Sent(), Log: host.JobLogNone}
	if r.Actor == deploys.BackupActor {
		run.Cause = host.JobRunBySchedule
	}
	result := hostdeploy.ResultOf(r)
	var step *agentapi.DeployStep
	for _, s := range result.GetSteps() {
		if s.GetKind() == string(host.StepJob) && s.GetResource().GetName() == job {
			step = s
		}
	}
	if start := step.GetStart(); start != nil {
		run.Started = start.AsTime()
	} else if !r.LeftNoChange() {
		run.Started = r.Sent()
	}
	switch {
	case !r.Final() && r.Unresolved():
		run.State = host.JobRunRunning
		return run
	case r.Fenced && !r.Final(), r.Outcome == hostdeploy.OutcomeDeclined:
		run.State = host.JobRunFailed
	case r.Outcome == hostdeploy.OutcomeSucceeded:
		run.State = host.JobRunSucceeded
	case r.Outcome == hostdeploy.OutcomeFailed:
		run.State = host.JobRunFailed
	// A cancel gives up the wait and leaves a job that began alone.
	case r.Outcome == hostdeploy.OutcomeCancelled && run.Started.IsZero():
		run.State = host.JobRunFailed
	default:
		run.State = host.JobRunUnknown
	}
	if end := step.GetEnd(); end != nil {
		run.Ended = end.AsTime()
	}
	if step != nil && step.ExitCode != nil {
		code := int(step.GetExitCode())
		run.ExitCode = &code
	}
	if run.State != host.JobRunSucceeded {
		run.Reason = host.Reason(step.GetCause())
		if run.Reason == "" {
			run.Reason = r.Reason
		}
		run.Detail = result.GetDetail()
		for _, item := range result.GetResources() {
			if item.GetResource().GetKind() == string(host.JobRun) && item.GetResource().GetName() == job && item.GetDetail() != "" {
				run.Detail = item.GetDetail()
			}
		}
	}
	// Output is kept only of a job that failed for what its container did.
	if !r.Unresolved() && step != nil && hostdeploy.EndedBadly(step) {
		run.Log = host.JobLogKept
	}
	return run
}
