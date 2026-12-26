package agenthost

import (
	"context"
	"testing"

	"github.com/docker/docker/api/types/container"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/composeproject"
)

type projectEngine struct {
	Engine
	containers []composeproject.Container
}

func (e projectEngine) ReadComposeProjects(_ context.Context, projects []string) ([]composeproject.Input, error) {
	return []composeproject.Input{{Project: projects[0], Containers: e.containers}}, nil
}

func TestDescribeProjectsRefuses(t *testing.T) {
	t.Parallel()
	own := []composeproject.Container{{Inspect: container.InspectResponse{ContainerJSONBase: &container.ContainerJSONBase{ID: containerID}}}}
	for name, tc := range map[string]struct {
		containers []composeproject.Container
		project    string
		reason     agentapi.Reason
		refusal    agentapi.ProjectRefusal
	}{
		"bad name":        {own, "Not A Project", agentapi.ReasonInvalidArgument, 0},
		"nothing there":   {nil, "app", "", agentapi.ProjectRefusal_PROJECT_REFUSAL_NOT_FOUND},
		"the agent's own": {own, "app", "", agentapi.ProjectRefusal_PROJECT_REFUSAL_OWN},
	} {
		client, _, _ := connect(t, func(s *Service) {
			s.Engine = projectEngine{s.Engine, tc.containers}
			s.Self = containerID
		})
		out, err := client.DescribeProjects(context.Background(), &agentapi.DescribeProjectsRequest{Projects: []*agentapi.ProjectChoice{{Project: tc.project, Stack: "app"}}})
		if tc.reason != "" {
			if got := agentapi.ReasonOf(err); got != tc.reason {
				t.Errorf("%s: %v %v", name, got, err)
			}
		} else if err != nil || out.GetProjects()[0].GetRefusal() != tc.refusal {
			t.Errorf("%s: %v %v", name, out, err)
		}
	}
}
