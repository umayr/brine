package dag

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// cutEngine calls at when a change reaches it. Like a real engine it finishes
// a stop whose caller has gone away, and does nothing else for one.
type cutEngine struct {
	*renameEngine
	at func(op, service string)
}

func (e *cutEngine) change(ctx context.Context, op, ref string, do func() error) error {
	service := ref
	e.mu.Lock()
	if b := e.find(ref); b != nil {
		service = b.service
	}
	e.mu.Unlock()
	e.at(op, service)
	if err := ctx.Err(); err != nil {
		if op == "stop" {
			_ = do()
		}
		return err
	}
	return do()
}
func (e *cutEngine) StopService(ctx context.Context, ref string) error {
	return e.change(ctx, "stop", ref, func() error { return e.renameEngine.StopService(context.Background(), ref) })
}
func (e *cutEngine) RemoveService(ctx context.Context, ref string) error {
	return e.change(ctx, "remove", ref, func() error { return e.renameEngine.RemoveService(ctx, ref) })
}
func (e *cutEngine) StartExisting(ctx context.Context, ref string) error {
	return e.change(ctx, "start", ref, func() error { return e.renameEngine.StartExisting(ctx, ref) })
}
func (e *cutEngine) StartService(ctx context.Context, service string, svc *config.Service, stack string) (id string, err error) {
	err = e.change(ctx, "create", service, func() (err error) {
		id, err = e.renameEngine.StartService(ctx, service, svc, stack)
		return err
	})
	return id, err
}

func runCut(ctx context.Context, t *testing.T, e *cutEngine, svcs map[string]*config.Service, actions map[string]Action, arrange func(*Graph)) error {
	t.Helper()
	for _, s := range svcs {
		s.PullPolicy = "never"
	}
	g, err := Build(svcs)
	if err != nil {
		t.Fatal(err)
	}
	g.preflighted = true
	if arrange != nil {
		arrange(g)
	}
	return g.Run(ctx, e, "stack", 5*time.Second, actions, nil, func(string) PullSink { return discardSink{io.Discard} })
}

// A service whose stop has begun is replaced, whatever ends the run meanwhile.
// One whose turn has not come keeps its container.
func TestBegunReplacementIsSeenThrough(t *testing.T) {
	for _, action := range []Action{ActionRecreate, ActionRestart} {
		for _, point := range []string{"stop", "remove", "create", "start"} {
			if (point == "start") != (action == ActionRestart) && point != "stop" {
				continue
			}
			for _, why := range []string{"cancel", "another service fails"} {
				t.Run(why+" at "+point, func(t *testing.T) {
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					e := &cutEngine{renameEngine: newRenameEngine("b", "later")}
					svcs := map[string]*config.Service{"b": {}, "later": {DependsOn: []string{"b"}}}
					actions := map[string]Action{"b": action, "later": action}
					reached := make(chan struct{})
					e.at = func(op, service string) {
						switch {
						case service == "a":
							<-reached
						case service == "b" && op == point:
							if why == "cancel" {
								cancel()
							}
							close(reached)
							time.Sleep(50 * time.Millisecond) // the failure gets to the run
						}
					}
					if why != "cancel" {
						svcs["a"], actions["a"] = &config.Service{}, ActionCreate
						e.createErr["a"] = errors.New("port is taken")
					}
					err := runCut(ctx, t, e, svcs, actions, nil)
					if err == nil {
						t.Fatal("the run succeeded")
					}
					b, later := e.find("stack_b"), e.find("stack_later")
					if b == nil || b.state != "running" || strings.HasPrefix(b.id, "new-") != (action == ActionRecreate) {
						t.Errorf("b was left as %+v: %v", b, err)
					}
					if later == nil || later.id != "old-later" || later.state != "running" {
						t.Errorf("later was touched: %+v", later)
					}
				})
			}
		}
	}
}

// With rollback the old container comes back, and must not be started while
// the engine is still stopping it.
func TestRollbackWaitsForTheStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := &cutEngine{renameEngine: newRenameEngine("b")}
	created := false
	e.at = func(op, _ string) {
		if op == "stop" {
			cancel()
		}
		created = created || op == "create"
	}
	stopped := &stopContext{cutEngine: e}
	g, err := Build(map[string]*config.Service{"b": {PullPolicy: "never"}})
	if err != nil {
		t.Fatal(err)
	}
	g.preflighted = true
	g.Rollback(true)
	err = g.Run(ctx, stopped, "stack", 5*time.Second, map[string]Action{"b": ActionRecreate}, nil, func(string) PullSink { return discardSink{io.Discard} })
	var back *RolledBackError
	if !errors.As(err, &back) || e.state() != "stack_b=old:running" {
		t.Fatal(e.state(), err)
	}
	if stopped.err != nil || created {
		t.Fatalf("the stop was cut off (%v), or a new container was made (%v)", stopped.err, created)
	}
}

type stopContext struct {
	*cutEngine
	err error
}

func (e *stopContext) StopService(ctx context.Context, ref string) error {
	err := e.cutEngine.StopService(ctx, ref)
	e.err = errors.Join(e.err, ctx.Err())
	return err
}

var _ orchestrator.RenameEngine = (*stopContext)(nil)

// A removal that has begun is finished, and no other begins.
func TestBegunRemovalIsSeenThrough(t *testing.T) {
	for _, point := range []string{"stop", "remove"} {
		t.Run(point, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			e := &cutEngine{renameEngine: newRenameEngine("a", "b")}
			e.at = func(op, _ string) {
				if op == point {
					cancel()
				}
			}
			if err := Down(ctx, e, "stack", nil); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if len(e.boxes) != 1 || e.boxes[0].state != "running" {
				t.Fatalf("left: %+v", e.boxes)
			}
		})
	}
}
