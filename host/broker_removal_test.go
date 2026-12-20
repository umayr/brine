//go:build linux || darwin

package host_test

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/umayr/dill/host"
	"github.com/umayr/dill/internal/orchestrator"
)

// brokerStack is an engine with one container of a stack, marked as a secret
// broker's when broker is set.
type brokerStack struct {
	orchestrator.Engine
	broker bool
}

func (e *brokerStack) ListStack(context.Context, string) ([]string, error) {
	return []string{"app_web"}, nil
}

func (e *brokerStack) InspectConfig(_ context.Context, name string) (*orchestrator.LiveConfig, error) {
	labels := map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": "web"}
	if e.broker {
		labels[orchestrator.SecretEnabledLabel] = "true"
	}
	return &orchestrator.LiveConfig{ID: "c1", SystemLabels: labels}, nil
}

func (e *brokerStack) ServiceStatus(context.Context, string) (*orchestrator.ContainerStatus, error) {
	return &orchestrator.ContainerStatus{State: "running"}, nil
}
func (e *brokerStack) ListStackVolumes(context.Context, string) ([]string, error) { return nil, nil }
func (e *brokerStack) LocalImageID(context.Context, string) (string, error)       { return "", nil }

// A stack whose containers a secret broker manages is refused by stop, down and
// teardown unless the request says so; the permission is part of the review's
// digest; and up, start, restart and the rest never take it.
func TestAllowBrokerRemoval(t *testing.T) {
	ctx := context.Background()
	rig := brokerRig(t)
	removal := func(action host.Action, allow bool) host.Request {
		r := host.Request{Action: action, Stack: "app", AllowBrokerRemoval: allow}
		if action == host.Teardown {
			r.Recipe = &host.Recipe{Root: rig.root, Entrypoint: "app/main.pkl"}
		}
		return r
	}
	for _, action := range []host.Action{host.Stop, host.Down, host.Teardown} {
		t.Run(string(action), func(t *testing.T) {
			if _, err := rig.h.RemovalDigest(ctx, removal(action, false), &brokerStack{broker: true}); err == nil {
				t.Fatal("a broker's stack was planned without the permission")
			}
			allowed, err := rig.h.RemovalDigest(ctx, removal(action, true), &brokerStack{broker: true})
			if err != nil {
				t.Fatal(err, detailOf(err))
			}
			// The permission changes what the review binds.
			plain, err := rig.h.RemovalDigest(ctx, removal(action, false), &brokerStack{})
			if err != nil {
				t.Fatal(err)
			}
			if plain == allowed {
				t.Error("the digest does not bind AllowBrokerRemoval")
			}
			again, err := rig.h.RemovalDigest(ctx, removal(action, true), &brokerStack{broker: true})
			if err != nil || again != allowed {
				t.Errorf("not repeatable: %v", err)
			}
		})
	}
	// A stack that is not a broker's needs nothing.
	if _, err := rig.h.RemovalDigest(ctx, removal(host.Stop, false), &brokerStack{}); err != nil {
		t.Error(err)
	}
	// Everything else refuses the field.
	for name, request := range map[string]host.Request{
		"up":      {Action: host.Up, Stack: "app", Recipe: &host.Recipe{Root: rig.root, Entrypoint: "app/main.pkl"}, AllowBrokerRemoval: true},
		"start":   {Action: host.Start, Stack: "app", Recipe: &host.Recipe{Root: rig.root, Entrypoint: "app/main.pkl"}, AllowBrokerRemoval: true},
		"restart": {Action: host.Restart, Stack: "app", Recipe: &host.Recipe{Root: rig.root, Entrypoint: "app/main.pkl"}, AllowBrokerRemoval: true},
		"job":     {Action: host.Job, Stack: "app", Recipe: &host.Recipe{Root: rig.root, Entrypoint: "app/main.pkl"}, JobName: "j", AllowBrokerRemoval: true},
		"remove":  {Action: host.Remove, Stack: "app", Recipe: &host.Recipe{Root: rig.root, Entrypoint: "app/main.pkl"}, Services: []string{"web"}, AllowBrokerRemoval: true},
	} {
		_, err := rig.h.Plan(ctx, request)
		if reason, _ := reasonDetail(t, err); reason != host.ReasonInvalidRequest {
			t.Errorf("%s: %v", name, err)
		}
	}
}

type brokerFixture struct {
	h    *host.Host
	root string
}

func brokerRig(t *testing.T) *brokerFixture {
	t.Helper()
	pkl := pklOptions(t)
	options := engineOptions(t, host.Docker, newFakeEngine(t).Socket)
	options.PklPath, options.PklCacheDir = pkl.PklPath, pkl.PklCacheDir
	h, err := host.Open(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	schema, err := os.ReadFile("../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	root := project(t, map[string]string{"dill.pkl": string(schema),
		"app/main.pkl": "amends \"../dill.pkl\"\nconfig { engine = \"docker\"; services { [\"web\"] { image = \"busybox\" } } }"})
	return &brokerFixture{h: h, root: root}
}

func detailOf(err error) string {
	var failure *host.Error
	if errors.As(err, &failure) {
		return failure.Detail
	}
	return ""
}

func reasonDetail(t *testing.T, err error) (host.Reason, string) {
	t.Helper()
	var failure *host.Error
	if !errors.As(err, &failure) {
		t.Fatalf("not a host error: %v", err)
	}
	return failure.Reason, failure.Detail
}

// A review made with AllowBrokerRemoval is declined as changed when it is
// applied without it, and the other way round, with nothing changed.
func TestAllowBrokerRemovalIsBoundByTheReview(t *testing.T) {
	ctx := context.Background()
	rig := brokerRig(t)
	for _, planned := range []bool{true, false} {
		request := func(allow bool) host.Request {
			return host.Request{Action: host.Stop, Stack: "app", AllowBrokerRemoval: allow}
		}
		plan, err := rig.h.Plan(ctx, request(planned))
		if err != nil {
			t.Fatal(err, detailOf(err))
		}
		id := "0000000000000000000000000000000" + map[bool]string{true: "1", false: "2"}[planned]
		res, err := rig.h.Apply(ctx, host.ApplyRequest{RequestID: id, Request: request(!planned), Digest: plan.Digest}, nil)
		if reason, _ := reasonDetail(t, err); reason != host.ReasonReviewChanged || res.Outcome != host.OutcomeDeclined || len(res.Resources) != 0 {
			t.Errorf("planned=%v: %v %+v", planned, err, res)
		}
	}
}
