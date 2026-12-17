package dag

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/umayr/dill/internal/orchestrator"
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
