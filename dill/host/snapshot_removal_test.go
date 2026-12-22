//go:build linux || darwin

package host_test

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// removalStack is an engine with no containers but those of remove commands.
// While stuck, one gives no answer and does not stop.
type removalStack struct {
	mu      sync.Mutex
	stuck   bool
	helper  *orchestrator.JobState
	started int
}

func (e *removalStack) Identity(context.Context) (string, string, uint32, error) {
	return "DAEMON:ONE", "/var/lib/docker", 0, nil
}
func (e *removalStack) PullImage(context.Context, string, io.Writer) error { return nil }
func (e *removalStack) ImageExists(context.Context, string) (bool, error)  { return true, nil }
func (e *removalStack) LocalImageID(context.Context, string) (string, error) {
	return "sha256:" + strings.Repeat("1", 64), nil
}
func (e *removalStack) ImageHealthTest(context.Context, string) ([]string, error) { return nil, nil }
func (e *removalStack) StartService(context.Context, string, *config.Service, string) (string, error) {
	return "service", nil
}
func (e *removalStack) ProbeService(context.Context, string, *config.Service, string) error {
	return nil
}
func (e *removalStack) RemoveProbes(context.Context, string) error  { return nil }
func (e *removalStack) StartExisting(context.Context, string) error { return nil }
func (e *removalStack) RemoveService(context.Context, string) error { return nil }
func (e *removalStack) StopService(context.Context, string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.stuck && e.helper != nil {
		e.helper.Running, e.helper.Exited = false, true
	}
	return nil
}
func (e *removalStack) IsReady(context.Context, string, bool) (bool, error) { return true, nil }
func (e *removalStack) ServiceStatus(context.Context, string) (*orchestrator.ContainerStatus, error) {
	return &orchestrator.ContainerStatus{State: "running"}, nil
}
func (e *removalStack) Logs(context.Context, string, orchestrator.LogOptions, io.Writer) error {
	return nil
}
func (e *removalStack) InspectConfig(context.Context, string) (*orchestrator.LiveConfig, error) {
	return nil, orchestrator.ErrNotFound
}
func (e *removalStack) ListStack(context.Context, string) ([]string, error) { return nil, nil }
func (e *removalStack) ListStacks(context.Context) ([]orchestrator.StackStatus, error) {
	return nil, nil
}
func (e *removalStack) EnsureNetwork(context.Context, string) error        { return nil }
func (e *removalStack) RemoveNetwork(context.Context, string) error        { return nil }
func (e *removalStack) RemoveImage(context.Context, string, bool) error    { return nil }
func (e *removalStack) EnsureVolume(context.Context, string, string) error { return nil }
func (e *removalStack) ListStackVolumes(context.Context, string) ([]string, error) {
	return nil, nil
}
func (e *removalStack) RemoveVolume(context.Context, string, string, bool) error { return nil }
func (e *removalStack) Close() error                                             { return nil }
func (e *removalStack) StateMarkers(context.Context) ([]orchestrator.StateMarker, error) {
	return nil, nil
}
func (e *removalStack) EnsureStateMarker(context.Context, orchestrator.StateMarker) error {
	return nil
}
func (e *removalStack) ListPublishedPorts(context.Context) ([]orchestrator.PublishedPort, error) {
	return nil, nil
}
func (e *removalStack) InspectVolume(context.Context, string) (*orchestrator.VolumeInfo, error) {
	return nil, nil
}
func (e *removalStack) ListSnapshotMarkers(context.Context, string) ([]orchestrator.VolumeInfo, error) {
	return nil, nil
}
func (e *removalStack) CreateSnapshotMarker(context.Context, string, map[string]string) error {
	return nil
}
func (e *removalStack) RemoveSnapshotMarker(context.Context, string) error { return nil }
func (e *removalStack) CreateJob(_ context.Context, spec orchestrator.JobSpec) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.helper != nil {
		return "", errors.New("the name is taken")
	}
	e.helper = &orchestrator.JobState{ID: spec.Name, Created: true, Labels: spec.Labels}
	return spec.Name, nil
}
func (e *removalStack) StartJob(context.Context, string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.started++
	e.helper.Created, e.helper.Running = false, true
	return nil
}
func (e *removalStack) WaitJob(context.Context, string) (orchestrator.JobResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stuck {
		return orchestrator.JobResult{}, errors.New("no answer")
	}
	e.helper.Running, e.helper.Exited = false, true
	return orchestrator.JobResult{Known: true}, nil
}
func (e *removalStack) RemoveJob(context.Context, string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.helper != nil && e.helper.Running {
		return errors.New("it is running")
	}
	e.helper = nil
	return nil
}
func (e *removalStack) InspectJob(context.Context, string) (orchestrator.JobState, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.helper == nil {
		return orchestrator.JobState{}, orchestrator.ErrNotFound
	}
	return *e.helper, nil
}
func (e *removalStack) ListJobs(context.Context, string) ([]string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.helper == nil {
		return nil, nil
	}
	return []string{e.helper.ID}, nil
}

