package dag

import (
	"slices"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

func TestPartialRemovalPreservesTransitiveOrderAndSelection(t *testing.T) {
	t.Parallel()
	cfg := &config.DillConfig{Services: map[string]*config.Service{
		"api": {DependsOn: []string{"worker"}}, "worker": {DependsOn: []string{"db"}}, "db": {}, "independent": {},
	}}
	o, err := NewRemovalOrder(cfg, "stack")
	if err != nil {
		t.Fatal(err)
	}
	// Only the two requested, immutable identities can be reordered. A missing
	// middle node must neither erase their precedence nor join the selection.
	db := orchestrator.OwnedResource{Name: "renamed-db", Service: "db", ID: "db-id"}
	api := orchestrator.OwnedResource{Name: "renamed-api", Service: "api", ID: "api-id"}
	resources := []orchestrator.OwnedResource{db, api}
	o.SortResources(resources)
	if !slices.Equal(resources, []orchestrator.OwnedResource{api, db}) {
		t.Fatalf("ordered intent: %v", resources)
	}
	o.KeepPrerequisites("api")
	if o.Check("db") == nil || o.Check("worker") == nil || o.Check("independent") != nil {
		t.Fatal("failed dependent did not isolate its branch")
	}
}
