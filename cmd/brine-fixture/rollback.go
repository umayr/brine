package main

import (
	"context"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
)

// The --synthetic-rollback fixture: "homepage" deploys and fails with its
// previous containers put back, "reports" cannot roll back, and "observability"
// has a container an interrupted update set aside. Nothing is run on an engine.

func setAsideContainers() []engine.ContainerInfo {
	return []engine.ContainerInfo{{ID: "f6666666666666666666666666666666", Name: "grafana.dill-previous", Image: "grafana/grafana:11.3", State: "exited", Status: "Exited (0) 5 minutes ago", Stack: "observability", Labels: map[string]string{"dill.stack": "observability"}}}
}

// photosStack waits for storage that is late after a reboot; musicStack names its
// storage in its recipe, but its container is from before Brine held it back.
const photosStack, musicStack = "photos", "music"

// rollbackContainers are theirs, and those of earlierStack.
func rollbackContainers() []engine.ContainerInfo {
	of := func(id, stack, service, state, status string) engine.ContainerInfo {
		return engine.ContainerInfo{ID: hexRun(id, 32), Name: stack + "-" + service, Image: "example/" + service + ":1", State: state, Status: status, Stack: stack,
			Labels: map[string]string{"dill.stack": stack, "dill.service": service}}
	}
	web := of("7", photosStack, "web", "exited", "Exited (127) 12 minutes ago")
	web.HoldsStorage = true
	library := []engine.ContainerInfo{of("4", earlierStack, "web", "running", "Up 3 days"), of("5", earlierStack, "db", "running", "Up 3 days")}
	library[0].Image, library[1].Image = fixtureUpdateImage, fixtureVersionedImage
	return append(library, web, of("8", photosStack, "db", "running", "Up 12 minutes"), of("9", musicStack, "web", "running", "Up 3 days"))
}

// rollbackPlan answers what this fixture adds to the plans, or nil.
func rollbackPlan(req *agentapi.DeployRequest, plan *agentapi.DeployPlan) *agentapi.PlanResponse {
	grafana := &agentapi.DeployResource{Kind: "container", Name: "grafana", Service: "grafana"}
	switch {
	case req.GetStack() == earlierStack && req.GetAction() == agentapi.DeployAction_DEPLOY_ACTION_UP:
		web := &agentapi.DeployResource{Kind: "container", Name: "library-web", Service: "web"}
		plan.Changes = []*agentapi.PlannedChange{
			{Resource: web, Verb: "recreate"},
			{Resource: &agentapi.DeployResource{Kind: "volume", Name: "library-data"}, Verb: "none"},
		}
		plan.Images = libraryImages()
		plan.Snapshots, plan.Removals = savedDataSteps(req), removals(req)
		port := &agentapi.DeployResource{Kind: "port", Name: "0.0.0.0:8096/tcp", Service: "web"}
		check := func(status, detail, remedy string) *agentapi.PlanCheck {
			return &agentapi.PlanCheck{Id: "port.available", Status: status, Resource: port, Detail: detail, Remedy: remedy}
		}
		// A deploy of the source finds its port taken; going back only cannot tell.
		plan.Checks = &agentapi.PlanChecks{Items: []*agentapi.PlanCheck{check("fail", "the port is in use by another process on this machine", "stop what listens on it, or publish another port"),
			{Id: "storage.marker", Status: "deferred", Resource: &agentapi.DeployResource{Kind: "bind", Name: "/mnt/nas/library", Service: "web"}, Detail: "the marker nas-library is read before anything changes"}}}
		if len(req.GetImages()) > 0 {
			plan.Checks.Items = []*agentapi.PlanCheck{check("unknown", "whether the port is free could not be determined", ""), check("pass", "the port is published by this stack", "")}
		}
	case req.GetAction() == agentapi.DeployAction_DEPLOY_ACTION_RECOVER:
		previous := req.GetRecover() == agentapi.RecoverChoice_RECOVER_CHOICE_PREVIOUS
		older := &agentapi.PlannedContainer{Id: hexRun("a", 32), Image: "grafana/grafana:11.3", Created: timestamppb.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))}
		newer := &agentapi.PlannedContainer{Id: hexRun("b", 32), Image: "grafana/grafana:11.4", Created: timestamppb.New(time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC))}
		verbs := [2]string{"remove", "keep"}
		if previous {
			verbs = [2]string{"restore", "remove"}
		}
		plan.Changes = []*agentapi.PlannedChange{{Resource: grafana, Verb: verbs[0], Container: older}, {Resource: grafana, Verb: verbs[1], Container: newer}}
	case req.GetRollback() && req.GetStack() == rollbackRefusedStack:
		return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: &agentapi.Refusal{Reason: "unsupported", Detail: "rollback cannot be used with a lifecycle job"}}}
	default:
		return nil
	}
	return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Plan{Plan: plan}}
}

