package core_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
)

// checkEngine is jobFake as a whole deployment uses it: services are ready at
// once, and a check can be left running by a stop that fails. A job can need a
// service only once it was started.
type checkEngine struct {
	*jobFake
	stuck bool
}

func (e checkEngine) InspectConfig(ctx context.Context, name string) (*orchestrator.LiveConfig, error) {
	service := strings.TrimPrefix(name, "stack_")
	e.jmu.Lock()
	defer e.jmu.Unlock()
	// Until its deployment is over: the next one finds nothing again.
	if !slices.Contains(e.calls, "start:"+service) || slices.Contains(e.calls, "close") {
		return nil, orchestrator.ErrNotFound
	}
	return &orchestrator.LiveConfig{ID: name, SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": "stack", "dill.service": service}}, nil
}

// InspectJob takes an ID too, as an engine does.
func (e checkEngine) InspectJob(ctx context.Context, ref string) (orchestrator.JobState, error) {
	e.jmu.Lock()
	name, _ := e.find(ref)
	e.jmu.Unlock()
	if name != "" {
		ref = name
	}
	return e.jobFake.InspectJob(ctx, ref)
}
func (e checkEngine) RemoveService(_ context.Context, id string) error {
	e.record("remove")
	return nil
}

func (checkEngine) RemoveProbes(context.Context, string) error { return nil }
func (checkEngine) ProbeService(context.Context, string, *config.Service, string, orchestrator.StartOptions) error {
	return nil
}
func (e checkEngine) StartService(ctx context.Context, name string, s *config.Service, stack string, o orchestrator.StartOptions) (string, error) {
	e.jmu.Lock()
	e.created = append(e.created, "service:"+name)
	e.jmu.Unlock()
	return e.jobFake.StartService(ctx, name, s, stack, o)
}
func (e checkEngine) StopService(ctx context.Context, id string) error {
	if e.stuck {
		return errors.New("cannot stop")
	}
	e.jmu.Lock()
	_, job := e.find(id)
	e.jmu.Unlock()
	if job.Created {
		return nil // an engine leaves one that never started as it is
	}
	return e.jobFake.StopService(ctx, id)
}

// checkedConfig has web check itself with "health", which "first" runs before,
// and then run "after".
func checkedConfig() *core.Config {
	job := func(after ...string) *config.Job {
		return &config.Job{Image: "tool", Command: []string{"true"}, DependsOn: []string{"web"}, AfterJobs: after}
	}
	return &core.Config{Name: "stack", Engine: "docker",
		Jobs: map[string]*config.Job{"first": job(), "health": job("first"), "after": job()},
		Services: map[string]*config.Service{"web": {Image: "web", PullPolicy: "missing", Hooks: &config.LifecycleHooks{
			Check: []string{"health", "first"}, AfterUp: []config.Hook{{Job: "after"}}}}},
	}
}

type told struct {
	job    string
	result core.CheckResult
}

func checkOptions(f core.DeployEngine, seen *[]told) core.DeployOptions {
	o := seamOptions(f)
	o.Checked = func(job string, result core.CheckResult, _ error) { *seen = append(*seen, told{job, result}) }
	return o
}

func TestCheckRunsBeforeAfterUp(t *testing.T) {
	f := checkEngine{jobFake: newJobFake()}
	var seen []told
	o := checkOptions(f, &seen)
	var planned *core.Plan
	o.Planned = func(p *core.Plan) { planned = p }
	if err := core.Deploy(context.Background(), checkedConfig(), o); err != nil {
		t.Fatal(err)
	}
	if want := []string{"service:web", "first", "health", "after"}; !slices.Equal(f.created, want) {
		t.Fatal(f.created)
	}
	if !slices.Equal(seen, []told{{"first", core.CheckPassed}, {"health", core.CheckPassed}}) {
		t.Fatal(seen)
	}
	var listed []string
	for _, h := range planned.Hooks {
		listed = append(listed, h.Phase+" "+h.Job)
	}
	if want := []string{"check first", "check health", "afterUp after"}; !slices.Equal(listed, want) {
		t.Fatal(listed)
	}
}

func TestCheckThatDoesNotPass(t *testing.T) {
	for _, tc := range []struct {
		name   string
		engine func() checkEngine
		result core.CheckResult
		want   string
	}{
		{"exit", func() checkEngine { f := newJobFake(); f.exits = []int{0, 22}; return checkEngine{jobFake: f} },
			core.CheckFailed, `check "health" failed: job "health" exited 22`},
		{"never starts", func() checkEngine {
			f := newJobFake()
			f.startErr = errors.New("no such program")
			return checkEngine{jobFake: f}
		}, core.CheckFailed, `check "first" failed: job "first" did not start`},
		{"result lost", func() checkEngine { f := newJobFake(); f.lost = true; return checkEngine{jobFake: f} },
			core.CheckFailed, `check "first" failed: job "first" ended with no result`},
	} {
		for _, rollback := range []bool{false, true} {
			t.Run(tc.name, func(t *testing.T) {
				f := tc.engine()
				var seen []told
				o := checkOptions(f, &seen)
				o.Rollback = rollback
				cfg := checkedConfig
				if rollback {
					cfg = rolledBack
				}
				err := core.Deploy(context.Background(), cfg(), o)
				if err == nil || !strings.Contains(err.Error(), tc.want) || slices.Contains(f.created, "after") {
					t.Fatal(err, f.created)
				}
				if last := seen[len(seen)-1]; last.result != tc.result {
					t.Fatal(seen)
				}
				// What stays is said, and with rollback nothing does.
				if left := strings.Contains(err.Error(), "left in place: web"); left == rollback {
					t.Fatal(err)
				}
				if rollback != slices.Contains(f.calls, "remove") {
					t.Fatal(f.calls)
				}
				// A check changes nothing, so the next deploy just runs it.
				f.startErr, f.lost, f.calls = nil, false, nil
				if err := core.Deploy(context.Background(), cfg(), checkOptions(f, &seen)); err != nil {
					t.Fatal("again:", err)
				}
			})
		}
	}
}

// rolledBack is checkedConfig without the job that would refuse a rollback.
func rolledBack() *core.Config {
	cfg := checkedConfig()
	cfg.Services["web"].Hooks.AfterUp = nil
	return cfg
}

// A check that runs when the deployment is over is stopped before the run
// goes on to put anything back.
func TestCheckIsStoppedWhenTheDeploymentIsOver(t *testing.T) {
	for _, how := range []string{"cancelled", "out of time"} {
		t.Run(how, func(t *testing.T) {
			f := checkEngine{jobFake: newJobFake()}
			f.hang = true
			cfg := rolledBack()
			cfg.Jobs["health"].AfterJobs = nil
			cfg.Services["web"].Hooks.Check = []string{"health"}
			var seen []told
			o := checkOptions(f, &seen)
			o.Rollback = true
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			want := context.DeadlineExceeded
			if how == "cancelled" {
				want = context.Canceled
				o.Timeout = time.Minute
				time.AfterFunc(200*time.Millisecond, cancel)
			}
			err := core.Deploy(ctx, cfg, o)
			if !errors.Is(err, want) || !strings.Contains(err.Error(), `check "health" stopped`) {
				t.Fatal(err)
			}
			if !slices.Equal(seen, []told{{"health", core.CheckStopped}}) {
				t.Fatal(seen)
			}
			stopped := slices.IndexFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "stop:a") })
			if removed := slices.Index(f.calls, "remove"); stopped < 0 || removed < stopped {
				t.Fatal(f.calls)
			}
		})
	}
}

