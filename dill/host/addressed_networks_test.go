//go:build linux || darwin

package host_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

const addressedRecipe = `amends "../dill.pkl"
config { engine = "docker"
  networks { new Network { name = "lan"; ipv4 { subnet = "10.213.7.0/24"; gateway = "10.213.7.1" } } }
  services { ["web"] { image = "busybox"; networks { new NetworkAttachment { network = "lan" } } } }
}
`

// A network with subnets is made before any container. Its line in the result
// says what became of it, also when the up fails there or later.
func TestResultOfANetworkWithSubnets(t *testing.T) {
	for refuse, want := range map[string]host.ResourceState{
		"/containers/create": host.ResourceDone,
		"/networks/create":   host.ResourceFailed,
	} {
		r := newUpRig(t, addressedRecipe, nil)
		plan, err := r.plan()
		if err != nil {
			t.Fatal(err, detailOf(err))
		}
		r.engine.refuse = func(_, path string) bool { return strings.HasSuffix(path, refuse) }
		res, err := r.apply(plan, 0, "")
		if err == nil {
			t.Fatal("up succeeded without", refuse)
		}
		i := slices.IndexFunc(res.Resources, func(item host.ResourceResult) bool {
			return item.Resource == host.Resource{Kind: host.Network, Name: "app_lan"}
		})
		if i < 0 || res.Resources[i].State != want {
			t.Errorf("the engine refused %s: want the network %s: %+v", refuse, want, res.Resources)
		}
	}
}
