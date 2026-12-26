package host

import (
	"testing"

	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

func TestKeptDeclaredNetworkSaysWhy(t *testing.T) {
	t.Parallel()
	network := Resource{Kind: Network, Name: "app_front"}
	a := &applyRun{
		ev: &evaluated{},
		removal: &removing{
			StackRemoval: &core.StackRemoval{Intent: &orchestrator.RemovalIntent{Stack: "app"}},
			plan:         Plan{Changes: []Change{{Resource: network, Verb: VerbKeep}}},
		},
	}
	a.buildRemoval()
	got := a.byKey[key(Network, "app_front")].res
	if got.State != ResourceKept || got.Detail != "declared networks are never removed" {
		t.Fatalf("%+v", got)
	}
}
