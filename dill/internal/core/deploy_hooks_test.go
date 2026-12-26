package core_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/log"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

type seamFake struct {
	*deployFake
	panicIn string
	cancel  context.CancelFunc // called when the container starts
}

func (f *seamFake) RemoveProbes(context.Context, string) error {
	f.record("remove-probes")
	return nil
}
func (f *seamFake) ProbeService(context.Context, string, *config.Service, string, orchestrator.StartOptions) error {
	f.record("probe")
	return nil
}
func (f *seamFake) PullImage(ctx context.Context, image string, o orchestrator.PullOptions, w io.Writer) error {
	if f.panicIn == "pull" {
		panic("planted")
	}
	return f.deployFake.PullImage(ctx, image, o, w)
}
func (f *seamFake) StartService(ctx context.Context, n string, s *config.Service, stack string, o orchestrator.StartOptions) (string, error) {
	if f.panicIn == "start" {
		panic("planted")
	}
	id, err := f.deployFake.StartService(ctx, n, s, stack, o)
	if f.cancel != nil {
		f.cancel()
	}
	return id, err
}
func (f *seamFake) IsReady(ctx context.Context, _ string, _ bool) (bool, error) {
	return f.cancel == nil, ctx.Err()
}
func (f *seamFake) StopService(context.Context, string) error { f.record("stop"); return nil }
func (f *seamFake) RemoveService(context.Context, string) error {
	f.record("remove")
	return errors.New("cannot remove")
}

func seamOptions(f core.DeployEngine) core.DeployOptions {
	return core.DeployOptions{Stack: "stack", Timeout: time.Second, Open: func(context.Context, *core.Config) (core.DeployEngine, error) { return f, nil }}
}

func TestDeployGateAndBeforeChange(t *testing.T) {
	refused := errors.New("refused")
	for _, refuse := range []string{"", "gate", "change"} {
		f := &seamFake{deployFake: &deployFake{}}
		o := seamOptions(f)
		var seen []string
		o.Gate = func(_ context.Context, p *core.Plan) error {
			f.record("gate")
			for _, c := range p.Changes {
				seen = append(seen, c.Service)
			}
			if refuse == "gate" {
				return refused
			}
			return nil
		}
		o.BeforeChange = func(context.Context) error {
			f.record("before-change")
			if refuse == "change" {
				return refused
			}
			return nil
		}
		err := core.Deploy(context.Background(), deployConfig(), o)
		if (refuse == "") != (err == nil) || refuse != "" && !errors.Is(err, refused) {
			t.Fatal(refuse, err)
		}
		if !slices.Equal(seen, []string{"web"}) {
			t.Fatal(refuse, seen)
		}
		changes := slices.DeleteFunc(slices.Clone(f.calls), func(c string) bool {
			return !slices.Contains([]string{"gate", "pull:web", "before-change", "remove-probes", "probe", "network", "start:web"}, c)
		})
		want := map[string][]string{
			"":       {"gate", "pull:web", "before-change", "remove-probes", "probe", "network", "start:web"},
			"gate":   {"gate"},
			"change": {"gate", "pull:web", "before-change"},
		}[refuse]
		if !slices.Equal(changes, want) {
			t.Fatal(refuse, changes)
		}
	}
}

func TestDeployRecoversPanics(t *testing.T) {
	for _, where := range []string{"pull", "start"} {
		o := seamOptions(&seamFake{deployFake: &deployFake{}, panicIn: where})
		o.RecoverPanics = true
		var logs bytes.Buffer
		logger.SetOutput(&logs)
		t.Cleanup(func() { logger.SetOutput(os.Stderr) })
		var panicked *dag.PanicError
		if err := core.Deploy(context.Background(), deployConfig(), o); !errors.As(err, &panicked) {
			t.Fatal(where, err)
		}
		if got := logs.String(); !strings.Contains(got, "service=web") || !strings.Contains(got, "deploy_hooks_test.go:") || strings.Contains(got, "planted") {
			t.Fatal(where, "log:", got)
		}
	}
}

func TestDeployCancelLeavesContainers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := &seamFake{deployFake: &deployFake{}, cancel: cancel}
	err := core.Deploy(ctx, deployConfig(), seamOptions(f))
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "left in place: web") ||
		slices.Contains(f.calls, "remove") || slices.Contains(f.calls, "stop") {
		t.Fatal(err, f.calls)
	}
}

// notReady is an engine whose services never get ready.
type notReady struct{ *jobFake }

func (notReady) RemoveProbes(context.Context, string) error { return nil }
func (notReady) ProbeService(context.Context, string, *config.Service, string, orchestrator.StartOptions) error {
	return nil
}
func (notReady) IsReady(context.Context, string, bool) (bool, error) {
	return false, errors.New("unhealthy")
}

// The next up keeps web, so it does not run web's jobs: the failure names them.
func TestFailedDeployNamesTheJobsItDidNotRun(t *testing.T) {
	f := notReady{newJobFake()}
	cfg := jobConfig(config.Job{})
	hooks := cfg.Services["web"].Hooks
	hooks.AfterUp, hooks.BeforeUp = hooks.BeforeUp, nil
	err := core.Deploy(context.Background(), cfg, seamOptions(f))
	if err == nil || !strings.Contains(err.Error(), "left in place: web") || !strings.Contains(err.Error(), "afterUp jobs not run: init") || len(f.created) != 0 {
		t.Fatal(err, f.created)
	}
}
