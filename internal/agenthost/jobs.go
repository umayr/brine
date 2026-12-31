package agenthost

import (
	"context"
	"regexp"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
)

// The limits of what a call about jobs names.
const (
	maxJobName   = 256
	maxStoppedBy = 200
)

var runIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

var errRunID = agentapi.NewError(agentapi.ReasonInvalidArgument, "the run ID is not valid")

// jobStack refuses a call about a stack that cannot be one, and one that names a
// job that cannot be one.
func jobStack(stack string, job ...string) error {
	if !validStack(stack) {
		return agentapi.NewError(agentapi.ReasonInvalidArgument, "the stack name is not valid")
	}
	for _, name := range job {
		if name == "" || len(name) > maxJobName {
			return agentapi.NewError(agentapi.ReasonInvalidArgument, "a job name of at most 256 bytes is required")
		}
	}
	return nil
}

func (s *Service) ListJobs(ctx context.Context, in *agentapi.ListJobsRequest) (*agentapi.ListJobsResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	if err := jobStack(in.GetStack()); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, deployReadTimeout)
	defer cancel()
	list, err := d.Deployer.Jobs(ctx, in.GetStack())
	if err != nil {
		refusal, callErr := refusalOf(ctx, err)
		if callErr != nil {
			return nil, callErr
		}
		return &agentapi.ListJobsResponse{Answer: &agentapi.ListJobsResponse_Refusal{Refusal: refusal}}, nil
	}
	jobs := &agentapi.Jobs{Known: list.Known}
	for _, job := range list.Jobs {
		jobs.Items = append(jobs.Items, jobStatusMessage(job))
	}
	for _, save := range list.Saves {
		jobs.Saves = append(jobs.Saves, deployedSaveMessage(save))
	}
	return fit(&agentapi.ListJobsResponse{Answer: &agentapi.ListJobsResponse_Jobs{Jobs: jobs}})
}

func (s *Service) ListJobRuns(ctx context.Context, in *agentapi.ListJobRunsRequest) (*agentapi.ListJobRunsResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	if err := jobStack(in.GetStack(), in.GetJob()); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, deployReadTimeout)
	defer cancel()
	records, err := d.Deployer.JobRuns(ctx, in.GetStack(), in.GetJob())
	if err != nil {
		refusal, callErr := refusalOf(ctx, err)
		if callErr != nil {
			return nil, callErr
		}
		return &agentapi.ListJobRunsResponse{Answer: &agentapi.ListJobRunsResponse_Refusal{Refusal: refusal}}, nil
	}
	runs := &agentapi.JobRuns{}
	for _, record := range records {
		runs.Items = append(runs.Items, jobRunMessage(record))
	}
	return fit(&agentapi.ListJobRunsResponse{Answer: &agentapi.ListJobRunsResponse_Runs{Runs: runs}})
}

// ReadJobLog answers with what a run wrote, which is never logged.
func (s *Service) ReadJobLog(ctx context.Context, in *agentapi.ReadJobLogRequest) (*agentapi.ReadJobLogResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	if err := jobStack(in.GetStack(), in.GetJob()); err != nil {
		return nil, err
	}
	if !runIDPattern.MatchString(in.GetRunId()) {
		return nil, errRunID
	}
	ctx, cancel := context.WithTimeout(ctx, deployReadTimeout)
	defer cancel()
	text, state, err := d.Deployer.JobLog(ctx, in.GetStack(), in.GetJob(), in.GetRunId())
	if err != nil {
		refusal, callErr := refusalOf(ctx, err)
		if callErr != nil {
			return nil, callErr
		}
		return &agentapi.ReadJobLogResponse{Answer: &agentapi.ReadJobLogResponse_Refusal{Refusal: refusal}}, nil
	}
	// A value that was removed can have left half a character, which no message
	// can carry.
	log := &agentapi.JobLog{Text: strings.ToValidUTF8(text, "�"), State: jobLogStates[state]}
	return fit(&agentapi.ReadJobLogResponse{Answer: &agentapi.ReadJobLogResponse_Log{Log: log}})
}

// StopJobRun is answered while the agent stops too, as Cancel is.
func (s *Service) StopJobRun(ctx context.Context, in *agentapi.StopJobRunRequest) (*agentapi.StopJobRunResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	if err := jobStack(in.GetStack()); err != nil {
		return nil, err
	}
	if !runIDPattern.MatchString(in.GetRunId()) {
		return nil, errRunID
	}
	if in.GetBy() == "" || len(in.GetBy()) > maxStoppedBy {
		return nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "who stops the run is required, in at most 200 bytes")
	}
	ctx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()
	if err := d.Deployer.StopJobRun(ctx, in.GetStack(), in.GetRunId(), in.GetBy()); err != nil {
		refusal, callErr := refusalOf(ctx, err)
		if callErr != nil {
			return nil, callErr
		}
		return &agentapi.StopJobRunResponse{Refusal: refusal}, nil
	}
	return &agentapi.StopJobRunResponse{}, nil
}

