package web

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"slices"
	"strings"
	"testing"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
)

// A page lists this machine once, as it did before the fleet read it, with and
// without paired hosts.
func TestAPageReadsThisMachineOnce(t *testing.T) {
	t.Parallel()
	rig, _ := quietRig(t)
	for _, paired := range []bool{false, true} {
		if paired {
			rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("ea"))
		}
		for _, path := range []string{"/web/dashboard", "/attention", "/web/attention/count", "/web/attention/hosts", "/web/palette"} {
			calls := rig.local.Calls()
			if w := rig.get(path); w.Code != 200 {
				t.Fatalf("%s: %d %s", path, w.Code, w.Body)
			}
			if n := rig.local.Calls() - calls; n != 1 {
				t.Errorf("%s, paired %v: asked this machine's engine %d times", path, paired, n)
			}
		}
	}
}

// The engine's ID is what Brine's own agent said when a page asked it to
// describe this machine, and with it a reading is kept.
func TestThisMachinesReadingIsKeptOnceDescribed(t *testing.T) {
	t.Parallel()
	r, _ := newLocalDeployRig(t)
	eng := hosttest.NewEngine("local-engine", running("local-web"))
	r.handler.Agent = hosttest.Local(t, agent.NewLocalAgent(eng, nil), r.handler.Stacks, t.TempDir())
	get := func(path string) {
		if w := r.do("GET", path, r.session, nil); w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	get("/web/palette")
	if kept := r.handler.engines.Containers(hostdeploy.LocalHost); kept.State != fleet.Unknown {
		t.Errorf("kept before the agent described the machine: %+v", kept)
	}
	// Any page's header has it described.
	get("/attention")
	get("/web/palette")
	if kept := r.handler.engines.Containers(hostdeploy.LocalHost); kept.State != fleet.Known || len(kept.Containers) != 1 || kept.At.IsZero() {
		t.Errorf("kept: %+v", kept)
	}
	eng.SetDown(true)
	get("/web/palette")
	if kept := r.handler.engines.Containers(hostdeploy.LocalHost); kept.State != fleet.OutOfDate || kept.Why == "" || len(kept.Containers) != 1 {
		t.Errorf("after a failed read: %+v", kept)
	}
}

// brokenLocal is this machine's engine, whose list fails once told to.
type brokenLocal struct {
	*hosttest.Engine
	err *error
}

func (e brokenLocal) ListContainers(ctx context.Context) ([]engine.ContainerInfo, error) {
	if *e.err != nil {
		return nil, *e.err
	}
	return e.Engine.ListContainers(ctx)
}

// Where this machine's containers are not read, Needs attention says why: an
// engine that does not answer is wrong, as a paired host's is, and any other
// failure leaves them not known, in the words used for a paired host. Nothing
// read earlier is judged.
func TestAttentionOnThisMachineNotRead(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err               error
		why               fleet.Failure
		kind, level, pill string
	}{
		"engine down": {fmt.Errorf("list containers: %w", cerrdefs.ErrUnavailable), fleet.EngineDown, "Engine unavailable", "err", "wrong"},
		"time-out":    {context.DeadlineExceeded, fleet.TimedOut, "Containers not read", "unknown", "unknown"},
		"other":       {errors.New("synthetic failure"), fleet.ReadFailed, "Containers not read", "unknown", "unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, _ := quietRig(t)
			var failure error
			eng := brokenLocal{hosttest.NewEngine("local-engine", stackContainer("app", "db", "exited", "Exited (1) 2 minutes ago")), &failure}
			rig.handler.Agent = hosttest.Local(t, agent.NewLocalAgent(eng, nil), rig.handler.Stacks, t.TempDir())
			if body := rig.get("/attention").Body.String(); !strings.Contains(body, "crashed") {
				t.Fatalf("a crashed container is not listed: %s", body)
			}
			failure = tc.err
			for _, path := range []string{"/attention", "/web/dashboard"} {
				body := rig.get(path).Body.String()
				for _, want := range []string{tc.kind, `data-attention="` + tc.level + `"`, template.HTMLEscapeString(readFailedReason[tc.why]), `href="/containers?host=local"`} {
					if !strings.Contains(body, want) {
						t.Errorf("%s lacks %q: %s", path, want, body)
					}
				}
				for _, unwanted := range []string{"app-db", "crashed", "Nothing needs you", "All fine"} {
					if strings.Contains(body, unwanted) {
						t.Errorf("%s says %q of containers it did not read: %s", path, unwanted, body)
					}
				}
			}
			// With no stacks the Dashboard is New stack, whose notice of the engine
			// says it, and nothing says it twice.
			if body := rig.get("/").Body.String(); !strings.Contains(body, "data-engine-help") || strings.Contains(body, `href="/containers?host=local"`) || strings.Contains(body, tc.kind) {
				t.Errorf("first start: %s", body)
			}
			if body := rig.get("/web/attention/count").Body.String(); !strings.Contains(body, `data-level="`+tc.pill+`"`) {
				t.Errorf("count: %s", body)
			}
			if out := decodePalette(t, rig.get("/web/palette")); !slices.Contains(out.Unavailable, "containers") || len(out.Containers) != 0 {
				t.Errorf("palette: containers %+v, unavailable %v", out.Containers, out.Unavailable)
			}
		})
	}
}

// Without Brine's own agent the engine's ID is never known, and this machine's
// containers are listed all the same.
func TestThisMachineWithoutItsAgent(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	if rig.handler.Deploys.LocalRuns() {
		t.Fatal("this rig has an agent of its own")
	}
	out := decodePalette(t, rig.get("/web/palette"))
	if !slices.ContainsFunc(out.Containers, func(c paletteContainer) bool { return c.Name == "local-web" }) || slices.Contains(out.Unavailable, "containers") {
		t.Errorf("palette: containers %+v, unavailable %v", out.Containers, out.Unavailable)
	}
	if body := rig.get("/attention").Body.String(); strings.Contains(body, "Containers not read") {
		t.Errorf("attention: %s", body)
	}
	if kept := rig.handler.engines.Containers(hostdeploy.LocalHost); kept.State != fleet.Unknown {
		t.Errorf("kept with no engine ID: %+v", kept)
	}
}

// Alerts, sampling and app recovery have their own sampler of this machine, so
// the watcher of the paired hosts never tells them of it.
func TestHostWatcherNeverTellsOfThisMachine(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("ea"))
	rig.get("/web/dashboard")
	calls := rig.local.Calls()
	var told []string
	watch := rig.handler.HostWatcher(func(_ context.Context, r fleet.HostRead) { told = append(told, r.Host.ID) })
	watch.Pass(t.Context())
	watch.Wait()
	if !slices.Equal(told, []string{id}) || rig.local.Calls() != calls {
		t.Errorf("told of %v, this machine asked %d times", told, rig.local.Calls()-calls)
	}
}

// What reads this machine is given to nobody who is not signed in.
func TestThisMachinesPagesNeedSignIn(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	for _, path := range []string{"/attention", "/web/attention/count", "/web/attention/hosts", "/web/dashboard", "/web/palette"} {
		calls := rig.local.Calls()
		w := rig.do("GET", path, nil, nil)
		if w.Code == 200 || strings.Contains(w.Body.String(), "local-web") || rig.local.Calls() != calls {
			t.Errorf("%s signed out: %d, engine asked %d times: %s", path, w.Code, rig.local.Calls()-calls, w.Body)
		}
	}
}
