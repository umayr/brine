package hostdeploy

import (
	"context"
	"slices"

	"github.com/umayr/brine/internal/agentapi"
)

// connect reaches the host and has it describe itself.
func (s *Service) connect(ctx context.Context, host string) (agentapi.HostServiceClient, *agentapi.DescribeResponse, error) {
	c, err := s.Dir.Client(host)
	if err != nil {
		return nil, nil, err
	}
	d, err := c.Describe(ctx, &agentapi.DescribeRequest{})
	if err != nil {
		return nil, nil, err
	}
	return c, d, nil
}

// describe is connect for a host that has to be able to deploy, or why it
// cannot.
func (s *Service) describe(ctx context.Context, host string) (agentapi.HostServiceClient, *agentapi.DescribeResponse, error) {
	c, d, err := s.connect(ctx, host)
	if err == nil {
		err = deployable(d)
	}
	if err != nil {
		return nil, nil, err
	}
	return c, d, nil
}

// describeInTime is describe as a phase of a Plan.
func (s *Service) describeInTime(ctx context.Context, host string) (c agentapi.HostServiceClient, d *agentapi.DescribeResponse, err error) {
	_, err = bounded(ctx, PlanAnswerTimeout, PhaseAnswer, func(ctx context.Context) (_ any, err error) {
		c, d, err = s.describe(ctx, host)
		return nil, err
	})
	return c, d, err
}

// deployable is why a host that describes itself as d cannot deploy, or nil.
func deployable(d *agentapi.DescribeResponse) error {
	switch {
	case d.GetDeploy() != nil && d.GetEngine().GetId() != "":
		return nil
	case d.GetAccess() == agentapi.Access_ACCESS_DEPLOY:
		return ErrNotReady
	}
	return ErrNotDeployable
}

// Deployable says why the host cannot deploy now, or nil.
func (s *Service) Deployable(ctx context.Context, host string) error {
	_, _, err := s.describe(ctx, host)
	return err
}

// Support is what a host's access and engine mean for the saved registry logins.
type Support struct {
	// Deploy says the host allows deploys. Any other takes no login and asks no
	// registry.
	Deploy bool
	// SavedHubLogin says a pull with a login for Docker Hub goes to Docker Hub
	// alone.
	SavedHubLogin bool
	// Podman says that is its engine.
	Podman bool
}

// Supports asks the host for its Support.
func (s *Service) Supports(ctx context.Context, host string) (Support, error) {
	_, d, err := s.connect(ctx, host)
	return supportOf(d), err
}

func supportOf(d *agentapi.DescribeResponse) Support {
	return Support{
		Deploy:        d.GetAccess() == agentapi.Access_ACCESS_DEPLOY,
		SavedHubLogin: slices.Contains(d.GetFeatures(), agentapi.Feature_FEATURE_SAVED_HUB_LOGIN),
		Podman:        d.GetEngine().GetKind() == agentapi.EngineKind_ENGINE_KIND_PODMAN,
	}
}
