package web

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"slices"
	"strings"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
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
				for _, want := range []string{tc.kind, `data-attention="` + tc.level + `"`, template.HTMLEscapeString(findings.ReadFailedReason(tc.why)), `href="/containers?host=local"`} {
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

// thisMachineWithEverything is a rig whose own engine has something on each
// list: a Compose project that could be brought in, an image nothing uses, and a
// network and a volume.
func thisMachineWithEverything(t *testing.T) *groupsRig {
	t.Helper()
	rig := newGroupsRig(t)
	c := running("shop-web")
	c.Labels = map[string]string{composeProjectLabel: "shop"}
	rig.local.Add(c)
	rig.local.AddImage(image("nginx:1", 2<<20)) // what the containers run
	rig.local.AddImage(image("idle:1", 1<<20))
	rig.local.SetResources(engine.ResourceInventory{
		Networks:            []engine.NetworkResource{{ID: "abcdef0123456789", Name: "appnet", Driver: "bridge"}},
		Volumes:             []engine.VolumeResource{{Name: "appdata", Driver: "local"}},
		AttachmentsComplete: true,
	})
	return rig
}

// shadowLocal answers for this machine with a paired agent that serves its
// engine, which makes an agent of Brine's own that can change networks.
type shadowLocal struct {
	hosts.Directory
	id string
}

func (d shadowLocal) Client(id string) (agentapi.HostServiceClient, error) {
	if id == hostdeploy.LocalHost {
		id = d.id
	}
	return d.Directory.Client(id)
}

// This machine's lists by host: the address, what is in the rows, and what only
// rows that are current offer.
var localGroups = []struct{ query, row, offer, noun string }{
	{"", "shop-web", "Bring shop into Brine", "Containers"},
	{"?kind=images", "idle", "data-image-remove", "Images"},
	{"?kind=resources&list=networks", "appnet", `hx-post="/web/networks/remove"`, "Networks"},
	{"?kind=resources&list=volumes", "appdata", "", "Volumes"},
}

// Once the engine's ID is known, a later read that fails leaves this machine's
// last rows, out of date and offering no change, as a paired host's are.
func TestThisMachinesGroupsOutOfDate(t *testing.T) {
	t.Parallel()
	rig := thisMachineWithEverything(t)
	id, _ := rig.pair("shadow", agentapi.Access_ACCESS_DEPLOY, rig.local, func(s *hosttest.Service) { s.Networks = true })
	enableDeploys(t, rig.handler, hosttest.Requests(shadowLocal{rig.lab.Manager(), id}, hostdeploy.NewStore(t.TempDir())), true)
	get := func(query string) string { return rig.get("/web/host-groups/local" + query).Body.String() }
	for _, g := range localGroups {
		body := get(g.query)
		if !strings.Contains(body, `data-host-state="rows"`) || !strings.Contains(body, g.row) || !strings.Contains(body, g.offer) || strings.Contains(body, "Not refreshed since") {
			t.Fatalf("%s read: %s", g.noun, body)
		}
	}
	rig.local.SetDown(true)
	for _, g := range localGroups {
		body := get(g.query)
		for _, want := range []string{`data-host-state="stale"`, "Not refreshed since", "ui-host-group-dim", "did not answer the last read", ">Retry</button>", "ui-host-group-count", g.row} {
			if !strings.Contains(body, want) {
				t.Errorf("%s out of date lacks %q: %s", g.noun, want, body)
			}
		}
		if g.offer != "" && strings.Contains(body, g.offer) {
			t.Errorf("%s out of date offers a change: %s", g.noun, body)
		}
	}
	if body := get(""); !strings.Contains(body, "Last reported: Running") {
		t.Errorf("containers out of date look current: %s", body)
	}
	if body := get("?kind=images"); !strings.Contains(body, "These may be out of date.") || strings.Contains(body, `data-tags="unused"`) {
		t.Errorf("an image out of date is called unused: %s", body)
	}
	// Another engine's rows are not this one's.
	rig.handler.localCache.engineID.Store("another-engine")
	for _, g := range localGroups {
		if body := get(g.query); strings.Contains(body, g.row) {
			t.Errorf("%s of a replaced engine: %s", g.noun, body)
		}
	}
}

// Without the engine's ID nothing is kept: a read that fails leaves this
// machine's list not readable.
func TestThisMachinesGroupsWithoutItsEngineID(t *testing.T) {
	t.Parallel()
	rig := thisMachineWithEverything(t)
	get := func(query string) string { return rig.get("/web/host-groups/local" + query).Body.String() }
	for _, g := range localGroups {
		if body := get(g.query); !strings.Contains(body, `data-host-state="rows"`) || !strings.Contains(body, g.row) {
			t.Fatalf("%s read: %s", g.noun, body)
		}
	}
	rig.local.SetDown(true)
	for _, g := range localGroups {
		body := get(g.query)
		if !strings.Contains(body, `data-host-state="failed"`) || !strings.Contains(body, g.noun+" not readable") || !strings.Contains(body, "could not be read.") || strings.Contains(body, g.row) || strings.Contains(body, "ui-host-group-count") {
			t.Errorf("%s not read: %s", g.noun, body)
		}
	}
}

// What reads this machine is given to nobody who is not signed in.
func TestThisMachinesPagesNeedSignIn(t *testing.T) {
	t.Parallel()
	rig, st := quietRig(t)
	addStack(t, st, "app", "")
	paths := []string{"/stacks/local/app", "/web/stacks/local/app/containers", "/web/stacks/local/app/usage", "/web/stacks", "/attention", "/web/attention/count", "/web/attention/hosts", "/web/dashboard", "/web/palette",
		"/containers", "/web/containers", "/resources/images", "/web/images", "/resources/networks", "/resources/volumes", "/hosts", "/hosts/local"}
	for _, g := range localGroups {
		paths = append(paths, "/web/host-groups/local"+g.query)
	}
	// A kept reading is not given out either.
	rig.handler.localCache.engineID.Store("local-engine")
	rig.get("/web/containers")
	for _, path := range paths {
		calls := rig.local.Calls()
		w := rig.do("GET", path, nil, nil)
		if w.Code == 200 || strings.Contains(w.Body.String(), "local-web") || rig.local.Calls() != calls {
			t.Errorf("%s signed out: %d, engine asked %d times: %s", path, w.Code, rig.local.Calls()-calls, w.Body)
		}
	}
}

// A stack's page and a list of stacks ask a host for its containers once, and a
// scrape not at all, with Brine's own agent and without.
func TestStackPagesAndAScrapeCountOfReads(t *testing.T) {
	t.Parallel()
	for _, ownAgent := range []bool{false, true} {
		rig, st := quietRig(t)
		rig.local.Add(stackContainer("app", "web", "running", "Up"))
		far := hosttest.NewEngine("ea", stackContainer("far", "web", "running", "Up"))
		id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, far)
		addStack(t, st, "app", "")
		addStack(t, st, "far", id)
		if ownAgent {
			shadow, _ := rig.pair("shadow", agentapi.Access_ACCESS_DEPLOY, rig.local)
			enableDeploys(t, rig.handler, hosttest.Requests(shadowLocal{rig.lab.Manager(), shadow}, hostdeploy.NewStore(t.TempDir())), true)
		}
		rig.handler.Metrics = true
		count := func(path string) (here, there int) {
			l, f := rig.local.Calls(), far.Calls()
			if path == "scrape" {
				rig.handler.metrics.collectMetrics("v1", time.Now())
			} else if w := rig.get(path); w.Code != 200 {
				t.Fatalf("%s: %d %s", path, w.Code, w.Body)
			}
			return rig.local.Calls() - l, far.Calls() - f
		}
		// Without deploys a paired host's stack is not read for its own page; the
		// Dashboard with them reads this machine a second time for its host's row.
		far1, dashboard := 0, 1
		if ownAgent {
			far1, dashboard = 1, 2
		}
		for _, tc := range []struct {
			path        string
			here, there int
		}{
			{"/stacks/local/app", 1, 0},
			{"/web/stacks/local/app/containers", 1, 0},
			{"/stacks/alpha/far", 0, far1},
			{"/web/stacks/alpha/far/containers", 0, far1},
			{"/web/stacks", 1, 1},
			{"/web/dashboard", dashboard, 1},
			{"scrape", 0, 0},
		} {
			if here, there := count(tc.path); here != tc.here || there != tc.there {
				t.Errorf("own agent %v, %s: asked this machine %d times and the host %d, want %d and %d", ownAgent, tc.path, here, there, tc.here, tc.there)
			}
		}
	}
}
