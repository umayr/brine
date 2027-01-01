package deploys

// The jobs of a stack and their runs, as its host has them. A run goes on
// without Brine and without holding the stack, so nothing here waits for one.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// Why a call about jobs came to nothing. A refusal of the host's own is a
// hostdeploy.Refused, which has its reason.
var (
	// ErrHostSilent is no answer. Of a start or a stop, whether it was done is
	// not known.
	ErrHostSilent = hostdeploy.Named("host_no_answer", errors.New("the host did not answer"))
	ErrNoRun      = hostdeploy.Named("no_such_run", hostdeploy.NewNotSent("there is no such run"))
	// ErrJobRunning refuses to start a job again while it runs or waits to.
	ErrJobRunning = hostdeploy.Named("job_running", hostdeploy.NewNotSent("the job already runs or waits to"))
	// ErrRunUnreadable is an answer about a run that says no state, or about a
	// job or a save with a schedule that Brine does not know.
	ErrRunUnreadable = hostdeploy.Named("run_unreadable", errors.New("the host's answer about a run cannot be read"))
)

// jobsClient is the stack's host and the name the host knows the stack by.
func (s *Service) jobsClient(id store.StackID) (agentapi.HostServiceClient, string, error) {
	stack, err := s.stacks.Get(id)
	if err != nil {
		return nil, "", err
	}
	on, deploys := s.Host(stack)
	if !deploys {
		return nil, "", hostdeploy.ErrNotDeployable
	}
	client, err := s.Client(on)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrHostSilent, err)
	}
	return client, stack.Name, nil
}

// failedCall is what a call that failed says. An agent that names why is one
// that refused; every other failure is no answer.
func failedCall(err error) error {
	switch reason := agentapi.ReasonOf(err); reason {
	case agentapi.ReasonUnknown, agentapi.ReasonInternal, agentapi.ReasonEngineUnavailable:
		return fmt.Errorf("%w: %w", ErrHostSilent, err)
	default:
		return &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: strings.ToLower(string(reason))}}
	}
}

// Jobs are the stack's jobs, with the run that waits or runs and the last one.
func (s *Service) Jobs(ctx context.Context, stack store.StackID) (host.JobList, error) {
	client, name, err := s.jobsClient(stack)
	if err != nil {
		return host.JobList{}, err
	}
	return listJobs(ctx, client, name)
}

// listJobs is Jobs of the stack the host knows as name.
func listJobs(ctx context.Context, client agentapi.HostServiceClient, name string) (host.JobList, error) {
	ctx, cancel := context.WithTimeout(ctx, hostdeploy.PlanAnswerTimeout)
	defer cancel()
	resp, err := client.ListJobs(ctx, &agentapi.ListJobsRequest{Stack: name})
	resp = hostdeploy.Shown(ctx, resp)
	switch {
	case err != nil:
		return host.JobList{}, failedCall(err)
	case resp.GetRefusal() != nil:
		return host.JobList{}, &hostdeploy.Refused{Refusal: resp.GetRefusal()}
	case resp.GetJobs() == nil:
		return host.JobList{}, ErrHostSilent
	}
	return jobList(resp.GetJobs())
}

// JobRuns are the runs of one job that the host keeps, newest first.
func (s *Service) JobRuns(ctx context.Context, stack store.StackID, job string) ([]host.JobRunRecord, error) {
	client, name, err := s.jobsClient(stack)
	if err != nil {
		return nil, err
	}
	return listRuns(ctx, client, name, job)
}

func listRuns(ctx context.Context, client agentapi.HostServiceClient, name, job string) ([]host.JobRunRecord, error) {
	ctx, cancel := context.WithTimeout(ctx, hostdeploy.PlanAnswerTimeout)
	defer cancel()
	resp, err := client.ListJobRuns(ctx, &agentapi.ListJobRunsRequest{Stack: name, Job: job})
	resp = hostdeploy.Shown(ctx, resp)
	switch {
	case err != nil:
		return nil, failedCall(err)
	case resp.GetRefusal() != nil:
		return nil, &hostdeploy.Refused{Refusal: resp.GetRefusal()}
	case resp.GetRuns() == nil:
		return nil, ErrHostSilent
	}
	return runRecords(resp.GetRuns().GetItems())
}

// JobRun is one run of a job, or ErrNoRun.
func (s *Service) JobRun(ctx context.Context, stack store.StackID, job, run string) (host.JobRunRecord, error) {
	if !hostdeploy.ValidRequestID(run) {
		return host.JobRunRecord{}, ErrNoRun
	}
	runs, err := s.JobRuns(ctx, stack, job)
	if err != nil {
		return host.JobRunRecord{}, err
	}
	for _, r := range runs {
		if r.ID == run {
			return r, nil
		}
	}
	return host.JobRunRecord{}, ErrNoRun
}

