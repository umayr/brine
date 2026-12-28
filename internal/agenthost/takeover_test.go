package agenthost

import (
	"context"
	"slices"
	"testing"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
)

// A take-over reaches Dill as asked, what holds the services comes back on a
// refusal, and kept containers are listed and removed. A read-only agent removes
// none.
func TestTakeOverOverTheAgent(t *testing.T) {
	fake := newFakeDeployer()
	held := []host.Held{{ID: "one", Name: "shop-web-1", Service: "web", Project: "shop", Running: true, Refused: "why"}}
	fake.kept = []host.KeptContainer{{ID: "one", Name: "shop-web-1", KeptAs: "shop-web-1.dill-taken-over", Restart: "always"}}
	if got := planMessage(host.Plan{Held: held}).GetHeld(); len(got) != 1 || got[0].GetName() != "shop-web-1" || got[0].GetRefused() != "why" {
		t.Fatal(got)
	}
	refusal, err := refusalOf(context.Background(), &host.Error{Reason: host.ReasonCheckFailed, Held: held})
	if err != nil || len(refusal.GetHeld()) != 1 || refusal.GetHeld()[0].GetId() != "one" {
		t.Fatal(refusal, err)
	}
	s := &Service{}
	request, err := s.hostRequest(&Deploying{}, &agentapi.DeployRequest{Action: agentapi.DeployAction_DEPLOY_ACTION_UP, Stack: "shop", TakeOver: []string{"one"}})
	if err != nil || !slices.Equal(request.TakeOver, []string{"one"}) {
		t.Fatal(request.TakeOver, err)
	}
	s.EnableDeploy(&Deploying{Deployer: fake})
	kept, err := s.KeptContainers(context.Background(), &agentapi.KeptContainersRequest{Stack: "shop"})
	if err != nil || len(kept.GetKept().GetItems()) != 1 || kept.GetKept().GetItems()[0].GetKeptAs() != "shop-web-1.dill-taken-over" {
		t.Fatal(kept, err)
	}
	removed, err := s.RemoveKeptContainers(context.Background(), &agentapi.RemoveKeptContainersRequest{Stack: "shop", Ids: []string{"one"}})
	if err != nil || !slices.Equal(removed.GetRemoved(), []string{"shop-web-1"}) || removed.GetRefusal() != nil {
		t.Fatal(removed, err)
	}
	if agentapi.Allowed(agentapi.Access_ACCESS_READ_ONLY, agentapi.HostService_RemoveKeptContainers_FullMethodName) {
		t.Fatal("a read-only agent removes containers")
	}
}
