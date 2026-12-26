package dag

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

func runPlain(ctx context.Context, t *testing.T, e orchestrator.Engine, timeout time.Duration, services map[string]*config.Service, actions map[string]Action) error {
	t.Helper()
	g, err := Build(services)
	if err != nil {
		t.Fatal(err)
	}
	g.preflighted = true
	return g.Run(ctx, Options{Engine: e, Stack: "stack", Timeout: timeout, Actions: actions})
}

// db is replaced and ready, web is replaced and is not, and cron is not reached.
func TestFailedUpLeavesItsContainers(t *testing.T) {
	t.Parallel()
	services := map[string]*config.Service{"db": {}, "web": {DependsOn: []string{"db"}}, "cron": {DependsOn: []string{"web"}}}
	actions := map[string]Action{"db": ActionRecreate, "web": ActionRecreate, "cron": ActionRecreate}
	for name, want := range map[string]error{
		"failed": orchestrator.ErrConditionFailed, "timed out": context.DeadlineExceeded, "cancelled": context.Canceled,
	} {
		t.Run(name, func(t *testing.T) {
			e := newRenameEngine("cron", "db", "web")
			e.unready["web"] = true
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			timeout := 5 * time.Second
			switch name {
			case "timed out":
				timeout, e.onReady = 50*time.Millisecond, func() {}
			case "cancelled":
				e.onReady = cancel
			}
			err := runPlain(ctx, t, e, timeout, services, actions)
			if !errors.Is(err, want) || !strings.Contains(err.Error(), "the new containers were left in place: db, web") {
				t.Fatal(err)
			}
			if got := e.state(); got != "stack_cron=old:running stack_db=new:running stack_web=new:running" {
				t.Fatal(got)
			}
		})
	}
}

// The next up finds web's configuration unchanged, and still waits for it.
func TestUpAfterAFailedUpConverges(t *testing.T) {
	t.Parallel()
	services := map[string]*config.Service{"web": {}}
	noop := map[string]Action{"web": ActionNoop}
	for _, left := range []string{"running", "exited", "created"} {
		t.Run(left, func(t *testing.T) {
			e := newRenameEngine("web")
			e.unready["web"] = true
			if err := runPlain(context.Background(), t, e, 5*time.Second, services, map[string]Action{"web": ActionRecreate}); err == nil {
				t.Fatal("the first up succeeded")
			}
			e.boxes[0].state = left
			if err := runPlain(context.Background(), t, e, 5*time.Second, services, noop); !errors.Is(err, orchestrator.ErrConditionFailed) || strings.Contains(err.Error(), "left in place") {
				t.Fatal("one that is not ready counted as done:", err)
			}
			e.boxes[0].state, e.unready["web"] = left, false
			if err := runPlain(context.Background(), t, e, 5*time.Second, services, noop); err != nil {
				t.Fatal(err)
			}
			if got := e.state(); got != "stack_web=new:running" {
				t.Fatal(got)
			}
		})
	}
}

// oneShot is an engine whose containers exit: with code until one is started
// again, and with zero after that.
type oneShot struct {
	*renameEngine
	code    int
	lost    bool
	started int
}

func (e *oneShot) StartExisting(ctx context.Context, id string) error {
	if strings.Contains(id, "migrate") {
		e.started++
		e.code = 0
	}
	return e.renameEngine.StartExisting(ctx, id)
}
func (e *oneShot) WaitJob(context.Context, string) (orchestrator.JobResult, error) {
	return orchestrator.JobResult{Known: true, ExitCode: int64(e.code)}, nil
}
func (e *oneShot) InspectJob(context.Context, string) (orchestrator.JobState, error) {
	if e.lost {
		return orchestrator.JobState{}, errors.New("no answer")
	}
	return orchestrator.JobState{Exited: true, ExitCode: e.code}, nil
}

// A dependency that has to complete and failed is run again. One that
// completed is not, nor one whose exit cannot be read.
func TestUpRunsAFailedDependencyAgain(t *testing.T) {
	t.Parallel()
	services := map[string]*config.Service{"migrate": {}, "web": {DependsOn: []string{"migrate"},
		Conditions: map[string]config.DependencyCondition{"migrate": config.Completed}}}
	for name, test := range map[string]struct {
		state   string
		code    int
		lost    bool
		started int
		fails   bool
	}{
		"failed":        {state: "exited", code: 3, started: 1},
		"never started": {state: "created", started: 1},
		"completed":     {state: "exited"},
		"unknown":       {state: "exited", code: 3, lost: true, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			e := &oneShot{renameEngine: newRenameEngine("migrate"), code: test.code, lost: test.lost}
			e.boxes[0].state = test.state
			err := runPlain(context.Background(), t, e, 5*time.Second, services, map[string]Action{"migrate": ActionNoop, "web": ActionCreate})
			if (err != nil) != test.fails || e.started != test.started || (e.find("stack_web") == nil) != test.fails {
				t.Fatal(err, e.started, e.state())
			}
			if test.fails && !strings.Contains(err.Error(), "unknown state") {
				t.Fatal(err)
			}
		})
	}
}
