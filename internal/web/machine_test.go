package web

import (
	"context"
	"testing"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
)

// leavingEngine fails a read whose reader has left, as a real engine does.
type leavingEngine struct{ *hosttest.Engine }

func (e leavingEngine) ReadHostDetails(ctx context.Context) (engine.HostDetails, error) {
	if err := ctx.Err(); err != nil {
		return engine.HostDetails{}, err
	}
	return e.Engine.ReadHostDetails(ctx)
}

func TestMachineNameIsNotLostWithAReaderThatLeft(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	rig.handler.Agent = agent.NewLocalAgent(leavingEngine{rig.local}, nil)
	gone, leave := context.WithCancel(context.Background())
	leave()
	rig.handler.machineName(gone)
	if got := rig.handler.machineName(context.Background()); got != "synthetic" {
		t.Errorf("the next reader was told %q", got)
	}
}
