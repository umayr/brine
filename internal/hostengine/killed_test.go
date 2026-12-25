package hostengine

import (
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
)

func TestHostSaysWhyAContainerWasKilled(t *testing.T) {
	if got := containerInfo(&agentapi.Container{Killed: "stop"}); got.Killed != engine.KilledByStop {
		t.Fatalf("killed %q", got.Killed)
	}
}
