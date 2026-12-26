package dag

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

type box struct{ id, name, service, state string }

// renameEngine is a small engine that keeps containers by name and ID.
type renameEngine struct {
	enginetest.Empty
	mu        sync.Mutex
	boxes     []*box
	next      int
	unready   map[string]bool // services whose new container never gets ready
	onReady   func()
	createErr map[string]error
	leave     bool  // a failed create leaves its container
	renameErr error // the next rename back fails
	removeErr error // removing a previous container fails
}

func newRenameEngine(services ...string) *renameEngine {
	e := &renameEngine{unready: map[string]bool{}, createErr: map[string]error{}}
	for _, s := range services {
		e.boxes = append(e.boxes, &box{"old-" + s, "stack_" + s, s, "running"})
	}
	return e
}

func (e *renameEngine) find(ref string) *box {
	for _, b := range e.boxes {
		if b.id == ref || b.name == ref {
			return b
		}
	}
	return nil
}

func (e *renameEngine) InspectConfig(_ context.Context, ref string) (*orchestrator.LiveConfig, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	b := e.find(ref)
	if b == nil {
		return nil, orchestrator.ErrNotFound
	}
	return &orchestrator.LiveConfig{ID: b.id, SystemLabels: map[string]string{
		"dill.managed": "true", "dill.stack": "stack", "dill.service": b.service}}, nil
}
func (e *renameEngine) ServiceStatus(_ context.Context, ref string) (*orchestrator.ContainerStatus, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if b := e.find(ref); b != nil {
		return &orchestrator.ContainerStatus{State: b.state}, nil
	}
	return nil, orchestrator.ErrNotFound
}
func (e *renameEngine) ListStack(context.Context, string) ([]string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, b := range e.boxes {
		out = append(out, b.name)
	}
	return out, nil
}
func (e *renameEngine) EnsureNetwork(context.Context, string) error { return nil }
func (e *renameEngine) StopService(ctx context.Context, ref string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if b := e.find(ref); b != nil {
		b.state = "exited"
	}
	return nil
}
func (e *renameEngine) StartExisting(ctx context.Context, ref string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.find(ref).state = "running"
	return nil
}
func (e *renameEngine) RemoveService(ctx context.Context, ref string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.removeErr != nil && strings.HasPrefix(ref, "old-") {
		return e.removeErr
	}
	for i, b := range e.boxes {
		if b.id == ref || b.name == ref {
			e.boxes = append(e.boxes[:i], e.boxes[i+1:]...)
			return nil
		}
	}
	return nil
}
func (e *renameEngine) RenameContainer(ctx context.Context, id, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, _, aside := orchestrator.ParsePreviousName(name); !aside && e.renameErr != nil {
		return e.renameErr
	}
	if e.find(name) != nil {
		return fmt.Errorf("name %s is taken", name)
	}
	e.find(id).name = name
	return nil
}
func (e *renameEngine) StartService(_ context.Context, service string, _ *config.Service, stack string, _ orchestrator.StartOptions) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	name := stack + "_" + service
	if e.find(name) != nil {
		return "", fmt.Errorf("name %s is taken", name)
	}
	err := e.createErr[service]
	if err == nil || e.leave {
		e.next++
		e.boxes = append(e.boxes, &box{fmt.Sprintf("new-%s-%d", service, e.next), name, service, "running"})
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("new-%s-%d", service, e.next), nil
}
func (e *renameEngine) IsReady(_ context.Context, ref string, _ bool) (bool, error) {
	e.mu.Lock()
	b := e.find(ref)
	bad := b != nil && strings.HasPrefix(b.id, "new-") && e.unready[b.service]
	ready := b != nil && b.state == "running"
	e.mu.Unlock()
	if bad {
		if e.onReady != nil {
			e.onReady()
			return false, nil
		}
		return false, fmt.Errorf("%w: unhealthy", orchestrator.ErrConditionFailed)
	}
	return ready, nil
}

func (e *renameEngine) state() string {
	var out []string
	for _, b := range e.boxes {
		id, _, _ := strings.Cut(b.id, "-")
		out = append(out, b.name+"="+id+":"+b.state)
	}
	return strings.Join(out, " ")
}

func runRollback(ctx context.Context, t *testing.T, e *renameEngine, services map[string]*config.Service, actions map[string]Action) error {
	t.Helper()
	for _, s := range services {
		s.PullPolicy = "never"
	}
	g, err := Build(services)
	if err != nil {
		t.Fatal(err)
	}
	g.preflighted = true
	return g.Run(ctx, Options{Engine: e, Stack: "stack", Timeout: 5 * time.Second, Actions: actions, Rollback: true})
}

func TestRollbackRemovesPreviousWhenReady(t *testing.T) {
	t.Parallel()
	e := newRenameEngine("web")
	if err := runRollback(context.Background(), t, e, map[string]*config.Service{"web": {}}, map[string]Action{"web": ActionRecreate}); err != nil {
		t.Fatal(err)
	}
	if got := e.state(); got != "stack_web=new:running" {
		t.Fatal(got)
	}
}

