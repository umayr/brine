package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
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

// The game of arcade says not now to whatever stops it, until
// GET /fixture/held?stack=arcade&running=false. An automatic deploy of lobby
// already waits for such a yes. Its beforeStop job saves the world, and fails
// after GET /fixture/held?stack=arcade&hook=fails.
const (
	arcadeStack = "arcade"
	lobbyStack  = "lobby"
	arcadeGame  = "e5555555555555555555555555555555"
)

var arcadeContainer = engine.ContainerInfo{ID: arcadeGame, Name: "arcade-game", Image: "example/game:1", State: "running", Status: "Up 3 days", Stack: arcadeStack,
	Labels: map[string]string{"dill.managed": "true", "dill.stack": arcadeStack, "dill.service": "game"}}

// gameSays is what the game said, which is shown as text whatever it holds.
const gameSays = "2 people are playing <b>ranked</b> on a-server-with-a-very-long-name-that-has-to-wrap-somewhere.example.test"

// heldRuns are the runs of those stacks' jobs, which a test ends and starts
// again with GET /fixture/held?stack=…&running=….
type heldRuns struct {
	mu   sync.Mutex
	over map[string]bool
	// hookFails has arcade's beforeStop job fail, and failed is the last
	// request it ended.
	hookFails bool
	failed    string
}

type heldRun struct {
	id, job  string
	onDeploy agentapi.JobOnDeploy
}

var held = map[string]heldRun{
	pantryStack: {"a1111111111111111111111111111111", "sync", agentapi.JobOnDeploy_JOB_ON_DEPLOY_ASK},
	cellarStack: {"b2222222222222222222222222222222", "vacuum", agentapi.JobOnDeploy_JOB_ON_DEPLOY_WAIT},
	gardenStack: {"c3333333333333333333333333333333", "water", agentapi.JobOnDeploy_JOB_ON_DEPLOY_ASK},
	// Here it is the game that says not now, and no job runs.
	arcadeStack: {},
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
	if hook := r.URL.Query().Get("hook"); hook != "" {
		h.hookFails = hook == "fails"
	} else {
		h.over[r.URL.Query().Get("stack")] = r.URL.Query().Get("running") != "true"
	}
	w.WriteHeader(http.StatusNoContent)
}

var saveWorld = &agentapi.DeployResource{Kind: "job", Name: "save-world"}

// failsHook reports that the beforeStop job of the request fails, and keeps it.
func (h *heldRuns) failsHook(request string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.hookFails {
		h.failed = request
	}
	return h.hookFails
}

// output is what arcade's failed job printed, or nil for another request.
func (h *heldRuns) output(request string) *agentapi.FailedOutputResponse {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if request != h.failed {
		return nil
	}
	return &agentapi.FailedOutputResponse{Outputs: []*agentapi.FailedOutput{{Resource: saveWorld, Lines: []string{"saving the world", "disk full"}}}}
}

// asks is the plan of a request on arcade.
func (h *heldRuns) asks(req *agentapi.DeployRequest) *agentapi.PlanResponse {
	verb := "recreate"
	if req.GetAction() == agentapi.DeployAction_DEPLOY_ACTION_TEARDOWN {
		verb = "remove"
	}
	return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Plan{Plan: &agentapi.DeployPlan{
		Stack: arcadeStack, Action: req.GetAction().String(), Digest: "fixture-digest",
		Changes:   []*agentapi.PlannedChange{{Verb: verb, Resource: &agentapi.DeployResource{Kind: "container", Name: "arcade-game", Service: "game"}}},
		AsksFirst: []string{"game"},
		Asks:      []*agentapi.PlannedAsk{{Service: "game", Jobs: []string{"nobody-playing"}}},
		Images:    &agentapi.PlanImages{Items: []*agentapi.PlannedImage{{Reference: fixtureUpdateImage, Services: []string{"game"}, Snapshots: []string{"game"}}}},
		Snapshots: []*agentapi.PlannedSnapshot{{Service: "game", Action: "save"}},
		Hooks: []*agentapi.PlannedHook{{Phase: "beforeStop", Job: "save-world", Services: []string{"game"}, Exec: true},
			{Phase: "afterStart", Job: "open-doors", Services: []string{"game"}, Exec: true}},
	}}}
}