func (a fixtureAgent) Apply(in *agentapi.ApplyRequest, stream grpc.ServerStreamingServer[agentapi.ApplyResponse]) error {
	if a.held != nil && in.GetRequest().GetStack() == arcadeStack {
		return a.held.answers(in, stream)
	}
	// A request that a job held up succeeds once it is sent.
	if _, ok := held[in.GetRequest().GetStack()]; a.held != nil && ok {
		return stream.Send(&agentapi.ApplyResponse{Part: &agentapi.ApplyResponse_Result{Result: &agentapi.DeployResult{
			RequestId: in.GetRequestId(), Stack: in.GetRequest().GetStack(), Action: "up", EngineId: "docker:fixture", Outcome: "succeeded"}}})
	}
	if !a.rollback {
		return a.Service.Apply(in, stream)
	}
	req := in.GetRequest()
	if len(req.GetImages()) > 0 {
		return stream.Send(&agentapi.ApplyResponse{Part: &agentapi.ApplyResponse_Result{Result: &agentapi.DeployResult{
			RequestId: in.GetRequestId(), Stack: req.GetStack(), Action: "up", EngineId: "docker:fixture", Outcome: "succeeded",
			Resources: []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "library-web", Service: "web"}, Verb: "recreate", State: "done", ImageId: req.GetImages()["web"]}, {Resource: &agentapi.DeployResource{Kind: "container", Name: "library-db", Service: "db"}, Verb: "none", State: "done", ImageId: "sha256:" + hexRun("a", 64)}},
		}}})
	}
	if req.GetStack() == versionsStack || req.GetStack() == boundStack {
		return stream.Send(&agentapi.ApplyResponse{Part: &agentapi.ApplyResponse_Result{Result: &agentapi.DeployResult{
			RequestId: in.GetRequestId(), Stack: req.GetStack(), Action: "up", EngineId: "docker:fixture", Outcome: "succeeded",
			Resources: []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "fixture-web", Service: "fixture-web"}, Verb: "recreate", State: "done"}},
		}}})
	}
	return stream.Send(&agentapi.ApplyResponse{Part: &agentapi.ApplyResponse_Result{Result: &agentapi.DeployResult{
		RequestId: in.GetRequestId(), Stack: req.GetStack(), Action: "up", EngineId: "docker:fixture", Outcome: "failed", Reason: "unhealthy",
		Resources: []*agentapi.ResourceResult{{Resource: rolledBackWeb, Verb: "recreate", State: "restored"}},
		Steps:     rolledBackSteps(),
	}}})
}

var rolledBackWeb = &agentapi.DeployResource{Kind: "container", Name: "fixture-web", Service: "fixture-web"}

func rolledBackSteps() []*agentapi.DeployStep {
	began := time.Now().Add(-79 * time.Second)
	step := func(kind, state string, from, to int) *agentapi.DeployStep {
		return &agentapi.DeployStep{Kind: kind, Resource: rolledBackWeb, State: state,
			Start: timestamppb.New(began.Add(time.Duration(from) * time.Second)), End: timestamppb.New(began.Add(time.Duration(to) * time.Second))}
	}
	steps := []*agentapi.DeployStep{step("checking", "done", 0, 1), step("pulling", "done", 1, 6), step("replacing", "done", 6, 14), step("health", "failed", 14, 74), step("returning", "done", 74, 79)}
	steps[0].Resource = nil
	steps[1].Resource = &agentapi.DeployResource{Kind: "image", Name: "example/web:2"}
	steps[3].Cause = "unhealthy"
	return steps
}

// FailedOutput answers what the container of a rolled back deploy last wrote.
func (a fixtureAgent) FailedOutput(ctx context.Context, in *agentapi.FailedOutputRequest) (*agentapi.FailedOutputResponse, error) {
	if out := a.held.output(in.GetRequestId()); out != nil {
		return out, nil
	}
	if !a.rollback {
		return a.Service.FailedOutput(ctx, in)
	}
	return &agentapi.FailedOutputResponse{Outputs: []*agentapi.FailedOutput{{Resource: rolledBackWeb, Lines: []string{
		"listening on :8080", "error: cannot open /data/app.db: schema 7 is newer than 6", "health check failed, 5 of 5",
	}}}}, nil
}

const rollbackRefusedStack = "reports"

// versionsStack is the one whose files --synthetic-versions lets change, and whose
// deploys succeed.
const versionsStack = "wiki"

// earlierStack has two deploys, so the earlier one can be gone back to. Its
// plan of the source fails a preflight check.
const earlierStack = "library"

// fixtureVersionedImage is written in earlierStack's recipe, to be changed.
const fixtureVersionedImage = "registry.example.com/synthetic/postgres:16.2"

