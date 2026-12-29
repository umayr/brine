package core

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// needed is an engine with one service, which is as each look in turn says, and
// then stays as the last.
type needed struct {
	orchestrator.Engine
	looks []string
}

func (n *needed) IsReady(ctx context.Context, _ string, _ bool) (bool, error) {
	switch {
	case ctx.Err() != nil:
		return false, ctx.Err()
	case n.looks[0] == "unhealthy":
		return false, orchestrator.ErrConditionFailed
	case n.looks[0] == "away":
		return false, errors.New("engine away")
	}
	return n.looks[0] == "ready", nil
}

func (n *needed) InspectJob(context.Context, string) (orchestrator.JobState, error) {
	now := n.looks[0]
	if len(n.looks) > 1 {
		n.looks = n.looks[1:]
	}
	if now == "gone" {
		return orchestrator.JobState{}, orchestrator.ErrNotFound
	}
	return orchestrator.JobState{Running: now == "starting", Exited: now == "stopped", Created: now == "created"}, nil
}

func TestAJobWaitsForTheServicesItNeeds(t *testing.T) {
	poll, spare := needPoll, needSpare
	needPoll, needSpare = time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { needPoll, needSpare = poll, spare })
	ms := json.RawMessage(`{"value":1,"unit":"ms"}`)
	db := &config.Service{HealthCheck: &config.HealthCheck{Test: json.RawMessage(`["CMD","true"]`), Interval: &ms, Timeout: &ms}}
	for name, tc := range map[string]struct {
		looks     []string
		want      string // of the error, or "" for none
		condition bool   // the service's fault, not the engine's
	}{
		"ready":              {looks: []string{"ready"}},
		"starting":           {looks: []string{"starting", "starting", "starting", "ready"}},
		"being restarted":    {looks: []string{"stopped", "starting", "stopped", "ready"}},
		"stopped":            {[]string{"stopped"}, `service "db" is stopped`, true},
		"never started":      {[]string{"created"}, `service "db" is stopped`, true},
		"removed":            {[]string{"starting", "gone"}, "no container any more", true},
		"becomes unhealthy":  {[]string{"starting", "unhealthy"}, `service "db"`, true},
		"never ready":        {[]string{"starting"}, "was not ready after", true},
		"engine unreachable": {[]string{"starting", "away"}, "engine away", false},
	} {
		t.Run(name, func(t *testing.T) {
			r := &jobRun{engine: &needed{looks: tc.looks}}
			err := r.waitFor(t.Context(), "db", db, "id")
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || errors.Is(err, orchestrator.ErrConditionFailed) != tc.condition {
				t.Fatalf("got %v", err)
			}
		})
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	err := (&jobRun{engine: &needed{looks: []string{"starting"}}}).waitFor(ctx, "db", db, "id")
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, orchestrator.ErrConditionFailed) {
		t.Fatalf("a wait that was ended from outside: %v", err)
	}
}
