package main

import (
	"testing"

	"github.com/umayr/dill/internal/orchestrator"
)

// A checked down of a stack with no recipe orders what it compared by the
// engine's record of shared networks, not by name alone.
func TestOrderedResourcesPutsNetworkConsumersFirst(t *testing.T) {
	intent := &orchestrator.RemovalIntent{
		Resources:      []orchestrator.OwnedResource{{Name: "s_web", ID: "b"}, {Name: "s_vpn", ID: "a"}},
		SharedNetworks: map[string]string{"b": "a"},
	}
	got := orderedResources(nil, intent)
	if len(got) != 2 || got[0].ID != "b" || got[1].ID != "a" {
		t.Fatal(got)
	}
}
