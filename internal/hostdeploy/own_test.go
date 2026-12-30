package hostdeploy

import (
	"context"
	"errors"
	"testing"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/engine"
)

type runsInWeb struct{ agenthost.Engine }

func (runsInWeb) InspectContainer(context.Context, string) (*engine.ContainerInfo, error) {
	return &engine.ContainerInfo{Labels: map[string]string{"dill.stack": "web", "dill.service": "brine"}}, nil
}

type stopsBrine struct{ agenthost.Deployer }

func (stopsBrine) Plan(_ context.Context, r host.Request) (host.Plan, error) {
	return host.Plan{Stack: r.Stack, Action: r.Action, Digest: "d1", Changes: []host.Change{
		{Resource: host.Resource{Kind: host.Container, Name: "web-brine", Service: "brine"}, Verb: host.VerbStop},
	}}, nil
}

func TestPlanSaysThatBrineDoesNotStopItsOwnStack(t *testing.T) {
	t.Parallel()
	agent := &agenthost.Service{Engine: runsInWeb{}, Self: "me", OwnDataFolder: true}
	agent.EnableDeploy(&agenthost.Deploying{Deployer: stopsBrine{}, Snapshots: t.TempDir()})
	f := newFake()
	f.planFor = func(in *agentapi.PlanRequest) *agentapi.PlanResponse {
		out, err := agent.Plan(context.Background(), in)
		if err != nil {
			t.Error(err)
		}
		return out
	}
	s, in := setup(t, f)
	in.Action, in.Source = ActionStop, Source{}
	_, err := s.Plan(context.Background(), in)
	var refusal *Refused
	if !errors.As(err, &refusal) || refusal.Refusal.GetDetail() != "This stack runs Brine; it cannot stop or restart itself" || f.applies != 0 {
		t.Fatalf("%v: %v", err, refusal)
	}
}