// An unknown removal leaves a request that succeeded, with nothing to
// acknowledge: the next one that removes stops what was left and goes on.
func TestApplyAfterAnUnknownRemoval(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	schema, err := os.ReadFile("../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	root := project(t, map[string]string{"dill.pkl": string(schema), "main.pkl": `amends "dill.pkl"
config { services { ["db"] { image = "app"
  snapshot { image = "tool"; save = List("save"); remove = List("forget"); keep { count = 1 } } } } }
`})
	pkl := pklOptions(t)
	options := engineOptions(t, host.Docker, newFakeEngine(t).Socket)
	options.PklPath, options.PklCacheDir = pkl.PklPath, pkl.PklCacheDir
	h, err := host.Open(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	engine := &removalStack{stuck: true}
	h.SetEngine(engine)
	info, err := h.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	request := host.Request{Action: host.Up, Stack: "app", RemoveSnapshots: true,
		Recipe: &host.Recipe{Root: root, Entrypoint: "main.pkl"}, Timeout: time.Minute}
	record := func(id string, hour int, state host.SnapshotState) host.SnapshotRecord {
		return host.SnapshotRecord{ID: id, Service: "db", State: state, Kind: host.SnapshotUpdate,
			Created: time.Date(2026, 1, 1, hour, 0, 0, 0, time.UTC), RequestID: strings.Repeat("9", 32), ImageID: "sha256:" + id}
	}
	if err := h.SeedSnapshots(ctx, request, info.EngineID, []host.SnapshotRecord{record("a", 1, host.SnapshotExpired),
		record("b", 2, host.SnapshotExpired), record("c", 3, host.SnapshotSaved)}); err != nil {
		t.Fatal(err)
	}
	apply := func(requestID string) (host.Plan, host.Result) {
		t.Helper()
		p, err := h.Plan(ctx, request)
		if err != nil {
			t.Fatal(err, detailOf(err))
		}
		res, err := h.Apply(ctx, host.ApplyRequest{RequestID: strings.Repeat(requestID, 32), Request: request, Digest: p.Digest}, nil)
		if err != nil || res.Outcome != host.OutcomeSucceeded {
			t.Fatal(err, detailOf(err), res)
		}
		return p, res
	}
	states := func() map[string]host.SnapshotState {
		t.Helper()
		records, err := h.Snapshots(ctx, "app")
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]host.SnapshotState{}
		for _, r := range records {
			out[r.ID] = r.State
		}
		return out
	}

	_, res := apply("1")
	if got := states(); got["a"] != host.SnapshotRemoveUnknown || got["b"] != host.SnapshotExpired || engine.started != 1 {
		t.Fatal(got, res.Resources)
	}
	i := slices.IndexFunc(res.Resources, func(r host.ResourceResult) bool { return r.Resource.Name == "a" })
	if i < 0 || res.Resources[i].State != host.ResourceUnknown || res.Resources[i].Stopped {
		t.Fatal(res.Resources)
	}
	if _, err := h.Acknowledge(ctx, strings.Repeat("1", 32)); err == nil {
		t.Fatal("there was something to acknowledge")
	}

	// Still not stopping: nothing of the service is removed.
	apply("2")
	if got := states(); got["a"] != host.SnapshotRemoveUnknown || got["b"] != host.SnapshotExpired || engine.started != 1 {
		t.Fatal(got, engine.started)
	}

	engine.stuck = false
	p, _ := apply("3")
	if len(p.Removals) != 1 || len(p.Removals[0].Snapshots) != 2 || !p.Removals[0].Snapshots[1].Retry {
		t.Fatalf("%+v", p.Removals)
	}
	if got := states(); got["a"] != host.SnapshotRemoved || got["b"] != host.SnapshotRemoved || got["c"] != host.SnapshotSaved {
		t.Fatal(got)
	}
}
