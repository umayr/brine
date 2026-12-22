package core_test

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/core"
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
func (f *seamFake) ProbeService(context.Context, string, *core.Service, string) error {
	f.record("probe")
	return nil
}
func (f *seamFake) PullImage(ctx context.Context, image string, w io.Writer) error {
	if f.panicIn == "pull" {
		panic("planted")
	}
	return f.deployFake.PullImage(ctx, image, w)
}
func (f *seamFake) StartService(ctx context.Context, n string, s *core.Service, stack string) (string, error) {
	if f.panicIn == "start" {
		panic("planted")
	}
	id, err := f.deployFake.StartService(ctx, n, s, stack)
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
		var panicked *core.PanicError
		if err := core.Deploy(context.Background(), deployConfig(), o); !errors.As(err, &panicked) {
			t.Fatal(where, err)
		}
	}
}

func TestDeployCancelAndTeardown(t *testing.T) {
	for _, keep := range []bool{true, false} {
		ctx, cancel := context.WithCancel(context.Background())
		f := &seamFake{deployFake: &deployFake{}, cancel: cancel}
		o := seamOptions(f)
		o.KeepOnCancel = keep
		err := core.Deploy(ctx, deployConfig(), o)
		cancel()
		var teardown *core.TeardownError
		if !errors.Is(err, context.Canceled) || keep == slices.Contains(f.calls, "remove") || keep == errors.As(err, &teardown) {
			t.Fatal(keep, err, f.calls)
		}
	}
}