// A later service that fails takes back the earlier one, which was ready.
func TestRollbackRestoresEveryReplacedContainer(t *testing.T) {
	t.Parallel()
	services := func() map[string]*config.Service {
		return map[string]*config.Service{"db": {}, "web": {DependsOn: []string{"db"}}}
	}
	actions := map[string]Action{"db": ActionRecreate, "web": ActionRecreate}
	for name, arrange := range map[string]func(*renameEngine){
		"never ready":             func(e *renameEngine) { e.unready["web"] = true },
		"create fails":            func(e *renameEngine) { e.createErr["web"] = errors.New("refused") },
		"failed create is left":   func(e *renameEngine) { e.createErr["web"], e.leave = errors.New("lost answer"), true },
		"first one never is":      func(e *renameEngine) { e.unready["db"] = true },
		"old one was not running": func(e *renameEngine) { e.unready["web"] = true; e.find("stack_db").state = "exited" },
	} {
		t.Run(name, func(t *testing.T) {
			e := newRenameEngine("db", "web")
			arrange(e)
			want := e.state()
			err := runRollback(context.Background(), t, e, services(), actions)
			var back *RolledBackError
			if !errors.As(err, &back) {
				t.Fatalf("not rolled back: %v", err)
			}
			if got := e.state(); got != want {
				t.Fatalf("got %s, want %s", got, want)
			}
		})
	}
}

// A cancel must not leave a half-made update behind.
func TestRollbackOnCancel(t *testing.T) {
	t.Parallel()
	e := newRenameEngine("web")
	want := e.state()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.unready["web"], e.onReady = true, cancel
	err := runRollback(ctx, t, e, map[string]*config.Service{"web": {}}, map[string]Action{"web": ActionRecreate})
	var back *RolledBackError
	if !errors.As(err, &back) || !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if got := e.state(); got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestRollbackReportsWhatItCouldNotDo(t *testing.T) {
	t.Parallel()
	services := map[string]*config.Service{"web": {}}
	actions := map[string]Action{"web": ActionRecreate}

	e := newRenameEngine("web")
	e.unready["web"], e.renameErr = true, errors.New("engine gone")
	var incomplete *RollbackError
	if err := runRollback(context.Background(), t, e, services, actions); !errors.As(err, &incomplete) || !errors.Is(err, e.renameErr) {
		t.Fatal(err)
	}
	if e.find("old-web") == nil {
		t.Fatal("the previous container was lost")
	}

	e = newRenameEngine("web")
	e.removeErr = errors.New("busy")
	err := runRollback(context.Background(), t, e, services, actions)
	if !errors.Is(err, e.removeErr) || !strings.Contains(err.Error(), "the update is live") {
		t.Fatal(err)
	}
}

func TestRecoverUpdate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	interrupted := func(replacement bool) *renameEngine {
		e := newRenameEngine("web")
		e.boxes[0].name, e.boxes[0].state = orchestrator.PreviousName("stack_web", true), "exited"
		if replacement {
			e.boxes = append(e.boxes, &box{"new-web-1", "stack_web", "web", "running"})
		}
		return e
	}
	for _, tc := range []struct {
		replacement, current bool
		want                 string
		fails                bool
	}{
		{true, false, "stack_web=old:running", false},
		{false, false, "stack_web=old:running", false},
		{true, true, "stack_web=new:running", false},
		{false, true, "stack_web.dill-previous=old:exited", true},
	} {
		e := interrupted(tc.replacement)
		found, err := FindPrevious(ctx, e, "stack")
		if err != nil || len(found) != 1 || found[0].Name != "stack_web" || found[0].Service != "web" {
			t.Fatal(found, err)
		}
		if err := RecoverUpdate(ctx, e, "stack", found, tc.current); (err != nil) != tc.fails {
			t.Fatalf("%+v: %v", tc, err)
		}
		if got := e.state(); got != tc.want {
			t.Fatalf("%+v: got %s", tc, got)
		}
	}
}

// A save stops the service before the graph reaches its replacement: what was
// noted first is put back, unless something may still be writing its data.
func TestRollbackObservedFirst(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		err  error
		want string
	}{
		"a failed save":    {errors.New("save failed"), "stack_db=old:running"},
		"a writer remains": {orchestrator.ErrStillWriting, "stack_db=old:exited"},
	} {
		e := newRenameEngine("db")
		g, err := Build(map[string]*config.Service{"db": {PullPolicy: "never"}})
		if err != nil {
			t.Fatal(err)
		}
		g.preflighted = true
		err = g.Run(context.Background(), Options{Engine: e, Stack: "stack", Timeout: 5 * time.Second, Actions: map[string]Action{"db": ActionRecreate},
			Rollback: true, ObserveFirst: map[string]bool{"db": true},
			BeforeAction: func(ctx context.Context, _ string, _ Action) error {
				if err := e.StopService(ctx, "old-db"); err != nil {
					return err
				}
				return test.err
			}})
		if !errors.Is(err, test.err) {
			t.Fatal(name, err)
		}
		if got := e.state(); got != test.want {
			t.Error(name, got)
		}
	}
}
