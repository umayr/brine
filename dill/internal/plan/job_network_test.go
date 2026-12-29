package plan

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

// A network only a job joins is checked by every plan and listed when the plan
// runs the job.
func TestPlanNetworksOfJobs(t *testing.T) {
	cfg := func(hooked bool) *config.DillConfig {
		svc := &config.Service{Image: "img"}
		if hooked {
			svc.Hooks = &config.LifecycleHooks{BeforeUp: []config.Hook{{Job: "audit"}}}
		}
		c := &config.DillConfig{Engine: "docker",
			Networks: []config.NetworkDeclaration{{Name: "shared", Ownership: config.NetworkExternal}, {Name: "back", Ownership: config.NetworkManaged}},
			Services: map[string]*config.Service{"web": svc},
			Jobs: map[string]*config.Job{
				"first": {Image: "img", Command: []string{"true"}, Networks: []config.NetworkAttachment{{Network: "back"}}},
				"audit": {Image: "img", Command: []string{"true"}, AfterJobs: []string{"first"}, Networks: []config.NetworkAttachment{{Network: "shared"}}},
			}}
		if err := config.BindNetworks(c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	for hooked, want := range map[bool][]string{true: {"app_back", "shared"}, false: nil} {
		c := cfg(hooked)
		p, err := Compute(context.Background(), c, &networkEngine{}, "app")
		if err != nil {
			t.Fatal(err)
		}
		p.PopulateHooks(c)
		p.PopulateHooks(c)
		var got []string
		for _, n := range p.Networks {
			got = append(got, n.Name)
		}
		if !slices.Equal(got, want) {
			t.Errorf("hooked %v: %q, want %q", hooked, got, want)
		}
		_, err = Compute(context.Background(), c, &networkEngine{missing: map[string]bool{"shared": true}}, "app")
		if err == nil || !strings.HasPrefix(err.Error(), `job "audit": `) {
			t.Errorf("hooked %v: %v", hooked, err)
		}
	}
}
