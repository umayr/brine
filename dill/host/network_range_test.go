//go:build linux || darwin

package host_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

func TestOpenRefusesAnUnusableNetworkRange(t *testing.T) {
	options := engineOptions(t, host.Docker, newFakeEngine(t).Socket)
	options.NetworkRange = "8.8.0.0/16"
	h, err := host.Open(t.Context(), options)
	var failure *host.Error
	if !errors.As(err, &failure) || failure.Reason != host.ReasonInvalidRequest {
		t.Fatal(h, err)
	}
}

// A deploy on an engine whose own pools are used up says on each network which
// range Dill picked, and the next plan leaves the networks as they are.
func TestUpSaysWhichNetworkRangeItPicked(t *testing.T) {
	rig := newUpRig(t, `amends "../dill.pkl"

name = "app"

networks {
  ["back"] = new Network {}
}

services {
  ["web"] {
    image = "example.invalid/web:1"
    networks { ["default"] {}; ["back"] {} }
  }
}
`, nil, func(o *host.Options) { o.NetworkRange = "10.9.0.0/24" })
	rig.engine.fullPools = true
	res := rig.up()

	said := map[string]string{}
	for _, item := range res.Resources {
		if item.Resource.Kind == host.Network {
			said[item.Resource.Name] = item.Detail
		}
	}
	for _, name := range []string{"app", "app_back"} {
		if !strings.Contains(said[name], "so Dill picked 10.9.0.") || !strings.HasSuffix(said[name], "/26 from 10.9.0.0/24") {
			t.Errorf("network %s says %q", name, said[name])
		}
	}
	if said["app"] == said["app_back"] {
		t.Errorf("both networks say %q", said["app"])
	}

	plan, err := rig.plan()
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range plan.Changes {
		if change.Resource.Kind == host.Network && change.Verb != host.VerbKeep && change.Verb != host.VerbNone {
			t.Errorf("the next plan has %s for network %s", change.Verb, change.Resource.Name)
		}
	}
}