// One that cannot be stopped is unknown, as any job's end is, and blocks the
// next deploy. The containers go back all the same: a check changes nothing.
func TestCheckWithAnUnknownEnd(t *testing.T) {
	f := checkEngine{jobFake: newJobFake(), stuck: true}
	f.hang = true
	cfg := rolledBack()
	cfg.Jobs["health"].AfterJobs = nil
	cfg.Services["web"].Hooks.Check = []string{"health"}
	var seen []told
	o := checkOptions(f, &seen)
	o.Rollback = true
	err := core.Deploy(context.Background(), cfg, o)
	if err == nil || !strings.Contains(err.Error(), `check "health": job "health" outcome unknown`) || !slices.Contains(f.calls, "remove") {
		t.Fatal(err, f.calls)
	}
	if !slices.Equal(seen, []told{{"health", core.CheckUnknown}}) {
		t.Fatal(seen)
	}
	f.created, f.calls = nil, nil
	if err := core.Deploy(context.Background(), cfg, checkOptions(f, &seen)); !errors.Is(err, core.ErrJobBlocked) || len(f.created) != 0 {
		t.Fatal(err, f.created)
	}
}

// A check moves no config hash, so adding one is no change.
func TestCheckIsNoChange(t *testing.T) {
	cfg := checkedConfig()
	with, err := config.ServiceConfigHash("stack", "web", cfg.Services["web"])
	if err != nil {
		t.Fatal(err)
	}
	cfg.Services["web"].Hooks = nil
	without, err := config.ServiceConfigHash("stack", "web", cfg.Services["web"])
	if err != nil || with != without {
		t.Fatal(with, without, err)
	}
}

// What a check needs is deployed with its service, and a check refuses neither
// a rollback nor a replacement.
func TestCheckSelectsWhatItNeedsAndAllowsRollback(t *testing.T) {
	cfg := rolledBack()
	cfg.Services["proxy"] = &config.Service{Image: "proxy", PullPolicy: "missing"}
	cfg.Jobs["first"].DependsOn = []string{"proxy"}
	f := checkEngine{jobFake: newJobFake()}
	var seen []told
	o := checkOptions(f, &seen)
	o.Services, o.Rollback = []string{"web"}, true
	var changes []plan.Change
	o.Planned = func(p *core.Plan) { changes = p.Changes }
	if err := core.Deploy(context.Background(), cfg, o); err != nil {
		t.Fatal(err)
	}
	if len(changes) != 2 || !slices.Contains(f.created, "service:proxy") {
		t.Fatal(changes, f.created)
	}
	if why := core.ReplaceRefusal(cfg, "web"); why != "" {
		t.Fatal(why)
	}
}
