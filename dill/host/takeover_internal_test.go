package host

import (
	"context"
	"testing"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
	"github.com/umayr/brine/dill/internal/takeover"
)

// leftEngine creates a container, fails to start it and leaves it.
type leftEngine struct{ enginetest.Empty }

func (leftEngine) StartService(context.Context, string, *config.Service, string, orchestrator.StartOptions) (string, error) {
	return "", cerrdefs.ErrInvalidArgument.WithMessage("the port is taken")
}
func (leftEngine) InspectConfig(context.Context, string) (*orchestrator.LiveConfig, error) {
	return &orchestrator.LiveConfig{ID: "left", SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": "shop", "dill.service": "worker"}}, nil
}
func (leftEngine) ServiceStatus(context.Context, string) (*orchestrator.ContainerStatus, error) {
	return &orchestrator.ContainerStatus{State: "created"}, nil
}

// A service the take-over adds goes too, when its start failed.
func TestFailedStartOfAnAddedServiceIsRemembered(t *testing.T) {
	t.Parallel()
	it := &item{res: ResourceResult{Resource: Resource{Kind: Container, Name: "shop_worker", Service: "worker"}}}
	a := &applyRun{stack: "shop", out: &emitter{}, byService: map[string]*item{"worker": it},
		known: map[string]string{}, created: map[string]bool{},
		ev: &evaluated{made: []core.Made{{Service: "worker", Name: "shop_worker"}}}}
	if _, err := a.create(context.Background(), leftEngine{}, "worker", &config.Service{Image: "app"}, "shop", orchestrator.StartOptions{}); err == nil {
		t.Fatal("started")
	}
	if !a.created["left"] {
		t.Fatal("the container the failed start left is not remembered", a.created)
	}
}

// recoveryEngine has one old container set aside and the new one, and the
// other old one is gone.
type recoveryEngine struct{ *moveEngine }

func (recoveryEngine) InspectConfig(_ context.Context, ref string) (*orchestrator.LiveConfig, error) {
	switch ref {
	case "web-old":
		return &orchestrator.LiveConfig{ID: ref}, nil
	case "app_web":
		return &orchestrator.LiveConfig{ID: "web-new", SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": "web"}}, nil
	}
	return nil, orchestrator.ErrNotFound
}

// An old container that someone removed blocks neither choice, and none that
// was taken over is said to be removed.
func TestRecoverReviewOfATakeOver(t *testing.T) {
	t.Parallel()
	h := newMoveHost(t, "host")
	engine := recoveryEngine{h.engine}
	taken := []core.Taken{{ID: "web-old", Name: "shop-web-1", Service: "web", New: "app_web"}, {ID: "db-old", Name: "shop-db-1", Service: "db", New: "app_db"}}
	if err := takeover.Begin(h.stateDir, "engine", "app", "", taken, nil); err != nil {
		t.Fatal(err)
	}
	for choice, want := range map[RecoverChoice]Verb{RecoverPrevious: VerbRestore, RecoverCurrent: VerbKeep} {
		if choice == RecoverCurrent {
			taken[1].ID = "gone-too"
		}
		got, err := h.observeRecover(context.Background(), Request{Action: Recover, Stack: "app", Recover: choice}, engine, "engine")
		if err != nil {
			t.Fatal(choice, reasonText(err))
		}
		verbs := map[string]Verb{}
		for _, c := range got.plan.Changes {
			verbs[c.Resource.Name] = c.Verb
		}
		if verbs[orchestrator.TakenName("shop-web-1")] != want || verbs["shop-db-1"] != VerbKeep {
			t.Fatal(choice, verbs)
		}
		for _, p := range got.found {
			if p.ID == "db-old" {
				t.Fatal(choice, "the removed container is still acted on")
			}
		}
	}
}
