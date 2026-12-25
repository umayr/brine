package hostdeploy

import (
	"context"
	"slices"

	"github.com/umayr/brine/internal/agentapi"
)

// connect reaches the host and has it say what it can do.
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

// describe reports what the host can do, or why it cannot. Dill at an older
// version does not list its actions and applies up only; a list, once Dill gives
// one, is what the host offers.
func (s *Service) describe(ctx context.Context, host string, action Action) (agentapi.HostServiceClient, *agentapi.DescribeResponse, error) {
	c, d, err := s.connect(ctx, host)
	if err != nil {
		return nil, nil, err
	}
	info := d.GetDeploy()
	if info == nil || info.GetApi() != DeployAPI || d.GetEngine().GetId() == "" {
		return nil, nil, notDeployable(d)
	}
	if !offers(info, action) {
		if IsDeploy(action) {
			return nil, nil, ErrNotDeployable
		}
		return nil, nil, ErrActionUnavailable
	}
	return c, d, nil
}

// describeInTime is describe as a phase of a Plan.
func (s *Service) describeInTime(ctx context.Context, host string, action Action) (c agentapi.HostServiceClient, d *agentapi.DescribeResponse, err error) {
	_, err = bounded(ctx, PlanAnswerTimeout, PhaseAnswer, func(ctx context.Context) (_ any, err error) {
		c, d, err = s.describe(ctx, host, action)
		return nil, err
	})
	return c, d, err
}

// notDeployable is why an agent that did not offer deploying does not.
func notDeployable(d *agentapi.DescribeResponse) error {
	if d.GetAccess() == agentapi.Access_ACCESS_DEPLOY && (d.GetDeploy() == nil || d.GetEngine().GetId() == "") {
		return ErrNotReady
	}
	return ErrNotDeployable
}

func offers(info *agentapi.DeployInfo, action Action) bool {
	if action == ActionUpdate {
		action = ActionUp // the host lists Dill's actions
	}
	if len(info.GetActions()) == 0 {
		return action == ActionUp
	}
	return slices.Contains(info.GetActions(), string(action))
}

// Actions returns the actions the host offers, or an error when it cannot be
// asked or cannot deploy. Only these are offered to a person or a trigger.
func (s *Service) Actions(ctx context.Context, host string) ([]Action, error) {
	_, d, err := s.connect(ctx, host)
	if err != nil {
		return nil, err
	}
	info := d.GetDeploy()
	if info == nil || info.GetApi() != DeployAPI || d.GetEngine().GetId() == "" {
		return nil, notDeployable(d)
	}
	var out []Action
	for _, a := range offeredActions {
		if offers(info, a) {
			out = append(out, a)
		}
	}
	return out, nil
}

// Support is what a host's agent reports besides its actions. What it does not
// report is never offered or sent to it.
type Support struct {
	// PlanImages says its plan lists the images, which an update reads.
	PlanImages bool
	// PinnedImages says an up takes recorded image IDs, to go back with.
	PinnedImages bool
	// PullPlatform says a pull can ask for a platform.
	PullPlatform bool
	// SnapshotRemoval says an up can delete expired snapshots.
	SnapshotRemoval bool
	// ImageUpdates says it can ask registries for newer images.
	ImageUpdates bool
	// SavedLogins says it takes saved registry logins, and SavedHubLogin that a
	// pull with one for Docker Hub goes to Docker Hub alone.
	SavedLogins, SavedHubLogin bool
	// Podman says that is its engine.
	Podman bool
	// ImageVersions says it can also look for later version tags.
	ImageVersions bool
	// Storage says it holds apps back until their storage is there, and checks it.
	Storage bool
}

// Supports asks the host what its agent supports.
func (s *Service) Supports(ctx context.Context, host string) (Support, error) {
	_, d, err := s.connect(ctx, host)
	return supportOf(d), err
}

func supportOf(d *agentapi.DescribeResponse) Support {
	return Support{
		PlanImages:      d.GetDeploy().GetPlanImages(),
		PinnedImages:    d.GetDeploy().GetPinnedImages(),
		PullPlatform:    slices.Contains(d.GetFeatures(), agentapi.Feature_FEATURE_PULL_PLATFORM),
		SnapshotRemoval: d.GetDeploy().GetSnapshotRemoval(),
		ImageUpdates:    slices.Contains(d.GetFeatures(), agentapi.Feature_FEATURE_IMAGE_UPDATES),
		SavedLogins:     slices.Contains(d.GetFeatures(), agentapi.Feature_FEATURE_SAVED_LOGINS),
		SavedHubLogin:   slices.Contains(d.GetFeatures(), agentapi.Feature_FEATURE_SAVED_HUB_LOGIN),
		Podman:          d.GetEngine().GetKind() == agentapi.EngineKind_ENGINE_KIND_PODMAN,
		ImageVersions:   slices.Contains(d.GetFeatures(), agentapi.Feature_FEATURE_IMAGE_VERSIONS),
		Storage:         slices.Contains(d.GetFeatures(), agentapi.Feature_FEATURE_STORAGE),
	}
}
