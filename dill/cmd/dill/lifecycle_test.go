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
	return &orchestrator.Stored{Name: name, Driver: "local", Labels: map[string]string{"dill.managed": "true", "dill.stack": "app"}}, nil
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

type distinctLifecycleFailures struct {
	*failingLifecycleEngine
	stopErr, removeErr, imageErr error
}

func (f *distinctLifecycleFailures) StopService(_ context.Context, id string) error {
	f.calls = append(f.calls, "stop "+id)
	return f.stopErr
}
func (f *distinctLifecycleFailures) RemoveService(_ context.Context, id string) error {
	f.calls = append(f.calls, "remove "+id)
	return f.removeErr
}
func (f *distinctLifecycleFailures) RemoveImage(_ context.Context, id string, _ bool) error {
	f.calls = append(f.calls, "image "+id)
	return f.imageErr
}

func TestTeardownAggregatesDistinctFailuresAndContinues(t *testing.T) {
	f := &distinctLifecycleFailures{
		failingLifecycleEngine: &failingLifecycleEngine{fakeEngine: newFakeEngine()},
		stopErr:                errors.New("stop denied"), removeErr: errors.New("remove denied"),
		imageErr: errors.New("image denied"),
	}
	f.statuses["app_web"] = &orchestrator.ContainerStatus{Name: "app_web", State: "exited"}
	withTestRuntime(t, f, testConfig(), func() {
		err := runTeardown(context.Background(), commandOptions{ConfigFile: "compose.pkl", Yes: true, Quiet: true}, nil)
		for _, cause := range []error{f.stopErr, f.removeErr, f.imageErr} {
			if !errors.Is(err, cause) {
				t.Errorf("missing %v: %v", cause, err)
			}
		}
		for _, identity := range []string{"app_web", "busybox-id"} {
			if err == nil || !strings.Contains(err.Error(), identity) {
				t.Errorf("missing identity %q: %v", identity, err)
			}
		}
	})
}

// An image something else still needs is kept, which is no failure.
func TestTeardownKeepsAnImageInUse(t *testing.T) {
	f := &distinctLifecycleFailures{failingLifecycleEngine: &failingLifecycleEngine{fakeEngine: newFakeEngine()},
		imageErr: fmt.Errorf("%w: a container uses it", orchestrator.ErrImageKept)}
	withTestRuntime(t, f, testConfig(), func() {
		stdout, _, err := captureCommand(t, "", func() error { return run([]string{"teardown", "--yes"}) })
		if err != nil || !strings.Contains(stdout, "a container uses it") {
			t.Fatalf("%v %q", err, stdout)
		}
	})
}

type teardownInventoryFailureEngine struct {
	*failingLifecycleEngine
	volumeListErr, containerListErr error
}

func (f *teardownInventoryFailureEngine) ListStackVolumes(context.Context, string) ([]string, error) {
	return nil, f.volumeListErr
}

func (f *teardownInventoryFailureEngine) ListStack(context.Context, string) ([]string, error) {
	return nil, f.containerListErr
}

func TestTeardownReportsBothInventoryFailures(t *testing.T) {
	f := &teardownInventoryFailureEngine{
		failingLifecycleEngine: &failingLifecycleEngine{fakeEngine: newFakeEngine()},
		volumeListErr:          errors.New("volume inventory denied"),
		containerListErr:       errors.New("container inventory unavailable"),
	}
	withTestRuntime(t, f, testConfig(), func() {
		for _, args := range [][]string{{"teardown", "--yes"}, {"teardown", "--dry-run"}} {
			out, _, err := captureCommand(t, "", func() error { return run(args) })
			if exitCodeFor(err) != 1 || !errors.Is(err, f.volumeListErr) || !errors.Is(err, f.containerListErr) {
				t.Errorf("%v: expected both inventory failures and exit 1, got %v", args, err)
			}
			if err == nil || !strings.Contains(err.Error(), `list volumes for stack "app"`) || !strings.Contains(err.Error(), `listing stack "app" containers`) {
				t.Errorf("%v: missing inventory scope: %v", args, err)
			}
			if out != "" || len(f.calls) != 0 {
				t.Errorf("%v: unexpected output %q or mutations %v", args, out, f.calls)
			}
		}
	})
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
				if name == "teardown" {
					if strings.Contains(strings.Join(f.calls, ","), "volume") {
						t.Fatalf("a volume was touched without --delete-volumes: %v", f.calls)
					}
					if !strings.Contains(err.Error(), "busybox") {
						t.Errorf("missing busybox: %v", err)
					}
				}
			})
		})
	}
}

type failedImageInspectEngine struct {
	*failingLifecycleEngine
	inspectErr error
}

func (f *failedImageInspectEngine) LocalImageID(_ context.Context, image string, _ string) (string, error) {
	f.calls = append(f.calls, "inspect image "+image)
	return "", f.inspectErr
}

func TestTeardownReportsImageInspectFailureAndContinues(t *testing.T) {
	f := &failedImageInspectEngine{
		failingLifecycleEngine: &failingLifecycleEngine{fakeEngine: newFakeEngine()},
		inspectErr:             errors.New("empty image ID; image may be retained"),
	}
	f.statuses["app_web"] = &orchestrator.ContainerStatus{Name: "app_web", State: "exited"}
	withTestRuntime(t, f, testConfig(), func() {
		err := runTeardown(context.Background(), commandOptions{ConfigFile: "compose.pkl", Yes: true, Quiet: true}, nil)
		if !errors.Is(err, f.inspectErr) || !strings.Contains(err.Error(), "busybox") {
			t.Fatalf("missing image inspect failure: %v", err)
		}
		calls := strings.Join(f.calls, ",")
		for _, want := range []string{"remove app_web", "network app", "inspect image busybox"} {
			if !strings.Contains(calls, want) {
				t.Errorf("missing %q in %s", want, calls)
			}
		}
		for _, call := range f.calls {
			if strings.HasPrefix(call, "image ") {
				t.Errorf("removed image without an ID: %s", calls)
			}
		}
	})
}
