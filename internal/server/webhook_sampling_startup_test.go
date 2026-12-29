package server

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
)

type startupObservationEngine struct {
	engine.Engine
	once   sync.Once
	called chan struct{}
}

func (e *startupObservationEngine) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	e.once.Do(func() { close(e.called) })
	return []engine.ContainerInfo{}, nil
}
func TestProductionWebhookStartupStartsAndJoinsRuntimeSampling(t *testing.T) {
	t.Parallel()
	t.Run("webhooks on", func(t *testing.T) { samplesFromTheStart(t, true) })
	// Apps are watched, and started again, whether or not webhooks are sent.
	t.Run("webhooks off", func(t *testing.T) { samplesFromTheStart(t, false) })
}

func samplesFromTheStart(t *testing.T, on bool) {
	t.Parallel()
	runtime := &startupObservationEngine{called: make(chan struct{})}
	runner := dill.New()
	runner.Engine = "docker"
	runner.Socket = "/synthetic/runtime.sock"
	d := webhookDeps(t)
	d.Config.WebhooksEnabled, d.Config.Given = on, map[string]bool{"webhooks-enabled": true}
	d.Agent = agent.NewLocalAgent(runtime, runner)
	s := newServer(t, d)
	// With nothing set up and no stack to start again, nothing is sampled.
	if _, e := s.Stacks.Create("app", ""); e != nil {
		t.Fatal(e)
	}
	s.workWebhooks()
	select {
	case <-runtime.called:
	case <-time.After(3 * time.Second):
		t.Fatal("production startup did not start observations")
	}
	if e := s.close(); e != nil {
		t.Fatal(e)
	}
	if s.webhooks.Health().Observations != "stopped" {
		t.Fatal("sampler survived service close")
	}
}
