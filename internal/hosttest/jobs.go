package hosttest

import (
	"context"
	"slices"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
)

// started keeps the run a job start records, newest first as a host lists them.
func (d *DeployHost) started(in *agentapi.ApplyRequest) {
	// As Dill: a start clears the mark on the runs that were due.
	for _, r := range d.Runs {
		if r.GetJob() == in.GetRequest().GetJobName() && r.GetReplacementDue() && r.GetReplacement() == "" {
			r.Replacement = in.GetRequestId()
		}
	}
	run := &agentapi.JobRun{
		Id: in.GetRequestId(), Job: in.GetRequest().GetJobName(), State: agentapi.JobRunState_JOB_RUN_STATE_RUNNING,
		Cause: in.GetCause(), Actor: in.GetActor(), Log: agentapi.JobLogState_JOB_LOG_STATE_NONE,
	}
	if d.Now != nil {
		run.Asked = timestamppb.New(d.Now())
	}
	d.Runs = slices.Insert(d.Runs, 0, run)
}

func (d *DeployHost) ListJobs(context.Context, *agentapi.ListJobsRequest, ...grpc.CallOption) (*agentapi.ListJobsResponse, error) {
	d.JobCalls.Add(1)
	switch {
	case d.JobsErr != nil:
		return nil, d.JobsErr
	case d.JobsRefusal != nil:
		return &agentapi.ListJobsResponse{Answer: &agentapi.ListJobsResponse_Refusal{Refusal: d.JobsRefusal}}, nil
	}
	jobs := d.Jobs
	if jobs == nil {
		jobs = &agentapi.Jobs{}
	}
	return &agentapi.ListJobsResponse{Answer: &agentapi.ListJobsResponse_Jobs{Jobs: jobs}}, nil
}

func (d *DeployHost) ListJobRuns(_ context.Context, in *agentapi.ListJobRunsRequest, _ ...grpc.CallOption) (*agentapi.ListJobRunsResponse, error) {
	switch {
	case d.JobsErr != nil:
		return nil, d.JobsErr
	case d.JobsRefusal != nil:
		return &agentapi.ListJobRunsResponse{Answer: &agentapi.ListJobRunsResponse_Refusal{Refusal: d.JobsRefusal}}, nil
	}
	runs := slices.DeleteFunc(slices.Clone(d.Runs), func(r *agentapi.JobRun) bool { return r.GetJob() != in.GetJob() })
	return &agentapi.ListJobRunsResponse{Answer: &agentapi.ListJobRunsResponse_Runs{Runs: &agentapi.JobRuns{Items: runs}}}, nil
}

func (d *DeployHost) ReadJobLog(context.Context, *agentapi.ReadJobLogRequest, ...grpc.CallOption) (*agentapi.ReadJobLogResponse, error) {
	switch {
	case d.JobsErr != nil:
		return nil, d.JobsErr
	case d.JobsRefusal != nil:
		return &agentapi.ReadJobLogResponse{Answer: &agentapi.ReadJobLogResponse_Refusal{Refusal: d.JobsRefusal}}, nil
	case d.Log == nil:
		return &agentapi.ReadJobLogResponse{Answer: &agentapi.ReadJobLogResponse_Refusal{Refusal: &agentapi.Refusal{Reason: "not_found"}}}, nil
	}
	return &agentapi.ReadJobLogResponse{Answer: &agentapi.ReadJobLogResponse_Log{Log: d.Log}}, nil
}

func (d *DeployHost) StopJobRun(_ context.Context, in *agentapi.StopJobRunRequest, _ ...grpc.CallOption) (*agentapi.StopJobRunResponse, error) {
	if d.JobsErr != nil {
		return nil, d.JobsErr
	}
	d.Stopped = append(d.Stopped, in)
	return &agentapi.StopJobRunResponse{Refusal: d.JobsRefusal}, nil
}
