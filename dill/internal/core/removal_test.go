package core_test

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

// plainSteps makes the changes of a removal and records nothing.
type plainSteps struct{}

func (plainSteps) Container(ctx context.Context, c orchestrator.LeavingContainer) error {
	return c.Take(ctx)
}
func (plainSteps) Change(ctx context.Context, _, _ string, do func(context.Context) (string, error)) error {
	_, err := do(ctx)
	return err
}
func (plainSteps) Hold(string, string, error) {}

func remove(ctx context.Context, engine orchestrator.Engine, request core.RemovalRequest) error {
	r, err := core.ReviewRemoval(ctx, engine, request)
	if err != nil {
		return err
	}
	return r.Run(ctx, engine, engine, plainSteps{})
}

func down(ctx context.Context, engine orchestrator.Engine, cfg *core.Config) error {
	return remove(ctx, engine, core.RemovalRequest{Action: core.RemovalDown, Stack: "stack", Config: cfg})
}

// downFake has the containers a and b, or names.
type downFake struct {
	enginetest.Empty
	names   []string
	network map[string]string // name to network mode
	calls   []string
	foreign string // the container that is another stack's
	fail    error
	cancel  context.CancelFunc
}

func (f *downFake) ListStack(context.Context, string) ([]string, error) {
	f.calls = append(f.calls, "list")
	if f.names != nil {
		return f.names, nil
	}
	return []string{"a", "b"}, nil
}
func (f *downFake) InspectConfig(ctx context.Context, name string) (*core.LiveConfig, error) {
	f.calls = append(f.calls, "inspect:"+name)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stack := "stack"
	if name == f.foreign {
		stack = "other"
	}
	return &core.LiveConfig{ID: name + "-id", NetworkMode: f.network[name], SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": stack, "dill.service": name}}, nil
}
func (f *downFake) StopService(_ context.Context, id string) error {
	f.calls = append(f.calls, "stop:"+id)
	if f.cancel != nil {
		f.cancel()
	}
	return f.fail
}
func (f *downFake) RemoveService(_ context.Context, id string) error {
	f.calls = append(f.calls, "remove:"+id)
	return f.fail
}

// A container that is not the stack's own stops a down before it changes
// anything; one that fails leaves the others to go; and one the engine did not
// answer for leaves them all.
func TestDownRefusesAsAWholeAndReportsPartial(t *testing.T) {
	f := &downFake{foreign: "a"}
	if err := down(context.Background(), f, nil); !errors.Is(err, orchestrator.ErrOwnershipConflict) || !slices.Equal(f.calls, []string{"list", "inspect:a"}) {
		t.Fatal(err, f.calls)
	}
	tried := []string{"list", "inspect:a", "inspect:b", "inspect:a", "stop:a-id"}
	for failure, more := range map[error][]string{errors.New("failed"): {"inspect:b", "stop:b-id"}, context.DeadlineExceeded: nil} {
		f = &downFake{fail: failure}
		if err := down(context.Background(), f, nil); !errors.Is(err, failure) || !slices.Equal(f.calls, append(slices.Clone(tried), more...)) {
			t.Fatal(err, f.calls)
		}
	}
}

func TestConfiguredDownUsesDependentFirstOrder(t *testing.T) {
	cfg := &core.Config{Services: map[string]*core.Service{
		// The live names still belong to these services after a config rename.
		"a": {ContainerName: "new-a"}, "b": {ContainerName: "new-b", DependsOn: []string{"a"}},
	}}
	for _, failure := range []error{nil, errors.New("busy")} {
		f := &downFake{fail: failure}
		if err := down(context.Background(), f, cfg); !errors.Is(err, failure) {
			t.Fatalf("failure=%v err=%v", failure, err)
		}
		removedB := slices.Index(f.calls, "remove:b-id")
		stoppedA := slices.Index(f.calls, "stop:a-id")
		if failure == nil && (removedB < 0 || stoppedA <= removedB) || failure != nil && (removedB >= 0 || stoppedA >= 0) {
			t.Fatalf("failure=%v calls=%v", failure, f.calls)
		}
	}
}

// With a recipe its order stands: x depends on app, which uses vpn's network.
// A stack found by its labels has only the engine's word for who shares whose
// network, and an engine can refuse to remove an owner before its consumer.
func TestRemovalOrder(t *testing.T) {
	cfg := &core.Config{Services: map[string]*core.Service{
		"vpn": {}, "app": {NetworkOwner: "vpn", DependsOn: []string{"vpn"}}, "x": {DependsOn: []string{"app"}},
	}}
	for _, tc := range []struct {
		cfg  *core.Config
		want []string
	}{{cfg, []string{"x", "app", "vpn"}}, {nil, []string{"app", "vpn", "x"}}} {
		f := &downFake{names: []string{"vpn", "app", "x"}, network: map[string]string{"app": "container:vpn-id"}}
		r, err := core.ReviewRemoval(context.Background(), f, core.RemovalRequest{Action: core.RemovalDown, Stack: "stack", Config: tc.cfg})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, c := range r.Intent.Resources {
			got = append(got, c.Service)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%v, want %v", got, tc.want)
		}
	}
}

// restarted has containers that had ended when they were reviewed and run since.
type restarted struct {
	downFake
	reads map[string]int
}

func (f *restarted) ServiceStatus(_ context.Context, name string) (*orchestrator.ContainerStatus, error) {
	name = strings.TrimSuffix(name, "-id")
	f.reads[name]++
	if name == "b" && f.reads[name] > 1 {
		return &orchestrator.ContainerStatus{State: "running"}, nil
	}
	return &orchestrator.ContainerStatus{State: "exited"}, nil
}

// Podman's adapter stops a running container to remove it, so rm must not ask
// for one that was started since the review, nor take what that one depends on.
func TestRmLeavesWhatWasStartedSinceTheReview(t *testing.T) {
	for _, tc := range []struct {
		needs   []string
		removed bool
	}{{nil, true}, {[]string{"a"}, false}} {
		f := &restarted{reads: map[string]int{}}
		cfg := &core.Config{Services: map[string]*core.Service{"a": {}, "b": {DependsOn: tc.needs}}}
		err := remove(context.Background(), f, core.RemovalRequest{Action: core.RemovalStopped, Stack: "stack", Config: cfg})
		if (err == nil) != tc.removed || slices.Contains(f.calls, "remove:a-id") != tc.removed || slices.Contains(f.calls, "remove:b-id") {
			t.Error(tc.needs, err, f.calls)
		}
	}
}

func TestDownCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := &downFake{cancel: cancel}
	if err := down(ctx, f, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if slices.Contains(f.calls, "remove:a-id") || slices.Contains(f.calls, "stop:b-id") {
		t.Fatalf("mutation after cancellation: %v", f.calls)
	}
}

// ownedFake has a network, a volume, a tag Dill made and the recipe's image.
type ownedFake struct {
	downFake
	failing string // the change that is refused
}

func (f *ownedFake) change(what string) error {
	f.calls = append(f.calls, what)
	if what == f.failing {
		return errors.New("refused")
	}
	return nil
}
func (f *ownedFake) state(name string) *orchestrator.Stored {
	return &orchestrator.Stored{ID: name, Name: name, Driver: "local", Labels: map[string]string{"dill.managed": "true", "dill.stack": "stack"}}
}
func (f *ownedFake) NetworkState(_ context.Context, name string) (*orchestrator.Stored, error) {
	return f.state(name), nil
}
func (f *ownedFake) VolumeState(_ context.Context, name string) (*orchestrator.Stored, error) {
	return f.state(name), nil
}
func (f *ownedFake) ListStackVolumes(context.Context, string) ([]string, error) {
	return []string{"data"}, nil
}
func (f *ownedFake) TaggedImages(context.Context) ([]orchestrator.TaggedImage, error) {
	return []orchestrator.TaggedImage{{Ref: orchestrator.KeptRepository("stack", "a") + ":" + orchestrator.KeptTag(time.UnixMilli(1), strings.Repeat("2", 64)), ID: "old"}}, nil
}
func (f *ownedFake) LocalImageID(context.Context, string, string) (string, error) {
	return "image", nil
}
func (f *ownedFake) DeleteNetwork(context.Context, string) error { return f.change("network") }
func (f *ownedFake) DeleteVolume(context.Context, string) (string, error) {
	return map[bool]string{true: "in use"}[f.change("volume") != nil], nil
}
func (f *ownedFake) StopService(context.Context, string) error   { return f.change("container") }
func (f *ownedFake) RemoveService(context.Context, string) error { return nil }
func (f *ownedFake) RemoveImage(_ context.Context, ref string, _ bool) error {
	return f.change(map[bool]string{true: "image", false: "tag"}[ref == "image"])
}

// A teardown goes from containers to networks, volumes and images, and no
// further than the first of them that is left. A volume goes only when asked.
func TestTeardownStopsAtWhatIsLeft(t *testing.T) {
	all := []string{"container", "network", "volume", "tag", "image"}
	for failing, want := range map[string][]string{"": all, "container": all[:1], "volume": all[:3], "tag": all, "kept data": {"container", "network", "tag", "image"}} {
		f := &ownedFake{downFake: downFake{names: []string{"a"}}, failing: failing}
		cfg := &core.Config{Services: map[string]*core.Service{"a": {Image: "app:1"}}}
		cfg.Volumes = map[string]core.VolumeDeclaration{"data": {Name: "data"}}
		err := remove(context.Background(), f, core.RemovalRequest{Action: core.RemovalTeardown, Stack: "stack", Config: cfg, DeleteVolumes: failing != "kept data"})
		var got []string
		for _, call := range f.calls {
			if slices.Contains(all, call) {
				got = append(got, call)
			}
		}
		if (err != nil) != slices.Contains(all, cmp.Or(failing, "none")) || !slices.Equal(got, want) {
			t.Errorf("%q: %v %v, want %v", failing, err, got, want)
		}
	}
}
