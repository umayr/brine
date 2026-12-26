package dag

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

type ownerEngine struct {
	enginetest.Empty
	status func() orchestrator.ContainerStatus
}

func (e ownerEngine) ServiceStatus(context.Context, string) (*orchestrator.ContainerStatus, error) {
	s := e.status()
	return &s, nil
}

func TestWaitOwner(t *testing.T) {
	t.Parallel()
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
	enginetest.Empty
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
	t.Parallel()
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
	if err := graph.Run(context.Background(), Options{Engine: runEngine{asked: &asked}, Stack: "stack", Timeout: time.Minute, Actions: actions}); err != nil {
		t.Fatal(err)
	}
	if asked != 0 || time.Since(started) >= ownerSettle {
		t.Fatal("waited for the owner", asked, time.Since(started))
	}
}
