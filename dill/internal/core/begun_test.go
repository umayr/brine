package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

type stackBox struct {
	id, service, network, state string
	foreign                     bool // not of the stack
}

// stackEngine is a stack whose containers all differ from any recipe. Like a
// real engine it finishes a stop whose caller has gone away, after the caller
// has its answer, and begins nothing for one.
type stackEngine struct {
	enginetest.Empty
	mu    sync.Mutex
	boxes map[string]*stackBox // by name
	made  int
	at    func(op, service string)
	fails map[string]error // creates, by service, and any other call as "op" or "op service"
	exit  int64            // of every job
	late  []func()         // what the engine still finishes
}

func newStackEngine(services ...string) *stackEngine {
	e := &stackEngine{boxes: map[string]*stackBox{}, at: func(string, string) {}, fails: map[string]error{}}
	for _, s := range services {
		e.boxes["app_"+s] = &stackBox{id: "old-" + s, service: s, state: "running"}
	}
	return e
}

func (e *stackEngine) find(ref string) (string, *stackBox) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for name, b := range e.boxes {
		if name == ref || b.id == ref {
			return name, b
		}
	}
	return "", nil
}
func (e *stackEngine) state(service string) string {
	_, b := e.find("app_" + service)
	if b == nil {
		return "gone"
	}
	return strings.TrimSuffix(b.id, "-"+service) + ":" + b.state
}
func (e *stackEngine) change(ctx context.Context, op, ref string, do func(name string, b *stackBox)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	name, b := e.find(ref)
	if b == nil {
		return orchestrator.ErrNotFound
	}
	e.at(op, b.service)
	finish := func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		do(name, b)
	}
	if err := ctx.Err(); err != nil {
		if op == "stop" {
			e.late = append(e.late, finish)
		}
		return err
	}
	if err := e.fails[op+" "+b.service]; err != nil {
		return err
	}
	finish()
	return nil
}
func (e *stackEngine) StopService(ctx context.Context, ref string) error {
	return e.change(ctx, "stop", ref, func(_ string, b *stackBox) { b.state = "exited" })
}
func (e *stackEngine) StartExisting(ctx context.Context, ref string) error {
	return e.change(ctx, "start", ref, func(_ string, b *stackBox) { b.state = "running" })
}
func (e *stackEngine) RemoveService(ctx context.Context, ref string) error {
	return e.change(ctx, "remove", ref, func(name string, _ *stackBox) { delete(e.boxes, name) })
}
func (e *stackEngine) StartService(ctx context.Context, service string, svc *config.Service, stack string, o orchestrator.StartOptions) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	e.at("create", service)
	if err := errors.Join(ctx.Err(), e.fails[service]); err != nil {
		return "", err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.made++
	id := "new-" + service
	b := &stackBox{id: id, service: service, state: "running"}
	if svc.NamespaceID != "" {
		b.network = "container:" + svc.NamespaceID
	}
	e.boxes[stack+"_"+service] = b
	return id, nil
}
func (e *stackEngine) InspectConfig(_ context.Context, ref string) (*orchestrator.LiveConfig, error) {
	_, b := e.find(ref)
	if b == nil {
		return nil, orchestrator.ErrNotFound
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return &orchestrator.LiveConfig{ID: b.id, ImageID: "image-of-" + b.id, NetworkMode: b.network, SystemLabels: map[string]string{
		"dill.managed": "true", "dill.stack": "app", "dill.service": b.service}}, nil
}
func (e *stackEngine) ServiceStatus(_ context.Context, ref string) (*orchestrator.ContainerStatus, error) {
	_, b := e.find(ref)
	if b == nil {
		return nil, orchestrator.ErrNotFound
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return &orchestrator.ContainerStatus{State: b.state}, nil
}
func (e *stackEngine) IsReady(ctx context.Context, ref string, _ bool) (bool, error) {
	status, err := e.ServiceStatus(ctx, ref)
	return err == nil && status.State == "running", err
}
func (e *stackEngine) NetworkConsumers(context.Context) ([]orchestrator.NetworkConsumer, error) {
	if err := e.fails["consumers"]; err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []orchestrator.NetworkConsumer
	for name, b := range e.boxes {
		if owner, ok := strings.CutPrefix(b.network, "container:"); ok {
			c := orchestrator.NetworkConsumer{ID: b.id, Name: name, Owner: owner}
			if !b.foreign {
				c.Labels = map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": b.service}
			}
			out = append(out, c)
		}
	}
	return out, nil
}
func (e *stackEngine) ListStack(context.Context, string) ([]string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for name, b := range e.boxes {
		if !b.foreign {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}
func (e *stackEngine) EnsureNetwork(ctx context.Context, _ string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e.at("network", "")
	return nil
}
func (e *stackEngine) PullImage(context.Context, string, orchestrator.PullOptions, io.Writer) error {
	return e.fails["pull"]
}
func (e *stackEngine) ImageExists(context.Context, string, string) (bool, error) { return true, nil }
func (e *stackEngine) LocalImageID(_ context.Context, image string, _ string) (string, error) {
	return "id-of-" + image, nil
}
func (e *stackEngine) ProbeService(context.Context, string, *config.Service, string, orchestrator.StartOptions) error {
	return e.fails["probe"]
}
func (e *stackEngine) RemoveProbes(context.Context, string) error { return nil }
func (e *stackEngine) ListJobs(context.Context, string) ([]string, error) {
	return nil, e.fails["list jobs"]
}
func (e *stackEngine) InspectJob(context.Context, string) (orchestrator.JobState, error) {
	return orchestrator.JobState{}, orchestrator.ErrNotFound
}
func (e *stackEngine) CreateJob(ctx context.Context, _ orchestrator.JobSpec) (string, error) {
	return "job", ctx.Err()
}
func (e *stackEngine) StartJob(ctx context.Context, _ string) error { return ctx.Err() }
func (e *stackEngine) WaitJob(ctx context.Context, _ string) (orchestrator.JobResult, error) {
	e.at("save", "")
	return orchestrator.JobResult{Known: true, ExitCode: e.exit}, ctx.Err()
}
func (e *stackEngine) RemoveJob(context.Context, string) error { return nil }
func (e *stackEngine) Close() error                            { return nil }

// settle is what the engine still does once the deployment is over.
func (e *stackEngine) settle() {
	for _, finish := range e.late {
		finish()
	}
}

func deployCut(ctx context.Context, t *testing.T, e *stackEngine, services map[string]*config.Service, o DeployOptions) error {
	t.Helper()
	cfg := &config.DillConfig{Name: "app", Engine: "docker", Services: services}
	for _, s := range services {
		s.Image, s.PullPolicy = "image", "never"
	}
	if err := config.BindNetworkOwners(cfg); err != nil {
		t.Fatal(err)
	}
	o.Stack, o.Timeout = "app", 10*time.Second
	o.Open = func(context.Context, *Config) (DeployEngine, error) { return e, nil }
	err := Deploy(ctx, cfg, o)
	e.settle()
	return err
}

// The consumers of a shared network are removed before their owner is replaced,
// so from then on all of them are seen through.
func TestConsumersComeBackWhateverElseFails(t *testing.T) {
	for _, why := range []string{"cancel", "another service fails", "cancel before anything"} {
		t.Run(why, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			e := newStackEngine("vpn", "web", "tool")
			services := map[string]*config.Service{"vpn": {}, "web": {NetworkOwner: "vpn"}, "tool": {NetworkOwner: "vpn"}}
			o := DeployOptions{}
			removed := make(chan struct{})
			var once sync.Once
			e.at = func(op, service string) {
				switch {
				case op == "remove" && (service == "web" || service == "tool"):
					once.Do(func() {
						close(removed)
						if why == "cancel" {
							cancel()
						}
					})
				case service == "vpn" && op == "stop":
					time.Sleep(50 * time.Millisecond) // the failure gets to the run
				}
			}
			switch why {
			case "another service fails":
				services["a"] = &config.Service{}
				e.fails["a"] = errors.New("port is taken")
			case "cancel before anything":
				o.BeforeChange = func(context.Context) error { cancel(); return nil }
			}
			err := deployCut(ctx, t, e, services, o)
			if err == nil {
				t.Fatal("the deployment succeeded")
			}
			want := "new:running"
			if why == "cancel before anything" {
				want = "old:running"
			}
			for _, s := range []string{"vpn", "web", "tool"} {
				if got := e.state(s); got != want {
					t.Errorf("%s is %s: %v", s, got, err)
				}
			}
		})
	}
}

// A consumer whose own save fails keeps its container, as any service does.
func TestConsumerIsSavedBeforeItIsRemoved(t *testing.T) {
	e := newStackEngine("vpn", "web")
	records := &failingSaves{}
	err := deployCut(context.Background(), t, e, map[string]*config.Service{"vpn": {}, "web": {NetworkOwner: "vpn", Snapshot: dump()}},
		DeployOptions{SavedData: SavedData{Snapshots: records}})
	if !errors.As(err, new(*SnapshotError)) {
		t.Fatal(err)
	}
	for _, s := range []string{"vpn", "web"} {
		if got := e.state(s); got != "old:running" {
			t.Errorf("%s is %s: %v", s, got, err)
		}
	}
}

func dump() *config.Snapshot {
	return &config.Snapshot{Image: "tool", Save: []string{"dump"}, PullPolicy: "never", Keep: config.SnapshotKeep{Count: 1}}
}

type failingSaves struct{ saveRecords }

func (*failingSaves) Saving(string, string) (string, error) { return "", errors.New("disk full") }

// A cancel while a service is being stopped for its save leaves it running.
func TestCancelWhileStoppingForASave(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		t.Run(fmt.Sprintf("rollback %v", rollback), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			e := newStackEngine("db")
			e.at = func(op, _ string) {
				if op == "stop" {
					cancel()
					time.Sleep(20 * time.Millisecond) // the deployment's clock learns of it a moment late
				}
			}
			var log []string
			err := deployCut(ctx, t, e, map[string]*config.Service{"db": {Snapshot: dump()}},
				DeployOptions{SavedData: SavedData{Snapshots: &saveRecords{log: &log}}, Replacement: Replacement{Rollback: rollback}})
			if !errors.Is(err, context.Canceled) && !errors.As(err, new(*SnapshotError)) {
				t.Fatal(err)
			}
			if got := e.state("db"); got != "old:running" {
				t.Errorf("db is %s: %v", got, err)
			}
		})
	}
}

// RenameContainer lets rollback be asked for.
func (e *stackEngine) RenameContainer(ctx context.Context, ref, to string) error {
	return e.change(ctx, "rename", ref, func(name string, b *stackBox) {
		delete(e.boxes, name)
		e.boxes[to] = b
	})
}

// A service that is removed goes entirely once its stop has begun.
func TestCancelWhileRemovingAnOrphan(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := newStackEngine("web", "gone1", "gone2")
	stops := 0
	e.at = func(op, _ string) {
		if op == "stop" {
			stops++
			cancel()
		}
	}
	err := deployCut(ctx, t, e, map[string]*config.Service{"web": {}}, DeployOptions{})
	if err == nil || stops != 1 {
		t.Fatal(stops, err)
	}
	states := []string{e.state("gone1"), e.state("gone2")}
	slices.Sort(states)
	if !slices.Equal(states, []string{"gone", "old:running"}) || e.state("web") != "old:running" {
		t.Errorf("orphans %v, web %s", states, e.state("web"))
	}
}

func (e *stackEngine) InspectVolume(context.Context, string) (*orchestrator.VolumeInfo, error) {
	return nil, e.fails["read volume"]
}
func (e *stackEngine) CreateSnapshotMarker(context.Context, string, map[string]string) error {
	return nil
}
func (e *stackEngine) RemoveSnapshotMarker(context.Context, string) error { return nil }
func (e *stackEngine) ListSnapshotMarkers(context.Context, string) ([]orchestrator.VolumeInfo, error) {
	return nil, nil
}

// A restore goes on when another service fails, and so does what follows it:
// the restored service has no container until it is created.
func TestRestoredServiceComesBackWhateverElseFails(t *testing.T) {
	e := newStackEngine("db")
	e.fails["a"] = errors.New("port is taken")
	restoring := make(chan struct{})
	e.at = func(op, service string) {
		switch {
		case op == "save": // the restore's command
			close(restoring)
			time.Sleep(50 * time.Millisecond) // the failure gets to the run
		case op == "create" && service == "a":
			<-restoring
		}
	}
	spec := dump()
	spec.Restore = []string{"load"}
	var log []string
	err := deployCut(context.Background(), t, e, map[string]*config.Service{"db": {Snapshot: spec}, "a": {}}, DeployOptions{SavedData: SavedData{
		Snapshots: &saveRecords{log: &log}, Restores: &restoreRecords{log: &log}, Restore: map[string]Restore{"db": {SnapshotID: "snap", SkipSafety: true}}}})
	if !errors.Is(err, e.fails["a"]) {
		t.Fatal(err)
	}
	if got := e.state("db"); got != "new:running" {
		t.Errorf("db is %s: %v", got, err)
	}
}

// The save of a consumer joins the stack's network, which may not be there yet.
func TestConsumersSaveHasItsNetwork(t *testing.T) {
	e := newStackEngine("vpn", "web")
	var order []string
	e.at = func(op, _ string) {
		if op == "network" || op == "save" {
			order = append(order, op)
		}
	}
	var log []string
	err := deployCut(context.Background(), t, e, map[string]*config.Service{"vpn": {}, "web": {NetworkOwner: "vpn", Snapshot: dump()}},
		DeployOptions{SavedData: SavedData{Snapshots: &saveRecords{log: &log}}})
	if err != nil || len(order) < 2 || order[0] != "network" || order[1] != "save" {
		t.Fatal(order, err)
	}
}
