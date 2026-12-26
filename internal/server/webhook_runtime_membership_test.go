package server

import (
	"context"
	"testing"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

func TestUnavailableMembershipInvalidatesHealth(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, st, _, _ := dispatcherServer(t)
	runtime := &observationEngine{state: "running", health: "healthy"}
	s.Agent = agent.NewLocalAgent(runtime, s.Agent.Dill())
	ep, _, e := s.webhooks.SaveEndpoint(ctx, webhooks.Endpoint{Name: "health", URL: "https://hooks.example.test/health", Enabled: true, Events: []string{"stack.health_changed"}})
	if e != nil {
		t.Fatal(e)
	}
	if e = s.sampleLocalRuntime(ctx); e != nil {
		t.Fatal(e)
	}
	testutil.Unlisted(t, st)
	if e = s.sampleLocalRuntime(ctx); e == nil {
		t.Fatal("failed membership lookup treated as empty")
	}
	if e = s.webhooks.ReconcileMetadata(ctx); e != nil {
		t.Fatal(e)
	}
	ds, _ := s.webhooks.Deliveries(ctx, ep.ID)
	if len(ds) != 1 || ds[0].Event.Observation.Current.Availability != "unavailable" {
		t.Fatal("unknown membership became local health", ds)
	}
}
