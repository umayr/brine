package core_test

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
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
	unread  error // of who uses whose network
}

func (f *downFake) NetworkConsumers(context.Context) ([]orchestrator.NetworkConsumer, error) {
	var out []orchestrator.NetworkConsumer
	for name, mode := range f.network {
		if owner, ok := strings.CutPrefix(mode, "container:"); ok {
			c := orchestrator.NetworkConsumer{ID: name + "-id", Name: name, Owner: owner}
			if name != f.foreign {
				c.Labels = map[string]string{"dill.managed": "true", "dill.stack": "stack", "dill.service": name}
			}
			out = append(out, c)
		}
	}
	return out, f.unread
}

func (f *downFake) ListStack(context.Context, string) ([]string, error) {
	f.calls = append(f.calls, "list")
	if f.names != nil {
		return f.names, nil
	}
	return []string{"a", "b"}, nil
}
func (f *downFake) InspectConfig(ctx context.Context, name string) (*orchestrator.LiveConfig, error) {
	f.calls = append(f.calls, "inspect:"+name)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stack := "stack"
	if name == f.foreign {
		stack = "other"
	}
	return &orchestrator.LiveConfig{ID: name + "-id", NetworkMode: f.network[name], SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": stack, "dill.service": name}}, nil
}
func (f *downFake) StopService(_ context.Context, id string) error {
	f.calls = append(f.calls, "stop:"+id)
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
	f = &downFake{}
	if err := remove(context.Background(), f, core.RemovalRequest{Action: core.RemovalDown}); err == nil || len(f.calls) != 0 {
		t.Fatal("no stack:", err, f.calls)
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
	cfg := &core.Config{Services: map[string]*config.Service{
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
	cfg := &core.Config{Services: map[string]*config.Service{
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
		cfg := &core.Config{Services: map[string]*config.Service{"a": {}, "b": {DependsOn: tc.needs}}}
		err := remove(context.Background(), f, core.RemovalRequest{Action: core.RemovalStopped, Stack: "stack", Config: cfg})
		if (err == nil) != tc.removed || slices.Contains(f.calls, "remove:a-id") != tc.removed || slices.Contains(f.calls, "remove:b-id") {
			t.Error(tc.needs, err, f.calls)
		}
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
		cfg := &core.Config{Services: map[string]*config.Service{"a": {Image: "app:1"}}}
		cfg.Volumes = map[string]config.VolumeDeclaration{"data": {Name: "data"}}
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

// cutFake has the containers a and b, a job and what ownedFake has. It ends the
// run at its change number at, and like an engine it does nothing for a caller
// that has gone away.
type cutFake struct {
	ownedFake
	at      int
	cancel  context.CancelFunc
	changes []string
}

func (f *cutFake) cut(ctx context.Context, what string) error {
	if len(f.changes) == f.at {
		f.cancel()
	}
	if ctx.Err() == nil {
		f.changes = append(f.changes, what)
	}
	return ctx.Err()
}
func (f *cutFake) StopService(ctx context.Context, id string) error { return f.cut(ctx, "stop "+id) }
func (f *cutFake) RemoveService(ctx context.Context, id string) error {
	return f.cut(ctx, "remove "+id)
}
func (f *cutFake) RemoveJob(ctx context.Context, id string) error { return f.cut(ctx, "remove "+id) }
func (f *cutFake) DeleteNetwork(ctx context.Context, _ string) error {
	return f.cut(ctx, "network")
}
func (f *cutFake) DeleteVolume(ctx context.Context, _ string) (string, error) {
	return "", f.cut(ctx, "volume")
}
func (f *cutFake) RemoveImage(ctx context.Context, ref string, _ bool) error {
	return f.cut(ctx, map[bool]string{true: "image", false: "tag"}[ref == "image"])
}
func (f *cutFake) ServiceStatus(context.Context, string) (*orchestrator.ContainerStatus, error) {
	return &orchestrator.ContainerStatus{State: "exited"}, nil
}
func (f *cutFake) ListJobs(context.Context, string) ([]string, error) {
	if slices.Contains(f.changes, "remove job") {
		return nil, nil
	}
	return []string{"job"}, nil
}
func (f *cutFake) InspectJob(context.Context, string) (orchestrator.JobState, error) {
	return orchestrator.JobState{ID: "job", Labels: map[string]string{orchestrator.JobStackLabel: "stack"}}, nil
}

// Whenever a run is interrupted, what it is at is finished and nothing else is
// begun. It has failed only if something is left.
func TestInterruptedRemovalFinishesWhatItIsAt(t *testing.T) {
	gone := [][]string{{"stop a-id", "remove a-id"}, {"stop b-id", "remove b-id"}, {"stop job", "remove job"}}
	for action, parts := range map[core.RemovalAction][][]string{
		core.RemovalStop:     {{"stop a-id"}, {"stop b-id"}},
		core.RemovalStopped:  {{"remove a-id"}, {"remove b-id"}, {"remove job"}},
		core.RemovalDown:     gone,
		core.RemovalTeardown: append(slices.Clone(gone), []string{"network"}, []string{"volume"}, []string{"tag"}, []string{"image"}),
	} {
		at, want := 0, []string(nil)
		for i, part := range parts {
			want = append(want, part...)
			for range part {
				ctx, cancel := context.WithCancel(context.Background())
				f := &cutFake{at: at, cancel: cancel}
				// a needs b, so they go one after the other.
				cfg := &core.Config{Services: map[string]*config.Service{"a": {Image: "app:1", DependsOn: []string{"b"}}, "b": {Image: "app:1"}}}
				cfg.Volumes = map[string]config.VolumeDeclaration{"data": {Name: "data"}}
				err := remove(ctx, f, core.RemovalRequest{Action: action, Stack: "stack", Config: cfg, DeleteVolumes: action == core.RemovalTeardown})
				if left := i < len(parts)-1; errors.Is(err, context.Canceled) != left || (err != nil) != left || !slices.Equal(f.changes, want) {
					t.Errorf("%s cut at %d: %v %v, want %v", action, at, err, f.changes, want)
				}
				at++
			}
		}
	}
}

// used has stopped and running containers, of which app uses vpn's network.
type used struct {
	downFake
	running []string
}

func (f *used) ServiceStatus(_ context.Context, name string) (*orchestrator.ContainerStatus, error) {
	if slices.Contains(f.running, strings.TrimSuffix(name, "-id")) {
		return &orchestrator.ContainerStatus{State: "running"}, nil
	}
	return &orchestrator.ContainerStatus{State: "exited"}, nil
}

func (f *used) ListStackVolumes(context.Context, string) ([]string, error) { return nil, nil }

func removals(calls []string) (out []string) {
	for _, call := range calls {
		if id, ok := strings.CutPrefix(call, "remove:"); ok {
			out = append(out, strings.TrimSuffix(id, "-id"))
		}
	}
	return out
}

// The recipe no longer names app, which still runs on vpn's network. Its edge
// has vpn go before db, and used to have it go before app too.
func TestRemovalOfAnOwnerTheRecipeHasLeft(t *testing.T) {
	cfg := &core.Config{Services: map[string]*config.Service{"db": {ContainerName: "db"}, "vpn": {ContainerName: "vpn", DependsOn: []string{"db"}}}}
	stack := func(running ...string) *used {
		return &used{downFake{names: []string{"vpn", "db", "app"}, network: map[string]string{"app": "container:vpn-id"}}, running}
	}
	removing := func(f *used, action core.RemovalAction, cfg *core.Config, services ...string) error {
		return remove(context.Background(), f, core.RemovalRequest{Action: action, Stack: "stack", Config: cfg, Services: services})
	}
	for _, action := range []core.RemovalAction{core.RemovalDown, core.RemovalStopped, core.RemovalTeardown} {
		f := stack()
		r, err := core.ReviewRemoval(context.Background(), f, core.RemovalRequest{Action: action, Stack: "stack", Config: cfg})
		if err != nil {
			t.Fatal(action, err)
		}
		var got []string
		for _, c := range r.Intent.Resources {
			got = append(got, c.Name)
		}
		if !slices.Equal(got, []string{"app", "vpn", "db"}) {
			t.Error(action, "order", got)
		}
	}

	// rm leaves app, which runs, and so keeps vpn and what vpn needs.
	f := stack("app")
	if err := removing(f, core.RemovalStopped, cfg); err == nil || len(removals(f.calls)) != 0 {
		t.Error("rm:", err, removals(f.calls))
	}
	// Without a recipe too.
	f = stack("app")
	if err := removing(f, core.RemovalStopped, nil); err == nil || !slices.Equal(removals(f.calls), []string{"db"}) {
		t.Error("rm without a recipe:", err, removals(f.calls))
	}
	// A consumer that does not go keeps its owner.
	f = stack()
	f.fail = errors.New("busy")
	if err := removing(f, core.RemovalDown, nil); err == nil || slices.Contains(f.calls, "stop:vpn-id") || slices.Contains(f.calls, "remove:vpn-id") {
		t.Error("down:", err, f.calls)
	}
	// A running owner that rm leaves holds nothing back.
	f = stack("vpn")
	if err := removing(f, core.RemovalStopped, nil); err != nil || !slices.Equal(removals(f.calls), []string{"app", "db"}) {
		t.Error("rm beside a running owner:", err, removals(f.calls))
	}

	// What cannot be taken along stops the removal before it changes anything.
	for why, refuse := range map[string]struct {
		set      func(*used)
		services []string
	}{
		"does not belong to stack": {set: func(f *used) {
			f.names, f.foreign = []string{"vpn", "db"}, "app"
		}},
		"is not removed or replaced": {set: func(*used) {}, services: []string{"vpn"}},
		"unreadable":                 {set: func(f *used) { f.unread = errors.New("unreadable") }},
	} {
		f := stack()
		refuse.set(f)
		err := removing(f, core.RemovalDown, cfg, refuse.services...)
		if err == nil || !strings.Contains(err.Error(), why) || slices.ContainsFunc(f.calls, func(c string) bool {
			return strings.HasPrefix(c, "stop:") || strings.HasPrefix(c, "remove:")
		}) {
			t.Error(why, err, f.calls)
		}
	}
}
