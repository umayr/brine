package agenthost

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/enginefake"
)

// statsEngine counts the inspects asked beside a reading, and can fail the
// reading of a container that is there.
type statsEngine struct {
	Engine
	inspects   *atomic.Int32
	unreadable *atomic.Bool
}

func (e statsEngine) InspectContainer(ctx context.Context, id string) (*engine.ContainerInfo, error) {
	e.inspects.Add(1)
	return e.Engine.InspectContainer(ctx, id)
}

func (e statsEngine) ReadContainerMetrics(ctx context.Context, id string) (engine.ContainerMetrics, error) {
	if e.unreadable.Load() {
		return engine.ContainerMetrics{}, errors.New("synthetic: unreadable")
	}
	return e.Engine.ReadContainerMetrics(ctx, id)
}

// A container that is not there, an engine that does not answer and a reading
// that fails are each said to be what they are. A reading that works needs no
// inspect of its own.
func TestStatsTellsMissingFromSilent(t *testing.T) {
	t.Parallel()
	inspects, unreadable := new(atomic.Int32), new(atomic.Bool)
	c, fake, _ := connect(t, func(s *Service) { s.Engine = statsEngine{s.Engine, inspects, unreadable} })
	ask := func(id string) error {
		_, err := c.GetContainerStats(t.Context(), &agentapi.GetContainerStatsRequest{ContainerId: id})
		return err
	}
	if err := ask(containerID); err != nil || inspects.Load() != 0 {
		t.Fatalf("%v, %d inspects beside the reading", err, inspects.Load())
	}
	wantReason(t, ask(strings.Repeat("d", 64)), agentapi.ReasonNotFound)

	unreadable.Store(true)
	err := ask(containerID)
	wantReason(t, err, agentapi.ReasonEngineUnavailable)
	if !strings.Contains(err.Error(), "readings are unavailable") {
		t.Fatal(err)
	}
	unreadable.Store(false)

	fake.Set(func(f *enginefake.Engine) { f.Down = true })
	err = ask(containerID)
	wantReason(t, err, agentapi.ReasonEngineUnavailable)
	if !strings.Contains(err.Error(), "not answering") {
		t.Fatal(err)
	}
}
