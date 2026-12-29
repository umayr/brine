package core_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

// slowFake has containers that take ten seconds to stop, or as long as takes
// says, in fake time. It notes each step with the second it was at.
type slowFake struct {
	enginetest.Empty
	names   []string
	network map[string]string // name to network mode
	takes   map[string]time.Duration
	fails   map[string]error // of a stop

	mu        sync.Mutex
	start     time.Time
	log       []string
	now, most int // stops under way
}

func newSlowFake(names ...string) *slowFake {
	return &slowFake{names: names, start: time.Now()}
}

func (f *slowFake) note(what string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, fmt.Sprintf("%s %d", what, int(time.Since(f.start).Seconds())))
}

// at is the place of a step in the log, or -1, and the second it was at.
func (f *slowFake) at(what string) (int, string) {
	for i, line := range f.log {
		if second, ok := strings.CutPrefix(line, what+" "); ok {
			return i, second
		}
	}
	return -1, ""
}

func (f *slowFake) ListStack(context.Context, string) ([]string, error) { return f.names, nil }
func (f *slowFake) InspectConfig(_ context.Context, name string) (*orchestrator.LiveConfig, error) {
	name = strings.TrimSuffix(name, "-id")
	return &orchestrator.LiveConfig{ID: name + "-id", NetworkMode: f.network[name],
		SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": "stack", "dill.service": name}}, nil
}
func (f *slowFake) ListStackVolumes(context.Context, string) ([]string, error) { return nil, nil }
func (f *slowFake) ServiceStatus(context.Context, string) (*orchestrator.ContainerStatus, error) {
	return &orchestrator.ContainerStatus{State: "running"}, nil
}
func (f *slowFake) StopService(ctx context.Context, id string) error {
	name := strings.TrimSuffix(id, "-id")
	f.note("stop " + name)
	f.mu.Lock()
	f.now++
	f.most = max(f.most, f.now)
	f.mu.Unlock()
	takes, ok := f.takes[name]
	if !ok {
		takes = 10 * time.Second
	}
	select {
	case <-time.After(takes):
	case <-ctx.Done():
		return ctx.Err()
	}
	f.mu.Lock()
	f.now--
	f.mu.Unlock()
	f.note("stopped " + name)
	return f.fails[name]
}
func (f *slowFake) RemoveService(_ context.Context, id string) error {
	f.note("removed " + strings.TrimSuffix(id, "-id"))
	return nil
}

// recipe has a service for each name, which may say what it depends on:
// "web:api,db".
func recipe(services ...string) *core.Config {
	cfg := &core.Config{Services: map[string]*config.Service{}}
	for _, s := range services {
		name, deps, _ := strings.Cut(s, ":")
		svc := &config.Service{}
		if deps != "" {
			svc.DependsOn = strings.Split(deps, ",")
		}
		cfg.Services[name] = svc
	}
	return cfg
}

var six = []string{"a", "b", "c", "d", "e", "f"}

// A stop or down takes four containers at once. Without a recipe nothing says
// what needs what, and a teardown is as it was: one at a time.
func TestRemovalTakesContainersSideBySide(t *testing.T) {
	ten := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}
	for name, tc := range map[string]struct {
		action core.RemovalAction
		cfg    *core.Config
		most   int
		takes  time.Duration
	}{
		"stop":             {core.RemovalStop, recipe(ten...), 4, 30 * time.Second},
		"down":             {core.RemovalDown, recipe(ten...), 4, 30 * time.Second},
		"without a recipe": {core.RemovalDown, nil, 1, 100 * time.Second},
		"teardown":         {core.RemovalTeardown, recipe(ten...), 1, 100 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newSlowFake(ten...)
				err := remove(t.Context(), f, core.RemovalRequest{Action: tc.action, Stack: "stack", Config: tc.cfg})
				if took := time.Since(f.start); err != nil || f.most != tc.most || took != tc.takes {
					t.Fatal(err, f.most, took)
				}
			})
		})
	}
}

// What a container needs is stopped only once the container is gone, also by
// way of a service that has none. What the recipe does not name goes after all.
func TestRemovalSideBySideKeepsTheOrder(t *testing.T) {
	cfg := recipe("db", "api:db", "worker:db", "web:api", "cache", "mid:cache", "top:mid", "lone")
	names := []string{"db", "api", "worker", "web", "cache", "top", "lone", "left"}
	for _, action := range []core.RemovalAction{core.RemovalStop, core.RemovalDown} {
		synctest.Test(t, func(t *testing.T) {
			f := newSlowFake(names...)
			if err := remove(t.Context(), f, core.RemovalRequest{Action: action, Stack: "stack", Config: cfg}); err != nil {
				t.Fatal(err)
			}
			gone := "removed "
			if action == core.RemovalStop {
				gone = "stopped "
			}
			for before, after := range map[string]string{"web": "api", "api": "db", "worker": "db", "top": "cache"} {
				done, _ := f.at(gone + before)
				begun, _ := f.at("stop " + after)
				if done < 0 || begun < done {
					t.Error(action, after, "before", before, f.log)
				}
			}
			left, _ := f.at("stop left")
			for _, name := range names[:len(names)-1] {
				if done, _ := f.at(gone + name); done < 0 || left < done {
					t.Error(action, "left before", name, f.log)
				}
			}
			// web, worker, top and lone need no one gone first.
			for _, name := range []string{"web", "worker", "top", "lone"} {
				if _, second := f.at("stop " + name); second != "0" {
					t.Error(action, name, "waited", f.log)
				}
			}
		})
	}
}

