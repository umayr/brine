package main

import (
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
)

// The --synthetic-rollback fixture: "homepage" deploys and fails with its
// previous containers put back, "reports" cannot roll back, and "observability"
// has a container an interrupted update set aside. Nothing is run on an engine.

func setAsideContainers() []engine.ContainerInfo {
	return []engine.ContainerInfo{{ID: "f6666666666666666666666666666666", Name: "grafana.dill-previous", Image: "grafana/grafana:11.3", State: "exited", Status: "Exited (0) 5 minutes ago", Stack: "observability", Labels: map[string]string{"dill.stack": "observability"}}}
}

// rollbackPlan answers what this fixture adds to the plans, or nil.
func rollbackPlan(req *agentapi.DeployRequest, plan *agentapi.DeployPlan) *agentapi.PlanResponse {
	grafana := &agentapi.DeployResource{Kind: "container", Name: "grafana", Service: "grafana"}
	switch {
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
	if !a.rollback {
		return a.Service.Apply(in, stream)
	}
	req := in.GetRequest()
	return stream.Send(&agentapi.ApplyResponse{Part: &agentapi.ApplyResponse_Result{Result: &agentapi.DeployResult{
		RequestId: in.GetRequestId(), Stack: req.GetStack(), Action: "up", EngineId: "docker:fixture", Outcome: "failed", Reason: "health_failed",
		Resources: []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "fixture-web", Service: "fixture-web"}, Verb: "recreate", State: "restored"}},
	}}})
}

const rollbackRefusedStack = "reports"

func fixturePkl(name string) string {
	return "amends \"package://pkg.ushd.ca/dill@0.23.0#/dill.pkl\"\n\nconfig {\n  name = \"" + name + "\"\n  engine = \"docker\"\n}\n"
}