func libraryImages() *agentapi.PlanImages {
	return &agentapi.PlanImages{Items: []*agentapi.PlannedImage{
		{Reference: fixtureUpdateImage, Pull: "missing", Services: []string{"web"}},
		{Reference: fixtureVersionedImage, Pull: "missing", Services: []string{"db"}},
	}}
}

// CheckImageVersions answers that a later minor and major exist of the one
// versioned image. No registry is asked.
func (fixtureAgent) CheckImageVersions(_ context.Context, r *agentapi.CheckImageVersionsRequest) (*agentapi.CheckImageVersionsResponse, error) {
	if r.GetReference() != fixtureVersionedImage {
		return &agentapi.CheckImageVersionsResponse{State: agentapi.UpdateState_UPDATE_STATE_CURRENT}, nil
	}
	return &agentapi.CheckImageVersionsResponse{State: agentapi.UpdateState_UPDATE_STATE_AVAILABLE, Source: "https://github.com/example/postgres", Newer: []*agentapi.NewerTag{
		{Step: "minor", Tag: "16.3", Digest: "sha256:" + hexRun("3", 64)},
		{Step: "major", Tag: "17.0", Digest: "sha256:" + hexRun("7", 64)},
	}}, nil
}

func (a fixtureAgent) ListSnapshots(ctx context.Context, in *agentapi.ListSnapshotsRequest) (*agentapi.ListSnapshotsResponse, error) {
	// A save of arcade looks for the project it was deployed from.
	if a.held != nil && in.GetStack() == arcadeStack {
		return &agentapi.ListSnapshotsResponse{Snapshots: []*agentapi.Snapshot{{SnapshotId: hexRun("5", 32), Stack: arcadeStack, Digest: hexRun("d", 64)}}}, nil
	}
	if !a.rollback {
		return a.Service.ListSnapshots(ctx, in)
	}
	return &agentapi.ListSnapshotsResponse{Snapshots: []*agentapi.Snapshot{{SnapshotId: hexRun("5", 32), Stack: earlierStack, Digest: hexRun("d", 64)}}}, nil
}

// seedEarlierDeploys records two successful deploys of earlierStack. The later
// one could not delete an expired snapshot.
func seedEarlierDeploys(records *hostdeploy.Store) error {
	request, err := protojson.Marshal(&agentapi.DeployRequest{Action: agentapi.DeployAction_DEPLOY_ACTION_UP, Stack: earlierStack, RemoveSnapshots: true, Recipe: &agentapi.DeployRecipe{SnapshotId: hexRun("5", 32), Entrypoint: "compose.pkl"}})
	if err != nil {
		return err
	}
	plan, err := protojson.Marshal(&agentapi.DeployPlan{Images: libraryImages()})
	if err != nil {
		return err
	}
	for i, revision := range []string{"a1b2c3d", "e4f5a6b"} {
		resources := []*agentapi.ResourceResult{
			{Resource: &agentapi.DeployResource{Kind: "container", Name: "library-web", Service: "web"}, Verb: "recreate", State: "done", ImageId: "sha256:" + hexRun(revision[:1], 64)},
			{Resource: &agentapi.DeployResource{Kind: "container", Name: "library-db", Service: "db"}, Verb: "none", State: "done", ImageId: "sha256:" + hexRun("a", 64)},
		}
		if i == 1 {
			resources = append(resources, &agentapi.ResourceResult{Resource: &agentapi.DeployResource{Kind: "snapshot", Name: fixtureStuck, Service: "web"}, Verb: "remove", State: "unknown", Detail: "the command did not finish in time"})
		}
		result, err := protojson.Marshal(&agentapi.DeployResult{Outcome: "succeeded", Resources: resources})
		if err != nil {
			return err
		}
		at := time.Now().UTC().Add(time.Duration(i) * time.Millisecond)
		if err := records.Save(&hostdeploy.Record{
			Version: 1, RequestID: hexRun(revision[:1], 32), Stack: earlierStack, StackID: idOf(earlierStack), Host: hostdeploy.LocalHost, EngineID: "docker:fixture",
			CreatedAt: at, SentAt: &at, Actor: "admin", Source: "workspace", Revision: revision,
			SnapshotID: hexRun("5", 32), ArchiveDigest: hexRun("d", 64), Request: request, Plan: plan, Result: result,
			State: hostdeploy.StateRecorded, Outcome: hostdeploy.OutcomeSucceeded,
		}); err != nil {
			return err
		}
	}
	return nil
}

func fixturePkl(name string) string {
	return "amends \"package://pkg.ushd.ca/dill@0.23.0#/dill.pkl\"\n\nname = \"" + name + "\"\n\nengine = \"docker\"\n"
}
