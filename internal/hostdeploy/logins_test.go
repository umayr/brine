package hostdeploy

import (
	"slices"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
)

func TestPlanLoginsAreForWhatThePlanPulls(t *testing.T) {
	s := &Service{Deps: Deps{Login: func(_, registry string) (*agentapi.RegistryCredentials, error) {
		return &agentapi.RegistryCredentials{Registry: registry}, nil
	}}}
	image := func(ref, pull, id string, snapshots ...string) *agentapi.PlannedImage {
		return &agentapi.PlannedImage{Reference: ref, Pull: pull, Id: id, Snapshots: snapshots}
	}
	pull := func(ref string) *agentapi.PlannedChange {
		return &agentapi.PlannedChange{Verb: "pull", Resource: &agentapi.DeployResource{Kind: "image", Name: ref}}
	}
	all := Support{SavedLogins: true, SavedHubLogin: true}
	for name, c := range map[string]struct {
		support Support
		action  Action
		changes []*agentapi.PlannedChange
		images  []*agentapi.PlannedImage
		want    []string
	}{
		"pulls":          {all, ActionUp, []*agentapi.PlannedChange{pull("a.example.com/x"), pull("a.example.com/y"), pull("nginx")}, nil, []string{"a.example.com", "docker.io"}},
		"nothing pulled": {all, ActionUp, nil, []*agentapi.PlannedImage{image("a.example.com/x", "missing", "")}, nil},
		"snapshots":      {all, ActionUp, nil, []*agentapi.PlannedImage{image("a.example.com/x", "missing", "", "db"), image("b.example.com/x", "missing", "sha256:1", "db"), image("c.example.com/x", "never", "", "db")}, []string{"a.example.com"}},
		"job":            {all, ActionJob, nil, []*agentapi.PlannedImage{image("a.example.com/x", "always", "sha256:1"), image("b.example.com/x", "missing", "sha256:1")}, []string{"a.example.com"}},
		"older agent":    {Support{}, ActionUp, []*agentapi.PlannedChange{pull("a.example.com/x")}, nil, nil},
		"mirrors":        {Support{SavedLogins: true}, ActionUp, []*agentapi.PlannedChange{pull("nginx"), pull("a.example.com/x")}, nil, []string{"a.example.com"}},
		"short on Podman": {Support{SavedLogins: true, SavedHubLogin: true, Podman: true}, ActionUp,
			[]*agentapi.PlannedChange{pull("nginx")}, nil, nil},
	} {
		plan := &agentapi.DeployPlan{Action: string(c.action), Changes: c.changes, Images: &agentapi.PlanImages{Items: c.images}}
		logins, err := s.planLogins("h1", c.support, plan)
		var got []string
		for _, l := range logins {
			got = append(got, l.GetRegistry())
		}
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
}
