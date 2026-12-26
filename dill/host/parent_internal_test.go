package host

import (
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

func TestParentInterfaceIsUnknownWhereItCannotBeSeen(t *testing.T) {
	t.Parallel()
	cfg := &config.DillConfig{Networks: []config.NetworkDeclaration{{Name: "lan", Ownership: config.NetworkManaged, Parent: "eth0"}}}
	create := []Change{{Resource: Resource{Kind: Network, Name: "app_lan"}, Verb: VerbCreate}}
	if got := parentChecks(cfg, "app", create, false); len(got) != 1 || got[0].ID != CheckParentInterface || got[0].Status != CheckUnknown {
		t.Fatalf("unseen: %+v", got)
	}
	// A seen host refuses a missing interface while planning, and an existing
	// network is not created again.
	if got := parentChecks(cfg, "app", create, true); got != nil {
		t.Fatalf("seen: %+v", got)
	}
	create[0].Verb = VerbNone
	if got := parentChecks(cfg, "app", create, false); got != nil {
		t.Fatalf("existing: %+v", got)
	}
}
