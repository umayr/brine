package dag

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// stuckEngine cannot remove the container of one name.
type stuckEngine struct {
	*renameEngine
	stuck string
}

func (e stuckEngine) RemoveService(ctx context.Context, ref string) error {
	if b := e.find(ref); b != nil && b.name == e.stuck {
		return errors.New("device or resource busy")
	}
	return e.renameEngine.RemoveService(ctx, ref)
}

func (stuckEngine) SetRestartPolicy(context.Context, string, string, int) error { return nil }

// interruptedTakeOver is a host after a crash: the old container is set aside,
// and both the service's and one the recipe adds were made.
func interruptedTakeOver() (*renameEngine, []Previous) {
	e := newRenameEngine()
	e.boxes = []*box{
		{"old-web", orchestrator.TakenName("shop-web-1"), "web", "exited"},
		{"new-web-1", "stack_web", "web", "running"},
		{"new-worker-2", "stack_worker", "worker", "running"},
	}
	taken := &Taken{ID: "old-web", Name: "shop-web-1", Service: "web", New: "stack_web", Running: true}
	return e, []Previous{
		{Service: "web", Name: "shop-web-1", ID: "old-web", Running: true, Taken: taken},
		{Service: "web", Name: "stack_web", Made: true},
		{Service: "worker", Name: "stack_worker", Made: true},
	}
}

// A service the recipe adds would otherwise run beside the old app.
func TestRecoverTakeOverRemovesEverythingMade(t *testing.T) {
	t.Parallel()
	e, previous := interruptedTakeOver()
	if err := RecoverUpdate(context.Background(), stuckEngine{renameEngine: e}, "stack", previous, false); err != nil {
		t.Fatal(err)
	}
	if got := e.state(); got != "shop-web-1=old:running" {
		t.Fatal(got)
	}
}

func TestTakeOverStartsNothingBesideANewContainer(t *testing.T) {
	t.Parallel()
	e, previous := interruptedTakeOver()
	err := RecoverUpdate(context.Background(), stuckEngine{e, "stack_worker"}, "stack", previous, false)
	if err == nil || !strings.Contains(err.Error(), "no old container was started") {
		t.Fatal(err)
	}
	if got := e.state(); !strings.Contains(got, "shop-web-1.dill-taken-over=old:exited") {
		t.Fatal(got)
	}
	if slices.ContainsFunc(e.boxes, func(b *box) bool { return b.id == "old-web" && b.state == "running" }) {
		t.Fatal(e.state())
	}
}
