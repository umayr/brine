package agenthost

import (
	"context"
	"errors"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/composeproject"
)

// DescribeProject reads one Compose project as Compose data. Its answer holds
// environment values, so it is never logged.
func (s *Service) DescribeProject(ctx context.Context, request *agentapi.DescribeProjectRequest) (*agentapi.DescribeProjectResponse, error) {
	described, err := s.describeProjects(ctx, []*agentapi.ProjectChoice{{Project: request.GetProject(), Stack: request.GetStack()}})
	if err != nil {
		return nil, err
	}
	d := described[0]
	switch d.GetRefusal() {
	case agentapi.ProjectRefusal_PROJECT_REFUSAL_UNSPECIFIED:
	case agentapi.ProjectRefusal_PROJECT_REFUSAL_OWN:
		return nil, agentapi.NewError(agentapi.ReasonUnsupported, "this project runs Brine or its agent")
	case agentapi.ProjectRefusal_PROJECT_REFUSAL_TOO_LARGE:
		return nil, agentapi.NewError(agentapi.ReasonLimitExceeded, "the project has too many containers")
	default:
		return nil, agentapi.NewError(agentapi.ReasonNotFound, "the project has no service on this host")
	}
	// A caller of this method knows nothing of shared parts.
	for _, part := range d.GetShared() {
		d.Description.Notes = append(d.Description.Notes, part.GetName()+": "+part.GetText())
	}
	return fit(d.GetDescription())
}

// DescribeProjects is DescribeProject for several projects, or for some
// services of them. Its answer is never logged either.
func (s *Service) DescribeProjects(ctx context.Context, request *agentapi.DescribeProjectsRequest) (*agentapi.DescribeProjectsResponse, error) {
	described, err := s.describeProjects(ctx, request.GetProjects())
	if err != nil {
		return nil, err
	}
	return fit(&agentapi.DescribeProjectsResponse{Projects: described})
}

func (s *Service) describeProjects(ctx context.Context, choices []*agentapi.ProjectChoice) ([]*agentapi.DescribedProject, error) {
	if len(choices) == 0 || len(choices) > agentapi.MaxDescribedProjects {
		return nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "name 1 to 20 Compose projects")
	}
	var projects []string
	for _, c := range choices {
		if !host.ValidComposeProject(c.GetProject()) || len(c.GetProject()) > 128 || len(c.GetStack()) > 128 {
			return nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "a Compose project name is required")
		}
		projects = append(projects, c.GetProject())
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	read, err := s.Engine.ReadComposeProjects(ctx, projects)
	if err != nil {
		return nil, engineError(err)
	}
	var out []*agentapi.DescribedProject
	for i, in := range read {
		in.Stack, in.Services, in.Podman = choices[i].GetStack(), choices[i].GetServices(), s.Kind == agentapi.EngineKind_ENGINE_KIND_PODMAN
		out = append(out, s.describeProject(in))
	}
	return out, nil
}

func (s *Service) describeProject(in composeproject.Input) *agentapi.DescribedProject {
	refuse := func(why agentapi.ProjectRefusal) *agentapi.DescribedProject {
		return &agentapi.DescribedProject{Refusal: why}
	}
	if in.TooLarge {
		return refuse(agentapi.ProjectRefusal_PROJECT_REFUSAL_TOO_LARGE)
	}
	for _, c := range in.Containers {
		if s.Self != "" && c.Inspect.ID == s.Self {
			return refuse(agentapi.ProjectRefusal_PROJECT_REFUSAL_OWN)
		}
	}
	described, err := composeproject.Describe(in)
	switch {
	case errors.Is(err, composeproject.ErrServiceGone):
		return refuse(agentapi.ProjectRefusal_PROJECT_REFUSAL_SERVICE_GONE)
	case err != nil:
		return refuse(agentapi.ProjectRefusal_PROJECT_REFUSAL_NOT_FOUND)
	}
	out := &agentapi.DescribedProject{Version: described.Version, Description: &agentapi.DescribeProjectResponse{
		Compose: described.Compose, Notes: described.Notes, Blockers: described.Blockers, Environment: map[string]*agentapi.ServiceEnvironment{}}}
	for service, values := range described.Environment {
		out.Description.Environment[service] = &agentapi.ServiceEnvironment{Values: values}
	}
	for _, service := range described.Services {
		out.Services = append(out.Services, &agentapi.ProjectService{Name: service.Name, Running: service.Running})
	}
	for _, part := range described.Shared {
		out.Shared = append(out.Shared, &agentapi.SharedPart{Kind: part.Kind, Name: part.Name, Text: part.Text, ByCompose: part.ByCompose, Blocks: part.Blocks})
	}
	return out
}
