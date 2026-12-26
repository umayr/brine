package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

type failingLifecycleEngine struct {
	*fakeEngine
	failure error
	users   []orchestrator.StoredUser // of every volume
	calls   []string
}

func (f *failingLifecycleEngine) StopService(_ context.Context, id string) error {
	f.calls = append(f.calls, "stop "+id)
	return f.failure
}
func (f *failingLifecycleEngine) RemoveService(_ context.Context, id string) error {
	f.calls = append(f.calls, "remove "+id)
	return f.failure
}
func (f *failingLifecycleEngine) ListStackVolumes(context.Context, string) ([]string, error) {
	return []string{"vol"}, nil
}
func (f *failingLifecycleEngine) VolumeState(_ context.Context, name string) (*orchestrator.Stored, error) {
	return &orchestrator.Stored{Name: name, Driver: "local", Users: f.users, Labels: map[string]string{"dill.managed": "true", "dill.stack": "app"}}, nil
}
func (f *failingLifecycleEngine) NetworkState(_ context.Context, name string) (*orchestrator.Stored, error) {
	return &orchestrator.Stored{ID: "net-" + name, Name: name, Labels: map[string]string{"dill.managed": "true", "dill.stack": "app"}}, nil
}
func (f *failingLifecycleEngine) DeleteVolume(_ context.Context, name string) (string, error) {
	f.calls = append(f.calls, "volume "+name)
	return "", f.failure
}
func (f *failingLifecycleEngine) DeleteNetwork(_ context.Context, id string) error {
	f.calls = append(f.calls, "network "+strings.TrimPrefix(id, "net-"))
	return f.failure
}
func (f *failingLifecycleEngine) LocalImageID(_ context.Context, id string, _ string) (string, error) {
	return id + "-id", nil
}
func (f *failingLifecycleEngine) RemoveImage(_ context.Context, id string, _ bool) error {
	f.calls = append(f.calls, "image "+id)
	return f.failure
}

// An image something else still needs is kept, which is no failure. Any other
// refusal is one, and names the image.
func TestTeardownKeepsAnImageInUse(t *testing.T) {
	for _, cause := range []error{orchestrator.ErrImageKept, errors.New("image denied")} {
		f := &teardownFailures{failingLifecycleEngine: &failingLifecycleEngine{fakeEngine: newFakeEngine()}, remove: cause}
		withTestRuntime(t, f, testConfig(), func() {
			stdout, _, err := captureCommand(t, "", func() error { return run([]string{"teardown", "--yes"}) })
			if kept := cause == orchestrator.ErrImageKept; kept && (err != nil || !strings.Contains(stdout, "image kept: "+cause.Error())) ||
				!kept && (!errors.Is(err, cause) || !strings.Contains(err.Error(), "busybox")) {
				t.Errorf("%v: %v %q", cause, err, stdout)
			}
		})
	}
}

// teardownFailures fails a read of what a teardown would take, or the removal
// of an image.
type teardownFailures struct {
	*failingLifecycleEngine
	volumes, containers, image, remove error
}

func (f *teardownFailures) ListStackVolumes(context.Context, string) ([]string, error) {
	return nil, f.volumes
}
func (f *teardownFailures) ListStack(context.Context, string) ([]string, error) {
	return nil, f.containers
}
func (f *teardownFailures) LocalImageID(_ context.Context, id string, _ string) (string, error) {
	return id + "-id", f.image
}
func (f *teardownFailures) RemoveImage(context.Context, string, bool) error { return f.remove }

// A teardown that cannot read all it would take changes nothing.
func TestTeardownRefusesWhatItCannotRead(t *testing.T) {
	denied := errors.New("denied")
	for want, f := range map[string]*teardownFailures{"list volumes": {volumes: denied}, "listing stack": {containers: denied}, "busybox": {image: denied}} {
		f.failingLifecycleEngine = &failingLifecycleEngine{fakeEngine: newFakeEngine()}
		withTestRuntime(t, f, testConfig(), func() {
			for _, args := range [][]string{{"teardown", "--yes"}, {"teardown", "--dry-run"}} {
				out, _, err := captureCommand(t, "", func() error { return run(args) })
				if exitCodeFor(err) != 1 || !errors.Is(err, denied) || !strings.Contains(err.Error(), want) || out != "" || len(f.calls) != 0 {
					t.Errorf("%v: %v, output %q, mutations %v", args, err, out, f.calls)
				}
			}
		})
	}
}

func TestTeardownVolumePromptAndDryRun(t *testing.T) {
	for _, dry := range []bool{false, true} {
		t.Run(fmt.Sprintf("dry=%t", dry), func(t *testing.T) {
			f := &failingLifecycleEngine{fakeEngine: newFakeEngine(), failure: errors.New("must not mutate")}
			withTestRuntime(t, f, testConfig(), func() {
				stdout, stderr, err := captureCommand(t, "n\n", func() error {
					return runTeardown(context.Background(), commandOptions{ConfigFile: "compose.pkl", DryRun: dry}, nil)
				})
				if err != nil {
					t.Fatal(err)
				}
				if len(f.calls) != 0 {
					t.Fatalf("unexpected mutations: %v", f.calls)
				}
				if dry && (!strings.Contains(stdout, "would retain volumes: vol") || !strings.Contains(stdout, "would remove network app")) {
					t.Fatalf("dry-run %q", stdout)
				}
				if !dry && !strings.Contains(stderr, "remove network app") {
					t.Fatalf("network prompt %q", stderr)
				}
				if !dry && (!strings.Contains(stderr, "1 named volume(s)") || !strings.Contains(stderr, "vol")) {
					t.Fatalf("prompt %q", stderr)
				}
			})
		})
	}
}

