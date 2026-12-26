package deploys

import (
	"context"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
)

// A request that ends while another check of the stack runs gives up rather
// than wait for it.
func TestDriftWaitGivesUpWithTheRequest(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.deploy(t)
	plans := len(r.host.PlanReqs)
	slot := r.drifts.slot("web")
	slot.turn <- struct{}{}
	defer func() { <-slot.turn }()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if v := r.Drift(ctx, r.stack(t), "local", false); !v.Pending || time.Since(start) > 2*time.Second {
		t.Fatalf("waited %v: %+v", time.Since(start), v)
	}
	if len(r.host.PlanReqs) != plans {
		t.Fatal("planned while another check ran")
	}
}

// The lists ask every few seconds, and read the source once per change.
func TestUndeployedReadsAChangeOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.deploy(t)
	if r.Undeployed(r.stack(t)) {
		t.Fatal("just deployed")
	}
	testutil.OK(t, r.stacks.WriteFile("web", "compose.pkl", r.recipe(t)+"// changed\n"))
	if !r.Undeployed(r.stack(t)) {
		t.Fatal("changed")
	}
	read := r.sources.by["web"].at
	if !r.Undeployed(r.stack(t)) || !r.sources.by["web"].at.Equal(read) {
		t.Fatal("read again")
	}
}
