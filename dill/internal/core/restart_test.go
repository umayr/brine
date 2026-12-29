package core

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// manyEngine has a container for every service of stack "app", named and
// identified alike.
type manyEngine struct {
	*saveEngine
	up     map[string]bool
	broken string // the container that cannot be started
	dies   string // the container that starts and does not stay up
}

func (e *manyEngine) InspectConfig(_ context.Context, name string) (*orchestrator.LiveConfig, error) {
	return &orchestrator.LiveConfig{ID: name, SystemLabels: map[string]string{
		"dill.managed": "true", "dill.stack": "app", "dill.service": strings.TrimPrefix(name, "app_")}}, nil
}
func (e *manyEngine) ServiceStatus(_ context.Context, id string) (*orchestrator.ContainerStatus, error) {
	state := "exited"
	if e.up[id] {
		state = "running"
	}
	return &orchestrator.ContainerStatus{State: state}, nil
}
func (e *manyEngine) StartExisting(_ context.Context, id string) error {
	if id == e.broken {
		return errors.New("no")
	}
	e.up[id] = id != e.dies
	return nil
}

type reports struct {
	saveRecords
	said []string
}

func (r *reports) Restarted(service string, back bool, down []string) {
	what := service + " down " + strings.Join(down, " ")
	if back {
		what = service + " back"
	}
	r.said = append(r.said, what)
}

// What is reported is what the engine confirmed: the old container running
// again, and with a restore everything that was stopped with it.
func TestRestartReports(t *testing.T) {
	for name, test := range map[string]struct {
		running        []string // at the end of the deployment
		halted         bool     // the engine said it stopped the service
		broken, dies   string
		kept, restores bool
		want           []string
	}{
		"back":                        {halted: true, want: []string{"db back"}},
		"it cannot be started":        {halted: true, broken: "app_db"},
		"it does not stay up":         {halted: true, dies: "app_db"},
		"kept down":                   {halted: true, kept: true},
		"the stop failed, still up":   {running: []string{"app_db"}},
		"the stop's answer was lost":  {want: []string{"db back"}},
		"never found running again":   {running: []string{"app_db"}, halted: true, want: []string{"db back"}},
		"restore with its dependents": {halted: true, restores: true, want: []string{"db back"}},
		"a dependent cannot start":    {halted: true, restores: true, broken: "app_web", want: []string{"db down web"}},
		"a dependent does not stay":   {halted: true, restores: true, dies: "app_web", want: []string{"db down web"}},
		"restore kept down":           {halted: true, restores: true, kept: true},
	} {
		engine := &manyEngine{saveEngine: &saveEngine{}, up: map[string]bool{}, broken: test.broken, dies: test.dies}
		for _, id := range test.running {
			engine.up[id] = true
		}
		records := &reports{}
		need := &snapshotNeed{service: "db", spec: &config.Snapshot{}, container: "app_db", containerID: "app_db"}
		run := &snapshotRun{engine: engine, stack: "app", recorder: records, needs: map[string]*snapshotNeed{"db": need}}
		run.stopLater(need)
		if test.halted {
			run.halted = map[string]bool{"db": true}
		}
		if test.restores {
			web := &snapshotNeed{service: "web", spec: &config.Snapshot{}, container: "app_web", containerID: "app_web"}
			run.needs, run.restoring = nil, map[string]*restoreNeed{"db": {snapshotNeed: *need, halting: []string{"web"}}}
			run.stopLater(web)
		}
		if test.kept {
			if test.restores {
				run.keepDown(&restoreNeed{snapshotNeed: *need, dependents: []*snapshotNeed{{service: "web"}}})
			} else {
				run.keepStopped("db")
			}
		}
		var err error
		synctest.Test(t, func(*testing.T) { err = run.restart(context.Background()) })
		if (err != nil) != (test.broken != "") {
			t.Error(name, err)
		}
		if !slices.Equal(records.said, test.want) {
			t.Errorf("%s: said %q, want %q", name, records.said, test.want)
		}
	}
}
