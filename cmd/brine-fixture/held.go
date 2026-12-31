package main

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// The stacks of --synthetic-jobs whose requests a job's run holds up: pantry's
// job asks before it is stopped, cellar's is only waited for, and a commit of
// garden already waits.
const (
	pantryStack = "pantry"
	cellarStack = "cellar"
	gardenStack = "garden"
)

// heldRuns are the runs of those stacks' jobs, which a test ends and starts
// again with GET /fixture/held?stack=…&running=….
type heldRuns struct {
	mu   sync.Mutex
	over map[string]bool
}

type heldRun struct {
	id, job  string
	onDeploy agentapi.JobOnDeploy
}

var held = map[string]heldRun{
	pantryStack: {"a1111111111111111111111111111111", "sync", agentapi.JobOnDeploy_JOB_ON_DEPLOY_ASK},
	cellarStack: {"b2222222222222222222222222222222", "vacuum", agentapi.JobOnDeploy_JOB_ON_DEPLOY_WAIT},
	gardenStack: {"c3333333333333333333333333333333", "water", agentapi.JobOnDeploy_JOB_ON_DEPLOY_ASK},
}

// running is the run of a stack's job, or false where none runs.
func (h *heldRuns) running(stack string) (heldRun, bool) {
	if h == nil {
		return heldRun{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	run, ok := held[stack]
	return run, ok && !h.over[stack]
}

func (h *heldRuns) set(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.over[r.URL.Query().Get("stack")] = r.URL.Query().Get("running") != "true"
	w.WriteHeader(http.StatusNoContent)
}

func (h *heldRuns) planned(stack string) []*agentapi.PlannedRun {
	run, ok := h.running(stack)
	if !ok {
		return nil
	}
	return []*agentapi.PlannedRun{{Run: run.id, Job: run.job, Named: run.job, OnDeploy: run.onDeploy, State: agentapi.JobRunState_JOB_RUN_STATE_RUNNING,
		Started: timestamppb.New(time.Now().Add(-4 * time.Minute))}}
}

func (a fixtureAgent) ListJobs(ctx context.Context, in *agentapi.ListJobsRequest) (*agentapi.ListJobsResponse, error) {
	if jobs := stackScheduled[in.GetStack()]; jobs != nil {
		return &agentapi.ListJobsResponse{Answer: &agentapi.ListJobsResponse_Jobs{Jobs: jobs}}, nil
	}
	if _, ok := held[in.GetStack()]; a.held == nil || !ok {
		return a.Service.ListJobs(ctx, in)
	}
	jobs := &agentapi.Jobs{Known: true}
	if run, ok := a.held.running(in.GetStack()); ok {
		jobs.Items = []*agentapi.JobStatus{{Name: run.job, OnDeploy: run.onDeploy, Current: &agentapi.JobRun{Id: run.id, Job: run.job}}}
	}
	return &agentapi.ListJobsResponse{Answer: &agentapi.ListJobsResponse_Jobs{Jobs: jobs}}, nil
}

// seedHeld has a commit of garden wait, as after a poll that met its job.
func seedHeld(service *deploys.Service, st *store.FSStore) error {
	stack, err := st.Find("", gardenStack)
	if err != nil {
		return fmt.Errorf("garden: %w", err)
	}
	run := held[gardenStack]
	return service.HoldWork(context.Background(), stack, deploys.Held{Kind: deploys.HeldGit, Host: hostdeploy.LocalHost, Action: "deploy",
		For: deploys.GitActor + "4f2a9c1d7e", Commit: "4f2a9c1d7e", Runs: []hostdeploy.HeldRun{{ID: run.id, Job: run.job, OnDeploy: "ask"}}}, false)
}