// A container that shares another's network is stopped first, whether or not
// the recipe says anything of the two.
func TestStopSideBySideTakesANetworkConsumerFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newSlowFake("vpn", "app", "other")
		f.network = map[string]string{"app": "container:vpn-id"}
		if err := remove(t.Context(), f, core.RemovalRequest{Action: core.RemovalStop, Stack: "stack", Config: recipe("vpn", "app", "other")}); err != nil {
			t.Fatal(err)
		}
		_, app := f.at("stop app")
		_, vpn := f.at("stop vpn")
		_, other := f.at("stop other")
		if app != "0" || other != "0" || vpn != "10" {
			t.Fatal(f.log)
		}
	})
}

// holds notes what a removal holds back.
type holds struct {
	plainSteps
	held []string
}

func (h *holds) Hold(_, name string, _ error) { h.held = append(h.held, name) }

// A container that did not stop keeps what it needs, and the others go.
func TestRemovalSideBySideKeepsPrerequisites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newSlowFake("db", "api", "web", "worker", "lone")
		f.fails = map[string]error{"api": errors.New("busy")}
		r, err := core.ReviewRemoval(t.Context(), f, core.RemovalRequest{Action: core.RemovalDown, Stack: "stack",
			Config: recipe("db", "api:db", "web:api", "worker", "lone")})
		if err != nil {
			t.Fatal(err)
		}
		s := &holds{}
		err = r.Run(t.Context(), f, f, s)
		if err == nil || !errors.Is(err, f.fails["api"]) || !strings.Contains(err.Error(), `retaining prerequisite "db"`) || !slices.Equal(s.held, []string{"db"}) {
			t.Fatal(err, s.held)
		}
		for name, removed := range map[string]bool{"web": true, "worker": true, "lone": true, "api": false, "db": false} {
			if at, _ := f.at("removed " + name); (at >= 0) != removed {
				t.Error(name, f.log)
			}
		}
		if at, _ := f.at("stop db"); at >= 0 {
			t.Error("db was stopped", f.log)
		}
	})
}

// After a step whose result is not known no container is begun, and those under
// way are not removed.
func TestRemovalSideBySideHaltsOnAnUnknownResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newSlowFake(six...)
		f.takes = map[string]time.Duration{"a": time.Second}
		f.fails = map[string]error{"a": context.DeadlineExceeded}
		err := remove(t.Context(), f, core.RemovalRequest{Action: core.RemovalDown, Stack: "stack", Config: recipe(six...)})
		if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, orchestrator.ErrHalted) {
			t.Fatal(err)
		}
		for _, line := range f.log {
			if strings.HasPrefix(line, "removed ") || strings.HasPrefix(line, "stop e ") || strings.HasPrefix(line, "stop f ") {
				t.Fatal(f.log)
			}
		}
		if at, _ := f.at("stopped d"); at < 0 {
			t.Fatal("a stop under way was not waited for", f.log)
		}
	})
}

// A cancel finishes the containers under way and begins no other. It is an
// error only if there was another.
func TestCancelledRemovalSideBySide(t *testing.T) {
	for n, left := range map[int]bool{4: false, 6: true} {
		synctest.Test(t, func(t *testing.T) {
			f := newSlowFake(six[:n]...)
			ctx, cancel := context.WithCancel(t.Context())
			time.AfterFunc(time.Second, cancel)
			err := remove(ctx, f, core.RemovalRequest{Action: core.RemovalDown, Stack: "stack", Config: recipe(six[:n]...)})
			if errors.Is(err, context.Canceled) != left || (err != nil) != left {
				t.Fatal(n, err)
			}
			for i, name := range six[:n] {
				if at, _ := f.at("removed " + name); (at >= 0) != (i < 4) {
					t.Fatal(n, name, f.log)
				}
			}
		})
	}
}

// panics fails the step of one container by a panic.
type panics struct{ plainSteps }

func (p panics) Container(ctx context.Context, c orchestrator.LeavingContainer) error {
	if c.Name == "a" {
		panic("boom")
	}
	return p.plainSteps.Container(ctx, c)
}

// A panic is the caller's to recover, as it was when the steps ran there.
func TestRemovalSideBySideHandsOnAPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newSlowFake("a", "b")
		r, err := core.ReviewRemoval(t.Context(), f, core.RemovalRequest{Action: core.RemovalDown, Stack: "stack", Config: recipe("a", "b")})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if recover() != "boom" {
				t.Error("not handed on")
			}
		}()
		_ = r.Run(t.Context(), f, f, panics{})
	})
}
