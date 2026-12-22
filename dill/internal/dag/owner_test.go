package dag

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

type ownerEngine struct {
	orchestrator.Engine
	status func() orchestrator.ContainerStatus
}

func (e ownerEngine) ServiceStatus(context.Context, string) (*orchestrator.ContainerStatus, error) {
	s := e.status()
	return &s, nil
}

func TestWaitOwner(t *testing.T) {
	always := func(s orchestrator.ContainerStatus) ownerEngine {
		return ownerEngine{status: func() orchestrator.ContainerStatus { return s }}
	}
	starts := 0
	loop := ownerEngine{status: func() orchestrator.ContainerStatus {
		starts++ // running whenever asked, but never the same start
		return orchestrator.ContainerStatus{State: "running", StartedAt: strings.Repeat("x", starts)}
	}}
	for name, tc := range map[string]struct {
		engine ownerEngine
		policy string
		want   string
	}{
		"running":           {always(orchestrator.ContainerStatus{State: "running"}), "no", ""},
		"stays up":          {always(orchestrator.ContainerStatus{State: "running"}), "always", ""},
		"exited":            {always(orchestrator.ContainerStatus{State: "exited"}), "always", "is not running"},
		"restarting":        {always(orchestrator.ContainerStatus{State: "restarting"}), "always", "did not stay running"},
		"restarted quickly": {loop, "always", "did not stay running"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), ownerSettle+time.Second)
			defer cancel()
			err := waitOwner(ctx, tc.engine, "id", "vpn", tc.policy)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "vpn")) {
				t.Fatal(err)
			}
		})
	}
}

// runEngine has a vpn and a web on its network, both already there.
type runEngine struct {
	orchestrator.Engine
	asked *int
}

func (runEngine) InspectConfig(_ context.Context, name string) (*orchestrator.LiveConfig, error) {
	service := strings.TrimPrefix(name, "stack_")
	service = strings.TrimPrefix(service, "id-")
	live := &orchestrator.LiveConfig{ID: "id-" + service, SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": "stack", "dill.service": service}}
	if service == "web" {
		live.NetworkMode = "container:id-vpn"
	}
	return live, nil
}
func (e runEngine) ServiceStatus(context.Context, string) (*orchestrator.ContainerStatus, error) {
	*e.asked++
	return &orchestrator.ContainerStatus{State: "running"}, nil
}
func (runEngine) EnsureNetwork(context.Context, string) error         { return nil }
func (runEngine) RemoveProbes(context.Context, string) error          { return nil }
func (runEngine) StartExisting(context.Context, string) error         { return nil }
func (runEngine) IsReady(context.Context, string, bool) (bool, error) { return true, nil }

// An up that replaces nothing on an owner's network does not wait for it.
func TestUnchangedConsumerDoesNotWaitForItsOwner(t *testing.T) {
	graph, err := Build(map[string]*config.Service{
		"vpn": {Restart: "always"},
		"web": {NetworkOwner: "vpn", DependsOn: []string{"vpn"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	started := time.Now()
	actions := map[string]Action{"vpn": ActionNoop, "web": ActionNoop}
	if err := graph.Run(context.Background(), runEngine{asked: &asked}, "stack", time.Minute, actions, nil, func(string) PullSink { return nil }); err != nil {
		t.Fatal(err)
	}
	if asked != 0 || time.Since(started) >= ownerSettle {
		t.Fatal("waited for the owner", asked, time.Since(started))
	}
}

// ownerDown lists an owner before its consumer and, as rootless Podman does,
// refuses to remove it while the consumer is there.
type ownerDown struct {
	runEngine
	removed *[]string
}

func (ownerDown) ListStack(context.Context, string) ([]string, error) {
	return []string{"stack_vpn", "stack_web"}, nil
}
func (ownerDown) StopService(context.Context, string) error { return nil }
func (e ownerDown) RemoveService(_ context.Context, id string) error {
	if id == "id-vpn" && !slices.Contains(*e.removed, "id-web") {
		return errors.New("has dependent containers which must be removed before it")
	}
	*e.removed = append(*e.removed, id)
	return nil
}
func (ownerDown) RemoveNetwork(context.Context, string) error { return nil }

func TestDownWithoutARecipeRemovesNetworkConsumersFirst(t *testing.T) {
	var removed []string
	if err := Down(context.Background(), ownerDown{removed: &removed}, "stack", nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(removed, []string{"id-web", "id-vpn"}) {
		t.Fatal(removed)
	}
}