func TestOrphanFailuresAbortDeployment(t *testing.T) {
	t.Parallel()
	f := &failingLifecycleEngine{fakeEngine: newFakeEngine(), failure: errors.New("orphan failure")}
	f.statuses["app_old"] = &orchestrator.ContainerStatus{Name: "app_old", State: "exited"}
	cfg := &config.DillConfig{Name: "app", Services: map[string]*config.Service{"web": {Image: "busybox", PullPolicy: "never"}}}
	err := runUpConfig(context.Background(), commandOptions{Quiet: true, Timeout: time.Second}, cfg, nil, false, "", func(context.Context, *config.DillConfig) (orchestrator.Engine, error) { return f, nil })
	if !errors.Is(err, f.failure) || !strings.Contains(err.Error(), "app_old") {
		t.Fatalf("missing orphan failure: %v", err)
	}
	if len(f.calls) != 2 || f.calls[0] != "stop app_old" || f.calls[1] != "remove app_old" {
		t.Fatalf("calls %v", f.calls)
	}
}

// interruptedEngine ends the command at its first change, and does nothing for
// a caller that has gone away.
type interruptedEngine struct {
	*failingLifecycleEngine
	interrupt context.CancelFunc
}

func (e *interruptedEngine) StopService(ctx context.Context, id string) error {
	e.interrupt()
	return errors.Join(ctx.Err(), e.failingLifecycleEngine.StopService(ctx, id))
}
func (e *interruptedEngine) RemoveService(ctx context.Context, id string) error {
	e.interrupt()
	return errors.Join(ctx.Err(), e.failingLifecycleEngine.RemoveService(ctx, id))
}

// An interrupted command finishes the container it is at, begins no other, and
// fails for what it leaves.
func TestInterruptedCommandFinishesTheContainerItIsAt(t *testing.T) {
	opts := commandOptions{ConfigFile: "compose.pkl", Yes: true, Quiet: true}
	both := []string{"web", "worker"}
	for name, tc := range map[string]struct {
		run  func(context.Context) error
		want string
	}{
		"down":        {func(ctx context.Context) error { return runDown(ctx, opts, nil) }, "stop app_worker,remove app_worker"},
		"subset down": {func(ctx context.Context) error { return runDown(ctx, opts, both) }, "stop app_worker,remove app_worker"},
		"teardown":    {func(ctx context.Context) error { return runTeardown(ctx, opts, nil) }, "stop app_worker,remove app_worker"},
		"rm":          {func(ctx context.Context) error { return runRm(ctx, opts, nil) }, "remove app_worker"},
		"stop":        {func(ctx context.Context) error { return runStop(ctx, opts, nil) }, "stop app_worker"},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		f := &interruptedEngine{&failingLifecycleEngine{fakeEngine: newFakeEngine()}, cancel}
		cfg := testConfig()
		cfg.Services["worker"] = &config.Service{Image: "busybox", DependsOn: []string{"web"}}
		for _, service := range both {
			f.statuses["app_"+service] = &orchestrator.ContainerStatus{Name: "app_" + service, State: "exited"}
		}
		withTestRuntime(t, f, cfg, func() {
			if err := tc.run(ctx); !errors.Is(err, context.Canceled) || strings.Join(f.calls, ",") != tc.want {
				t.Errorf("%s: %v %v", name, err, f.calls)
			}
		})
	}
}

func TestLifecycleFailuresAreReturned(t *testing.T) {
	for _, name := range []string{"down", "subset-down", "stop", "rm", "teardown"} {
		t.Run(name, func(t *testing.T) {
			f := &failingLifecycleEngine{fakeEngine: newFakeEngine(), failure: errors.New("injected failure")}
			f.statuses["app_web"] = &orchestrator.ContainerStatus{Name: "app_web", State: "exited"}
			withTestRuntime(t, f, testConfig(), func() {
				opts := commandOptions{ConfigFile: "compose.pkl", Yes: true, Quiet: true}
				var err error
				switch name {
				case "down":
					err = runDown(context.Background(), opts, nil)
				case "subset-down":
					err = runDown(context.Background(), opts, []string{"web"})
				case "stop":
					err = runStop(context.Background(), opts, nil)
				case "rm":
					err = runRm(context.Background(), opts, nil)
				case "teardown":
					err = runTeardown(context.Background(), opts, nil)
				}
				if !errors.Is(err, f.failure) {
					t.Fatalf("lost error: %v", err)
				}
				if !strings.Contains(err.Error(), "app_web") {
					t.Fatalf("missing identity: %v", err)
				}
				if name == "teardown" && strings.Join(f.calls, ",") != "stop app_web" {
					t.Fatalf("went on after a container that did not stop: %v", f.calls)
				}
			})
		})
	}
}