// A value of Dill's that is not in these is sent as unspecified.
var (
	jobOnDeploys = map[host.JobOnDeploy]agentapi.JobOnDeploy{
		host.JobAsk:     agentapi.JobOnDeploy_JOB_ON_DEPLOY_ASK,
		host.JobRestart: agentapi.JobOnDeploy_JOB_ON_DEPLOY_RESTART,
		host.JobWait:    agentapi.JobOnDeploy_JOB_ON_DEPLOY_WAIT,
	}
	jobRunStates = map[host.JobRunState]agentapi.JobRunState{
		host.JobRunWaiting:   agentapi.JobRunState_JOB_RUN_STATE_WAITING,
		host.JobRunRunning:   agentapi.JobRunState_JOB_RUN_STATE_RUNNING,
		host.JobRunSucceeded: agentapi.JobRunState_JOB_RUN_STATE_SUCCEEDED,
		host.JobRunFailed:    agentapi.JobRunState_JOB_RUN_STATE_FAILED,
		host.JobRunStopped:   agentapi.JobRunState_JOB_RUN_STATE_STOPPED,
		host.JobRunUnknown:   agentapi.JobRunState_JOB_RUN_STATE_UNKNOWN,
	}
	jobRunCauses = map[host.JobRunCause]agentapi.JobRunCause{
		host.JobRunByPerson:    agentapi.JobRunCause_JOB_RUN_CAUSE_PERSON,
		host.JobRunBySchedule:  agentapi.JobRunCause_JOB_RUN_CAUSE_SCHEDULE,
		host.JobRunAfterJob:    agentapi.JobRunCause_JOB_RUN_CAUSE_AFTER_JOB,
		host.JobRunAfterDeploy: agentapi.JobRunCause_JOB_RUN_CAUSE_AFTER_DEPLOY,
	}
	jobLogStates = map[host.JobLogState]agentapi.JobLogState{
		host.JobLogNone:        agentapi.JobLogState_JOB_LOG_STATE_NONE,
		host.JobLogKept:        agentapi.JobLogState_JOB_LOG_STATE_KEPT,
		host.JobLogCut:         agentapi.JobLogState_JOB_LOG_STATE_CUT,
		host.JobLogUnavailable: agentapi.JobLogState_JOB_LOG_STATE_UNAVAILABLE,
	}
)

// askedCause is Dill's cause for that of an apply. Unspecified says nothing, and
// Dill refuses what a request cannot take.
func askedCause(in agentapi.JobRunCause) (host.JobRunCause, error) {
	if in == agentapi.JobRunCause_JOB_RUN_CAUSE_UNSPECIFIED {
		return "", nil
	}
	for cause, message := range jobRunCauses {
		if message == in {
			return cause, nil
		}
	}
	return "", agentapi.NewError(agentapi.ReasonInvalidArgument, "the cause of the run is not known")
}

func jobRunMessage(r host.JobRunRecord) *agentapi.JobRun {
	out := &agentapi.JobRun{
		Id: r.ID, Job: r.Job, Cause: jobRunCauses[r.Cause], Actor: r.Actor, State: jobRunStates[r.State],
		Reason: string(r.Reason), Detail: r.Detail, Deploy: r.Deploy,
		Attempt: uint32(max(r.Attempt, 0)), Attempts: uint32(max(r.Attempts, 0)),
		Asked: timestamp(r.Asked), Started: timestamp(r.Started), Ended: timestamp(r.Ended),
		Container: r.Container, StoppedBy: r.StoppedBy, StoppedByDeploy: r.StoppedByDeploy,
		ReplacementDue: r.ReplacementDue, Replacement: r.Replacement, Log: jobLogStates[r.Log],
	}
	if r.About != nil {
		out.About = resourceMessage(*r.About)
	}
	if r.WaitsFor != nil {
		out.WaitsFor = resourceMessage(*r.WaitsFor)
	}
	if r.ExitCode != nil {
		out.ExitCode = new(int32(*r.ExitCode))
	}
	return out
}

func deployedSaveMessage(s host.DeployedSave) *agentapi.DeployedSave {
	return &agentapi.DeployedSave{Service: s.Service, Schedule: jobScheduleMessage(s.Schedule), WhileRunning: s.WhileRunning}
}

// jobScheduleMessage is nil for no schedule.
func jobScheduleMessage(s host.JobSchedule) *agentapi.JobSchedule {
	if s == (host.JobSchedule{}) {
		return nil
	}
	return &agentapi.JobSchedule{Every: duration(s.Every), At: s.At, Day: s.Day, Zone: s.Zone}
}

func jobStatusMessage(j host.JobStatus) *agentapi.JobStatus {
	out := &agentapi.JobStatus{
		Name: j.Name, Manual: j.Manual, OnDeploy: jobOnDeploys[j.OnDeploy], Timeout: duration(j.Timeout),
		Succeeded: timestamp(j.Succeeded), Usual: duration(j.Usual),
		Skipped: uint32(max(j.Skipped, 0)), SkippedAt: timestamp(j.SkippedAt), Removed: j.Removed,
	}
	out.Schedule = jobScheduleMessage(j.Schedule)
	if j.Current != nil {
		out.Current = jobRunMessage(*j.Current)
	}
	if j.Last != nil {
		out.Last = jobRunMessage(*j.Last)
	}
	return out
}

func plannedRunMessage(r host.PlanRun) *agentapi.PlannedRun {
	out := &agentapi.PlannedRun{
		Run: r.Run, Job: r.Job, State: jobRunStates[r.State], Started: timestamp(r.Started), Usual: duration(r.Usual),
		OnDeploy: jobOnDeploys[r.OnDeploy], Unstarted: r.Unstarted, Named: r.Named,
	}
	for _, about := range r.About {
		out.About = append(out.About, resourceMessage(about))
	}
	return out
}

// duration is nil for none.
func duration(d time.Duration) *durationpb.Duration {
	if d == 0 {
		return nil
	}
	return durationpb.New(d)
}
