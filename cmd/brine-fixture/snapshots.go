package main

import (
	"context"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

// The rollback fixture's saved data: "library" saves before an update and can
// restore, and a restore of "reports" failed, which left its data unknown.

var (
	fixtureSaved  = hexRun("7", 32)
	fixtureSafety = hexRun("8", 32)
	fixtureStuck  = hexRun("4", 32) // its removal has no known end
)

// removals are the expired snapshots a deploy of the earlier stack deletes. A
// restore or a go back never asks for them.
func removals(req *agentapi.DeployRequest) []*agentapi.PlannedRemoval {
	if !req.GetRemoveSnapshots() {
		return []*agentapi.PlannedRemoval{{Service: "web", Waiting: 3, Why: "1 was saved with other mounts than the recipe has now"}}
	}
	at := timestamppb.New(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
	return []*agentapi.PlannedRemoval{{Service: "web", Waiting: 1, Why: "1 was saved with other mounts than the recipe has now", Snapshots: []*agentapi.RemovableSnapshot{
		{Id: fixtureStuck, Kind: "update", Created: at, ImageId: "sha256:" + hexRun("c", 64), Retry: true},
		{Id: fixtureSafety, Kind: "safety", Created: at, ImageId: "sha256:" + hexRun("f", 64)},
	}}}
}

func (a fixtureAgent) ListDataSnapshots(ctx context.Context, in *agentapi.ListDataSnapshotsRequest) (*agentapi.ListDataSnapshotsResponse, error) {
	// Nothing of arcade's game is saved yet.
	if a.held != nil && in.GetStack() == arcadeStack {
		return &agentapi.ListDataSnapshotsResponse{Answer: &agentapi.ListDataSnapshotsResponse_Snapshots{Snapshots: &agentapi.DataSnapshots{}}}, nil
	}
	if !a.rollback {
		return a.Service.ListDataSnapshots(ctx, in)
	}
	var items []*agentapi.DataSnapshot
	if in.GetStack() == earlierStack || in.GetStack() == rollbackRefusedStack {
		at := timestamppb.New(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
		// Brine restores only what a record of the stack saved.
		request := hexRun("a", 32)
		if in.GetStack() == rollbackRefusedStack {
			request = hexRun("9", 32)
		}
		items = []*agentapi.DataSnapshot{
			{Id: fixtureSaved, Service: "web", State: "saved", Created: at, ImageId: "sha256:" + hexRun("a", 64), Kind: "update", RequestId: request},
			{Id: fixtureSafety, Service: "web", State: "expired", Created: at, ImageId: "sha256:" + hexRun("f", 64), Kind: "safety", RequestId: request},
		}
		if in.GetStack() == earlierStack { // one no record of the stack saved
			items = append(items, &agentapi.DataSnapshot{Id: hexRun("6", 32), Service: "web", State: "saved", Created: at,
				ImageId: "sha256:" + hexRun("b", 64), Kind: "update", RequestId: hexRun("6", 32)},
				&agentapi.DataSnapshot{Id: fixtureStuck, Service: "web", State: "remove_unknown", Created: at,
					ImageId: "sha256:" + hexRun("c", 64), Kind: "update", RequestId: request, RemoveRequestId: hexRun("e", 32)})
		}
	}
	return &agentapi.ListDataSnapshotsResponse{Answer: &agentapi.ListDataSnapshotsResponse_Snapshots{Snapshots: &agentapi.DataSnapshots{Items: items}}}, nil
}

// savedDataSteps are the saved-data steps of a plan of the earlier stack.
func savedDataSteps(req *agentapi.DeployRequest) []*agentapi.PlannedSnapshot {
	save := &agentapi.PlannedSnapshot{Service: "web", Action: "save"}
	if len(req.GetSkipSnapshots()) > 0 {
		save = &agentapi.PlannedSnapshot{Service: "web", Action: "skipped", Detail: "left out by this request"}
	}
	id := req.GetRestore()["web"]
	if id == "" {
		return []*agentapi.PlannedSnapshot{save}
	}
	save.Kind = "safety"
	return []*agentapi.PlannedSnapshot{save, {Service: "web", Action: "restore", SnapshotId: id,
		Created: timestamppb.New(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)), ImageId: "sha256:" + hexRun("a", 64)}}
}

// seedUnknownData records a restore of "reports" that failed.
func seedUnknownData(records *hostdeploy.Store) error {
	request, err := protojson.Marshal(&agentapi.DeployRequest{Action: agentapi.DeployAction_DEPLOY_ACTION_UP, Stack: rollbackRefusedStack,
		Restore: map[string]string{"web": fixtureSaved}})
	if err != nil {
		return err
	}
	resource := func(name, verb, state string) *agentapi.ResourceResult {
		return &agentapi.ResourceResult{Resource: &agentapi.DeployResource{Kind: "snapshot", Name: name, Service: "web"}, Verb: verb, State: state}
	}
	result, err := protojson.Marshal(&agentapi.DeployResult{Outcome: "failed", Resources: []*agentapi.ResourceResult{
		resource(fixtureSafety, "save", "done"), resource(fixtureSaved, "restore", "failed"),
	}})
	if err != nil {
		return err
	}
	at := time.Now().UTC()
	return records.Save(&hostdeploy.Record{
		Version: 1, RequestID: hexRun("9", 32), Stack: rollbackRefusedStack, StackID: idOf(rollbackRefusedStack), Host: hostdeploy.LocalHost, EngineID: "docker:fixture",
		CreatedAt: at, SentAt: &at, Actor: "admin", Source: "workspace", SnapshotID: hexRun("5", 32), ArchiveDigest: hexRun("d", 64),
		Request: request, Result: result, State: hostdeploy.StateRecorded, Outcome: "failed",
	})
}