// answers sends what became of a request on arcade.
func (h *heldRuns) answers(in *agentapi.ApplyRequest, stream grpc.ServerStreamingServer[agentapi.ApplyResponse]) error {
	result := &agentapi.DeployResult{RequestId: in.GetRequestId(), Stack: arcadeStack, Action: "up", EngineId: "docker:fixture", Outcome: "succeeded"}
	if _, saysNo := h.running(arcadeStack); saysNo && !slices.Contains(in.GetStopAnyway(), "game") {
		result.Outcome, result.Reason = "declined", "not_now"
		result.NotNow = []*agentapi.NotNow{{Service: "game", Job: "nobody-playing", Said: gameSays}}
	} else if h.failsHook(in.GetRequestId()) && !slices.Contains(in.GetStopAnyway(), "game") {
		result.Outcome, result.Reason = "failed", "job_failed"
		result.Detail = `service "game": beforeStop job "save-world" failed: disk full`
		result.Resources = []*agentapi.ResourceResult{{Resource: saveWorld, Verb: "run", State: "failed"}}
		result.Steps = []*agentapi.DeployStep{{Kind: "exec", State: "failed", Cause: "job_failed", Resource: saveWorld,
			Start: timestamppb.Now(), End: timestamppb.Now()}}
	}
	return stream.Send(&agentapi.ApplyResponse{Part: &agentapi.ApplyResponse_Result{Result: result}})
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
	// The game's data is saved, which stops it.
	if a.held != nil && in.GetStack() == arcadeStack {
		return &agentapi.ListJobsResponse{Answer: &agentapi.ListJobsResponse_Jobs{Jobs: &agentapi.Jobs{Known: true,
			Saves: []*agentapi.DeployedSave{{Service: "game", Schedule: &agentapi.JobSchedule{At: "02:00", Zone: "UTC"}}}}}}, nil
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

// seedHeld has a commit of garden wait, as after a poll that met its job, and
// one of lobby, as after a poll that was told not now. arcade was deployed, with
// a daily save of its game's data.
func seedHeld(service *deploys.Service, st *store.FSStore) error {
	if err := seedArcade(service, st); err != nil {
		return fmt.Errorf("arcade: %w", err)
	}
	run := held[gardenStack]
	for name, work := range map[string]deploys.Held{
		gardenStack: {Runs: []hostdeploy.HeldRun{{ID: run.id, Job: run.job, OnDeploy: "ask"}}},
		lobbyStack:  {NotNow: true, Said: []hostdeploy.NotNow{{Service: "game", Job: "nobody-playing", Said: gameSays}}},
	} {
		stack, err := st.Find("", name)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		work.Kind, work.Host, work.Action = deploys.HeldGit, hostdeploy.LocalHost, "deploy"
		work.For, work.Commit = deploys.GitActor+"4f2a9c1d7e", "4f2a9c1d7e"
		if err := service.HoldWork(context.Background(), stack, work); err != nil {
			return err
		}
	}
	return nil
}

func seedArcade(service *deploys.Service, st *store.FSStore) error {
	stack, err := st.Find("", arcadeStack)
	if err != nil {
		return err
	}
	plan, err := protojson.Marshal(&agentapi.DeployPlan{AsksFirst: []string{"game"},
		Images: &agentapi.PlanImages{Items: []*agentapi.PlannedImage{{Reference: fixtureUpdateImage, Services: []string{"game"}, Snapshots: []string{"game"}}}}})
	if err != nil {
		return err
	}
	sent := time.Now().UTC()
	if err := service.Requests.Store.Save(&hostdeploy.Record{Version: 1, RequestID: fmt.Sprintf("%032x", 0xa0), Stack: arcadeStack, StackID: stack.ID, Host: hostdeploy.LocalHost,
		Actor: "operator", CreatedAt: sent, SentAt: &sent, UpdatedAt: sent, Source: "workspace", Plan: plan, State: hostdeploy.StateRecorded, Outcome: hostdeploy.OutcomeSucceeded}); err != nil {
		return err
	}
	// A resume of what is not paused reads the schedules, and changes nothing.
	return service.ResumeSave(context.Background(), stack.ID, "game")
}
