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
