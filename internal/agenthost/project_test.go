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

func TestDescribeProjectRefuses(t *testing.T) {
	own := []composeproject.Container{{Inspect: container.InspectResponse{ContainerJSONBase: &container.ContainerJSONBase{ID: containerID}}}}
	for name, tc := range map[string]struct {
		containers []composeproject.Container
		project    string
		reason     agentapi.Reason
	}{
		"bad name":        {own, "Not A Project", agentapi.ReasonInvalidArgument},
		"nothing there":   {nil, "app", agentapi.ReasonNotFound},
		"the agent's own": {own, "app", agentapi.ReasonUnsupported},
	} {
		client, _, _ := connect(t, func(s *Service) {
			s.Engine = projectEngine{s.Engine, tc.containers}
			s.Self = containerID
		})
		_, err := client.DescribeProject(context.Background(), &agentapi.DescribeProjectRequest{Project: tc.project, Stack: "app"})
		if got := agentapi.ReasonOf(err); got != tc.reason {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
}
