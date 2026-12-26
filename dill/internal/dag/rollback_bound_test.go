package dag

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/umayr/brine/dill/internal/config"
)

func duration(value, unit string) *json.RawMessage {
	raw := json.RawMessage(`{"value":` + value + `,"unit":"` + unit + `"}`)
	return &raw
}

func TestRollbackBound(t *testing.T) {
	for _, tc := range []struct{ need, limit, want time.Duration }{
		{time.Second, time.Hour, 2 * time.Minute},
		{5 * time.Minute, time.Hour, 5 * time.Minute},
		{time.Hour, 10 * time.Minute, 10 * time.Minute},
		{time.Hour, time.Second, 2 * time.Minute},
	} {
		if got := rollbackBound(restoreTimeout, tc.need, tc.limit); got != tc.want {
			t.Errorf("need %s within %s: %s, want %s", tc.need, tc.limit, got, tc.want)
		}
	}
}

func TestHealthWait(t *testing.T) {
	test := json.RawMessage(`["CMD","true"]`)
	retries := 5
	for name, tc := range map[string]struct {
		check *config.HealthCheck
		want  time.Duration
	}{
		"none":     {nil, 0},
		"disabled": {&config.HealthCheck{Test: json.RawMessage(`["NONE"]`)}, 0},
		"defaults": {&config.HealthCheck{Test: test}, 3 * time.Minute},
		"declared": {&config.HealthCheck{Test: test, Retries: &retries, Interval: duration("20", "s"),
			Timeout: duration("10", "s"), StartPeriod: duration("2", "min")}, 2*time.Minute + 150*time.Second},
	} {
		if got := healthWait(&config.Service{HealthCheck: tc.check}); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
}

// slowEngine takes its time to start some previous containers again.
type slowEngine struct {
	*renameEngine
	takes map[string]time.Duration // by container ID
}

func (e slowEngine) StartExisting(ctx context.Context, ref string) error {
	select {
	case <-time.After(e.takes[ref]):
	case <-ctx.Done():
		return ctx.Err()
	}
	return e.renameEngine.StartExisting(ctx, ref)
}

func slowRollback(t *testing.T, e slowEngine, services map[string]*config.Service) error {
	t.Helper()
	actions := map[string]Action{}
	for name, s := range services {
		s.PullPolicy, actions[name] = "never", ActionRecreate
	}
	g, err := Build(services)
	if err != nil {
		t.Fatal(err)
	}
	g.preflighted = true
	return g.Run(context.Background(), Options{Engine: e, Stack: "stack", Timeout: 20 * time.Minute, Actions: actions, Rollback: true})
}

// What the recipe says a service needs is what its rollback gets.
func TestRollbackTakesWhatTheRecipeNeeds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		engine := newRenameEngine("web")
		engine.unready["web"] = true
		slow := slowEngine{engine, map[string]time.Duration{"old-web": 4 * time.Minute}}
		grace := config.GracePeriod(300)
		err := slowRollback(t, slow, map[string]*config.Service{"web": {StopGracePeriod: &grace}})
		var back *RolledBackError
		if !errors.As(err, &back) {
			t.Fatal(err)
		}
	})
}

// A rollback that runs out of time says what is back and what is not.
func TestRollbackOutOfTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		engine := newRenameEngine("db", "web")
		engine.unready["web"] = true
		slow := slowEngine{engine, map[string]time.Duration{"old-web": time.Hour}}
		start := time.Now()
		err := slowRollback(t, slow, map[string]*config.Service{"db": {}, "web": {DependsOn: []string{"db"}}})
		var incomplete *RollbackError
		if !errors.As(err, &incomplete) || !slices.Equal(incomplete.Restored, []string{"db"}) || !slices.Equal(incomplete.Missing, []string{"web"}) {
			t.Fatal(err)
		}
		for _, want := range []string{"back: db; not confirmed back: web", "ran out of its 2m0s"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%q does not say %q", err, want)
			}
		}
		if took := time.Since(start); took != restoreTimeout {
			t.Fatal("took", took)
		}
	})
}
