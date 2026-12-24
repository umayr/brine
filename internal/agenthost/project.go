package agenthost

import (
	"context"
	"errors"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/composeproject"
	"github.com/umayr/brine/internal/engine"
)

// DescribeProject reads one Compose project as Compose data. Its answer holds
// environment values, so it is never logged.
func (s *Service) DescribeProject(ctx context.Context, request *agentapi.DescribeProjectRequest) (*agentapi.DescribeProjectResponse, error) {
	project, stack := request.GetProject(), request.GetStack()
	if !host.ValidComposeProject(project) || len(project) > 128 || len(stack) > 128 {
		return nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "a Compose project name is required")
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	in, err := s.Engine.ReadComposeProject(ctx, project)
	switch {
	case errors.Is(err, engine.ErrProjectTooLarge):
		return nil, agentapi.NewError(agentapi.ReasonLimitExceeded, "the project has too many containers")
	case err != nil:
		return nil, engineError(err)
	case len(in.Containers) == 0:
		return nil, agentapi.NewError(agentapi.ReasonNotFound, "the project has no container on this host")
	}
	for _, c := range in.Containers {
		if s.Self != "" && c.Inspect.ID == s.Self {
			return nil, agentapi.NewError(agentapi.ReasonUnsupported, "this project runs Brine or its agent")
		}
	}
	in.Stack, in.Podman = stack, s.Kind == agentapi.EngineKind_ENGINE_KIND_PODMAN
	description, err := composeproject.Describe(in)
	if err != nil {
		return nil, agentapi.NewError(agentapi.ReasonNotFound, "the project has no service on this host")
	}
	out := &agentapi.DescribeProjectResponse{Compose: description.Compose, Notes: description.Notes, Blockers: description.Blockers,
		Environment: map[string]*agentapi.ServiceEnvironment{}}
	for service, values := range description.Environment {
		out.Environment[service] = &agentapi.ServiceEnvironment{Values: values}
	}
	return fit(out)
}
