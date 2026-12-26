//go:build linux || darwin

package host_test

import (
	"context"
	"slices"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// networkStack is a stack that has its own network and two declared ones.
type networkStack struct{ brokerStack }

func (*networkStack) ListStackNetworks(context.Context, string) ([]string, error) {
	return []string{"app_front", "app", "app_back"}, nil
}

// A down names every network it keeps and no network removal; a stop
// touches none.
func TestRemovalPlanNamesKeptNetworks(t *testing.T) {
	t.Parallel()
	rig := brokerRig(t)
	for action, want := range map[host.Action][]string{
		host.Down: {"app keep", "app_back keep", "app_front keep"},
		host.Stop: nil,
	} {
		plan, err := rig.h.RemovalPlan(context.Background(), host.Request{Action: action, Stack: "app"}, &networkStack{})
		if err != nil {
			t.Fatal(err, detailOf(err))
		}
		var got []string
		for _, change := range plan.Changes {
			if change.Resource.Kind == host.Network {
				got = append(got, change.Resource.Name+" "+string(change.Verb))
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v", action, got)
		}
	}
}

// A down of the whole stack leaves no container of a job, also not of those its
// hooks run. A down of one service keeps them, as the stack's records, and so
// does one whose last hook fails.
func TestDownLeavesNoJobContainers(t *testing.T) {
	t.Parallel()
	for name, services := range map[string][]string{"stack": nil, "failed": nil, "service": {"web"}} {
		t.Run(name, func(t *testing.T) {
			last := map[bool]string{true: "false", false: "true"}[name == "failed"]
			r := newUpRig(t, `amends "../dill.pkl"
config { engine = "docker"
  jobs { ["before"] { image = "busybox"; command = List("true") }; ["after"] { image = "busybox"; command = List("`+last+`") } }
  services {
    ["db"] { image = "busybox" }
    ["web"] { image = "busybox"; hooks = new { beforeUp { new { job = "before" } }; beforeDown { new { job = "before" } }; afterDown { new { job = "after" } } } }
  }
}
`, nil)
			r.up()
			down := r.request()
			down.Action, down.Services, down.Recipe.ShipBinds, down.Recipe.BindRoot = host.Down, services, false, ""
			down.Timeout = 0 // it has none
			if err := r.run(down); (err != nil) != (name == "failed") {
				t.Fatal(err, detailOf(err))
			}
			r.engine.mu.Lock()
			defer r.engine.mu.Unlock()
			var jobs []string
			for _, c := range r.engine.sorted() {
				if job := c.labels["dill.job-name"]; job != "" {
					jobs = append(jobs, job)
				}
			}
			slices.Sort(jobs)
			if want := map[string][]string{"service": {"after", "before"}, "failed": {"after", "before"}}[name]; !slices.Equal(jobs, want) {
				t.Errorf("job containers: %v, want %v", jobs, want)
			}
		})
	}
}
