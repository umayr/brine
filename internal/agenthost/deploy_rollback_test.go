package agenthost

import (
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
)

// Rollback, the recover choice and the container facts cross the protocol.
func TestRollbackAndRecoverReachDill(t *testing.T) {
	t.Parallel()
	c, fake, _, _ := deploying(t)
	created := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	fake.changes = []host.Change{{Resource: host.Resource{Kind: host.Container, Name: "app-web"}, Verb: host.VerbRestore,
		Container: &host.ContainerInfo{ID: "abc", Image: "web:1", ImageID: "sha256:def", Created: created}}}
	got, err := c.Plan(t.Context(), &agentapi.PlanRequest{Request: &agentapi.DeployRequest{
		Action: agentapi.DeployAction_DEPLOY_ACTION_RECOVER, Stack: "app", Recover: agentapi.RecoverChoice_RECOVER_CHOICE_PREVIOUS,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if r := fake.requests[0]; r.Action != host.Recover || r.Recover != host.RecoverPrevious || r.Rollback {
		t.Fatalf("request %+v", r)
	}
	change := got.GetPlan().GetChanges()[0]
	if info := change.GetContainer(); change.GetVerb() != "restore" || info.GetId() != "abc" || info.GetImage() != "web:1" || info.GetImageId() != "sha256:def" || !info.GetCreated().AsTime().Equal(created) {
		t.Fatalf("change %v", change)
	}
	if _, err := c.Plan(t.Context(), &agentapi.PlanRequest{Request: &agentapi.DeployRequest{
		Action: agentapi.DeployAction_DEPLOY_ACTION_UP, Stack: "app", Rollback: true,
	}}); err != nil {
		t.Fatal(err)
	}
	if r := fake.requests[1]; !r.Rollback {
		t.Fatalf("request %+v", r)
	}
}
