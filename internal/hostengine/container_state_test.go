package hostengine

import (
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
)

// A paired host's older agent says running for a container between restarts;
// what came with it says otherwise.
func TestOlderAgentCrashLoopIsNotRunning(t *testing.T) {
	restarts := uint64(3)
	got := containerInfo(&agentapi.Container{State: "running", Status: "Up 2 seconds", RestartCount: &restarts})
	if got.State != "restarting" || got.Status != "Up 2 seconds" {
		t.Fatalf("state %q, status %q", got.State, got.Status)
	}
	if got := containerInfo(&agentapi.Container{Killed: "stop"}); got.Killed != engine.KilledByStop {
		t.Fatalf("killed %q", got.Killed)
	}
	if got := containerInfo(&agentapi.Container{State: "running", Status: "Up 2 seconds"}); got.State != "running" {
		t.Fatalf("with no count: %q", got.State)
	}
}
