package remoteui

import (
	"testing"

	"github.com/umayr/brine/internal/agentclient"
)

func TestAgentMappingInspectionAndInventory(t *testing.T) {
	inventory := mapInventory([]agentclient.InventoryItem{{ID: testID, Name: "n", Stack: "stack", Service: "service", State: "running", Image: "image"}})
	if len(inventory) != 1 || inventory[0].ID != testID || inventory[0].Service != "service" {
		t.Fatal(inventory)
	}
	var r agentclient.InspectResult
	r.ContainerID = testID
	r.Inspect.ID = testID
	r.Stack = "stack"
	r.Service = "service"
	r.ObservedAt = "2025-01-01T00:00:00Z"
	r.Inspect.EnvKeys = []string{"TOKEN"}
	r.Inspect.Labels = map[string]string{"dill.managed": "true"}
	r.Inspect.Ports = []agentclient.Port{{Protocol: "tcp", ContainerPort: 80}}
	r.Inspect.Mounts = []agentclient.Mount{{Destination: "/app", ReadOnly: true}}
	result, err := mapInspection(r, testID)
	if err != nil || result.ID != testID || result.Stack != "stack" || result.ObservedAt != r.ObservedAt || len(result.EnvKeys) != 1 || result.EnvKeys[0] != "TOKEN" || len(result.Ports) != 1 || result.Ports[0].ContainerPort != 80 || len(result.Mounts) != 1 || !result.Mounts[0].ReadOnly {
		t.Fatal(result, err)
	}
	r.Inspect.ID = otherID
	if _, err = mapInspection(r, testID); err == nil {
		t.Fatal("mismatched ID accepted")
	}
}

func TestRestartTextSeparatesZeroUnknownAndNotReported(t *testing.T) {
	zero, three := uint64(0), uint64(3)
	got := mapInventory([]agentclient.InventoryItem{
		{ID: testID, RestartReported: true, RestartCount: &zero},
		{ID: testID, RestartReported: true, RestartCount: &three},
		{ID: testID, RestartReported: true},
		{ID: testID},
	})
	want := []string{"Restarts: 0", "Restarts: 3", "Restarts: unknown", "Restarts: not reported by this agent"}
	state := []string{"known", "known", "unknown", "not-reported"}
	for i, c := range got {
		if c.RestartText() != want[i] || c.RestartState() != state[i] {
			t.Fatalf("%d: %q %q", i, c.RestartText(), c.RestartState())
		}
	}
}