// JobLog is what a run wrote, which may hold anything the job printed: it is
// shown and never logged or kept. A run without a log has none, or one that is
// unavailable, and no text.
func (s *Service) JobLog(ctx context.Context, stack store.StackID, job, run string) (string, host.JobLogState, error) {
	text, state, _, err := s.JobOutput(ctx, stack, job, run)
	return text, state, err
}

// JobOutput is JobLog with what the host said of a log that it cannot show.
func (s *Service) JobOutput(ctx context.Context, stack store.StackID, job, run string) (text string, state host.JobLogState, why string, err error) {
	if !hostdeploy.ValidRequestID(run) {
		return "", "", "", ErrNoRun
	}
	client, name, err := s.jobsClient(stack)
	if err != nil {
		return "", "", "", err
	}
	ctx, cancel := context.WithTimeout(ctx, hostdeploy.PlanAnswerTimeout)
	defer cancel()
	resp, err := client.ReadJobLog(ctx, &agentapi.ReadJobLogRequest{Stack: name, Job: job, RunId: run})
	if err != nil {
		return "", "", "", failedCall(err)
	}
	switch refusal := hostdeploy.Shown(ctx, resp.GetRefusal()); {
	case refusal.GetReason() == "log_unavailable":
		return "", host.JobLogUnavailable, refusal.GetDetail(), nil
	// Dill's word for no log, of a run there is as of one there is not.
	case refusal.GetReason() == string(host.ReasonNotFound):
		record, err := s.JobRun(ctx, stack, job, run)
		if err != nil || record.Log == host.JobLogNone {
			return "", host.JobLogNone, "", err
		}
		return "", host.JobLogUnavailable, "", nil
	case refusal != nil:
		return "", "", "", &hostdeploy.Refused{Refusal: refusal}
	case resp.GetLog() == nil:
		return "", "", "", ErrHostSilent
	}
	return resp.GetLog().GetText(), logState(resp.GetLog().GetState()), "", nil
}

// StartJob starts the job as it was last deployed, with the files the host kept
// of that deploy, and returns the run's ID once the host has recorded it.
func (s *Service) StartJob(ctx context.Context, stack store.StackID, by, job string) (string, error) {
	return Started(s.DeployedJob(ctx, stack, by, job))
}

// DeployedJob is StartJob for a caller that reads the request's record: see
// Started. check is hostdeploy.PlanInput.Check: it has the record before
// anything is sent.
func (s *Service) DeployedJob(ctx context.Context, stack store.StackID, by, job string, check ...func(*hostdeploy.Record) error) (hostdeploy.AutomateResult, error) {
	return s.automate(ctx, stack, checked(hostdeploy.PlanInput{Actor: by, Action: hostdeploy.ActionJobStart, Job: job, Deployed: true}, check), nil)
}

// Started reads what became of a job start: the run's ID once the host has
// recorded it, which says nothing of how the job ends. With ErrHostSilent the ID
// is of a run there may or may not be.
func Started(out hostdeploy.AutomateResult, err error) (string, error) {
	record := out.Record
	switch {
	case !out.Sent && hostdeploy.ReasonOf(err) == host.ReasonJobRunning:
		return "", fmt.Errorf("%w: %w", ErrJobRunning, err)
	case !out.Sent:
		return "", err
	case err != nil:
		return record.RequestID, fmt.Errorf("%w: %w", ErrHostSilent, err)
	case !record.Final() || record.Outcome == hostdeploy.OutcomeUnknown:
		return record.RequestID, ErrHostSilent
	case record.Outcome == hostdeploy.OutcomeSucceeded:
		return record.RequestID, nil
	}
	refused := &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: string(record.Reason), Detail: hostdeploy.ResultOf(record).GetDetail(), Job: hostdeploy.ResultOf(record).GetJob()}}
	if record.Reason == host.ReasonJobRunning {
		return "", fmt.Errorf("%w: %w", ErrJobRunning, refused)
	}
	return "", refused
}

// StopJob asks the host to stop a run that waits or runs. by is kept with the
// run.
func (s *Service) StopJob(ctx context.Context, stack store.StackID, by, run string) error {
	if !hostdeploy.ValidRequestID(run) {
		return ErrNoRun
	}
	if err := s.Requests.NotMoving(ctx, stack); err != nil {
		return err
	}
	client, name, err := s.jobsClient(stack)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, hostdeploy.PlanAnswerTimeout)
	defer cancel()
	resp, err := client.StopJobRun(ctx, &agentapi.StopJobRunRequest{Stack: name, RunId: run, By: hostdeploy.ActorName(by)})
	switch {
	case err != nil:
		return failedCall(err)
	case resp.GetRefusal().GetReason() == string(host.ReasonNotFound):
		return ErrNoRun
	case resp.GetRefusal() != nil:
		return &hostdeploy.Refused{Refusal: resp.GetRefusal()}
	}
	return nil
}
