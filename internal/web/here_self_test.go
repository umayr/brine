package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/composeproject"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
)

// This records a gap, not a rule: an agent leaves its own container alone, and
// the pages of Brine's own machine, which go to the engine and not through the
// agent, do not. Only Bring is refused later, by the agent that reads the
// project. Turn the assertions round when the pages are fixed.
func TestThisMachinesPagesDoNotKnowBrinesOwnContainer(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	id := hosttest.ContainerID("brine")
	rig.local.Add(engine.ContainerInfo{ID: id, Name: "brine", Image: "brine:1", State: "running", Status: "Up 2 hours",
		Labels: map[string]string{composeProjectLabel: "brine-app"}})

	rig.local.Projects = map[string]composeproject.Input{"brine-app": {Project: "brine-app",
		Containers: []composeproject.Container{{Inspect: container.InspectResponse{ContainerJSONBase: &container.ContainerJSONBase{ID: id}}}}}}

	// Brine's own agent, which knows the container it runs in, refuses.
	own := &agenthost.Service{Engine: rig.local, Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER, Self: id,
		Access: func() agentapi.Access { return agentapi.Access_ACCESS_DEPLOY }}
	for _, change := range []agentapi.ContainerChange{agentapi.ContainerChange_CONTAINER_CHANGE_STOP, agentapi.ContainerChange_CONTAINER_CHANGE_RESTART} {
		if _, err := own.ChangeContainerState(t.Context(), &agentapi.ChangeContainerStateRequest{ContainerId: id, Change: change}); agentapi.ReasonOf(err) != agentapi.ReasonUnsupported {
			t.Errorf("the agent did not refuse %v: %v", change, err)
		}
	}
	read, err := own.DescribeProjects(t.Context(), &agentapi.DescribeProjectsRequest{Projects: []*agentapi.ProjectChoice{{Project: "brine-app", Stack: "brine-app"}}})
	if err != nil || read.GetProjects()[0].GetRefusal() != agentapi.ProjectRefusal_PROJECT_REFUSAL_OWN {
		t.Errorf("the agent did not refuse to bring in its own project: %v %v", read, err)
	}

	// The pages offer all of it, and Stop and Restart reach the engine.
	page := rig.get("/containers/" + id).Body.String()
	for _, verb := range []string{"stop", "restart"} {
		if !strings.Contains(page, `hx-post="/web/containers/`+id+`/`+verb+`?view=state"`) {
			t.Errorf("the page does not offer %s", verb)
		}
		if w := rig.do(http.MethodPost, "/web/containers/"+id+"/"+verb+"?view=state", rig.session, nil); w.Code != http.StatusOK {
			t.Errorf("%s: %d %s", verb, w.Code, w.Body)
		}
	}
	if got, want := strings.Join(rig.local.Changes(), ", "), "stop "+id+", restart "+id; got != want {
		t.Errorf("the engine was asked to %q", got)
	}
	if rows := rig.get("/web/containers").Body.String(); !strings.Contains(rows, "project=brine-app") {
		t.Errorf("Bring is not offered: %s", rows)
	}
}
