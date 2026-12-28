package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostengine"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

func running(name string) engine.ContainerInfo {
	return engine.ContainerInfo{Name: name, Image: "nginx:1", State: "running", Status: "Up 2 hours"}
}

func managedContainer(name string) engine.ContainerInfo {
	c := running(name)
	c.Labels = map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": "db"}
	return c
}

// groupsRig is the hosts rig with an engine of its own for this host.
type groupsRig struct {
	*hostsRig
	local   *hosttest.Engine
	session map[string]string
}

func newGroupsRig(t *testing.T, version ...string) *groupsRig {
	t.Helper()
	rig := newHostsRig(t, true, version...)
	local := hosttest.NewEngine("local-engine", running("local-web"))
	rig.handler.Agent = hosttest.Local(t, agent.NewLocalAgent(local, nil), rig.handler.Stacks, t.TempDir())
	return &groupsRig{hostsRig: rig, local: local, session: rig.session()}
}

// pair adds a host that serves these containers. The agent is the real one.
func (r *groupsRig) pair(name string, access agentapi.Access, eng *hosttest.Engine, configure ...func(*hosttest.Service)) (id string, agent *hosttest.Agent) {
	r.t.Helper()
	svc := service(engineID("eng-"+name), false)
	svc.Engine = eng
	for _, c := range configure {
		c(svc)
	}
	agentHandle, err := r.lab.Pair(name, access, svc)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, h := range r.lab.Manager().List() {
		if h.Name == name {
			return h.ID, agentHandle
		}
	}
	r.t.Fatalf("host %s is not listed", name)
	return "", nil
}

func (r *groupsRig) get(path string) *httptest.ResponseRecorder {
	return r.do("GET", path, r.session, nil)
}

func (r *groupsRig) post(path string, form url.Values) *httptest.ResponseRecorder {
	return r.do("POST", path, r.session, form)
}

func TestContainersPageIsUnchangedWithoutPairedHosts(t *testing.T) {
	t.Parallel()
	// No hosts directory at all.
	h := newHandler(t, Deps{Agent: agent.NewLocalAgent(hosttest.NewEngine("e"), nil)})
	w := httptest.NewRecorder()
	h.containers.containerList(w, httptest.NewRequest("GET", "/containers", nil))
	body := w.Body.String()
	if !strings.Contains(body, `id="containers-body"`) || strings.Contains(body, "data-host-group") || strings.Contains(body, "ui-host-select") || strings.Contains(body, "containers-groups") {
		t.Errorf("hosts off: the page changed: %.300s", body)
	}

	// Hosts on, none paired.
	rig := newGroupsRig(t)
	page := rig.get("/containers").Body.String()
	if !strings.Contains(page, `id="containers-body"`) || strings.Contains(page, "data-host-group") || strings.Contains(page, "ui-host-select") {
		t.Errorf("no paired hosts: the page changed")
	}
	// The detail page of this host's containers has no host in it.
	detail := rig.get("/containers/" + hosttest.ContainerID("local-web")).Body.String()
	if strings.Contains(detail, "host-action-notice") || strings.Contains(detail, "console-remote-note") {
		t.Errorf("this host's detail page changed")
	}
}

func TestContainersPageGroupsByHost(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	a, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("ea", running("a-web")))
	b, _ := rig.pair("beta", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("eb", running("b-web")))

	page := rig.get("/containers").Body.String()
	iLocal, iA, iB := strings.Index(page, `data-host-group="local"`), strings.Index(page, `data-host-group="`+a+`"`), strings.Index(page, `data-host-group="`+b+`"`)
	if iLocal < 0 || iA < iLocal || iB < iA {
		t.Fatalf("groups are not this host, alpha, beta: %d %d %d", iLocal, iA, iB)
	}
	if !strings.Contains(page, "synthetic") || strings.Contains(page, "<th>Host</th>") {
		t.Error("Brine's own host is not named, or there is a Host column")
	}
	// Every group is a skeleton: the page reads nobody.
	if strings.Count(page, `data-host-state="loading"`) != 3 {
		t.Errorf("groups are not skeletons: %s", page)
	}

	// ?host= shows only that host.
	only := rig.get("/containers?host=" + b).Body.String()
	if strings.Contains(only, `data-host-group="local"`) || strings.Contains(only, `data-host-group="`+a+`"`) || !strings.Contains(only, `data-host-group="`+b+`"`) {
		t.Errorf("?host= did not narrow the page")
	}
	if !strings.Contains(only, `host=`+b+`" aria-current="true"`) || strings.Contains(only, `host=`+a+`" aria-current="true"`) {
		t.Errorf("the host switch does not show the choice")
	}
	if w := rig.get("/containers?host=local"); strings.Contains(w.Body.String(), `data-host-group="`+a+`"`) || !strings.Contains(w.Body.String(), `data-host-group="local"`) {
		t.Error("?host=local")
	}
	if w := rig.get("/containers?host=nope"); w.Code != http.StatusNotFound {
		t.Errorf("unknown host: %d", w.Code)
	}
	if rig.local.Lists() != 0 {
		t.Error("the page read this host")
	}
}

func TestGroupPartialStates(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e1", running("web"), managedContainer("db"))
	id, agentHandle := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	group := func() string {
		w := rig.get("/web/host-groups/" + id)
		if w.Code != http.StatusOK {
			t.Fatalf("group: %d %s", w.Code, w.Body)
		}
		return w.Body.String()
	}

	rows := group()
	for _, want := range []string{`data-host-state="rows"`, ">2</span>", "web", "db", `href="/hosts/` + id + `/containers/`} {
		if !strings.Contains(rows, want) {
			t.Errorf("rows: missing %q in %s", want, rows)
		}
	}
	if strings.Contains(rows, "Read-only") || strings.Contains(rows, "load, inventory-refresh") || strings.Contains(rows, "hx-post") {
		t.Errorf("rows: %s", rows)
	}
	if page := rig.detail(id, hosttest.ContainerID("db")); !strings.Contains(page, "Emergency stop") {
		t.Errorf("a managed container's page: %s", page)
	}

	// A later read fails: the last rows stay, dimmed, and say since when.
	eng.SetDown(true)
	stale := group()
	for _, want := range []string{`data-host-state="stale"`, "Not refreshed since", "ui-host-group-dim", "web"} {
		if !strings.Contains(stale, want) {
			t.Errorf("stale: missing %q in %s", want, stale)
		}
	}
	eng.SetDown(false)

	// The engine answers with another identity.
	rig.handler.fleet.engines.known[id] = "eng-before"
	changed := group()
	if !strings.Contains(changed, `data-host-state="changed"`) || !strings.Contains(changed, "Engine changed, reading again") || strings.Contains(changed, ">web<") || !strings.Contains(changed, "load delay") {
		t.Errorf("changed: %s", changed)
	}
	if again := group(); !strings.Contains(again, `data-host-state="rows"`) {
		t.Errorf("after the change the rows come back: %s", again)
	}

	// Slow: the read gives up at its own deadline, not the action's.
	rig.handler.fleet.engines.timeout = 100 * time.Millisecond
	eng2 := hosttest.NewEngine("e2", running("slow"))
	eng2.SetListDelay(2 * time.Second)
	slow, _ := rig.pair("slow", agentapi.Access_ACCESS_DEPLOY, eng2)
	start := time.Now()
	w := rig.get("/web/host-groups/" + slow)
	if !strings.Contains(w.Body.String(), `data-host-state="timeout"`) || !strings.Contains(w.Body.String(), "Nothing came back in") || !strings.Contains(w.Body.String(), "Retry") || !strings.Contains(w.Body.String(), `data-tip="Unknown"`) {
		t.Errorf("timeout: %s", w.Body)
	}
	if time.Since(start) > time.Second {
		t.Errorf("the read waited %s", time.Since(start))
	}
	rig.handler.fleet.engines.timeout = hostReadTimeout

	// Disconnected: said in words, with a dash for the count.
	agentHandle.Stop()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if h, _ := rig.lab.Manager().Get(id); !h.Connected {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	off := group()
	for _, want := range []string{`data-host-state="disconnected"`, "Not connected", "Last seen", "ui-alert-unknown"} {
		if !strings.Contains(off, want) {
			t.Errorf("disconnected: missing %q in %s", want, off)
		}
	}
	if strings.Contains(off, "ui-host-group-count") || strings.Contains(off, "<table") {
		t.Errorf("disconnected shows a count of 0 or rows: %s", off)
	}
}

func TestGroupStatesWithoutAnEngineOrASighting(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	noEngine, _ := rig.pair("noeng", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("e"), func(s *hosttest.Service) { s.Description.Engine = nil })
	w := rig.get("/web/host-groups/" + noEngine)
	if !strings.Contains(w.Body.String(), `data-host-state="unavailable"`) || !strings.Contains(w.Body.String(), "Engine unavailable") || strings.Contains(w.Body.String(), "<table") {
		t.Errorf("no engine id: %s", w.Body)
	}
	ro, _ := rig.pair("ro", agentapi.Access_ACCESS_READ_ONLY, hosttest.NewEngine("e3", running("web")))
	if page := rig.detail(ro, hosttest.ContainerID("web")); !strings.Contains(page, "aria-disabled=\"true\"") || !strings.Contains(page, "To allow changes, open Hosts") {
		t.Errorf("read-only page: %s", page)
	}

	// The engine itself reports it is down.
	down := hosttest.NewEngine("e4", running("web"))
	down.SetDown(true)
	id, _ := rig.pair("down", agentapi.Access_ACCESS_DEPLOY, down)
	if g := rig.get("/web/host-groups/" + id).Body.String(); !strings.Contains(g, `data-host-state="unavailable"`) {
		t.Errorf("engine down: %s", g)
	}

	// Never seen since Brine restarted.
	seen, agentHandle := rig.pair("seen", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("e5"))
	agentHandle.Stop()
	testutil.OK(t, rig.lab.Restart())
	rig.handler.fleet = rig.handler.hosts.newHostsAccess(rig.lab.Manager(), rig.lab.Manager())
	if g := rig.get("/web/host-groups/" + seen).Body.String(); !strings.Contains(g, "Not seen since Brine started") || strings.Contains(g, "ui-host-group-count") {
		t.Errorf("never seen: %s", g)
	}
	if w := rig.get("/web/host-groups/not-a-host"); w.Code != http.StatusNotFound {
		t.Errorf("unknown host: %d", w.Code)
	}
	if g := rig.get("/web/host-groups/local").Body.String(); !strings.Contains(g, "local-web") || strings.Contains(g, "hx-post") || !strings.Contains(g, `href="/containers/`+hosttest.ContainerID("local-web")+`"`) {
		t.Errorf("this host's group: %s", g)
	}
}

// Not parallel: a change that another test makes ends the sharing of a read.
func TestOneReadAtATimeForAHost(t *testing.T) {
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", running("web"))
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	// The host answers only once all six wait for it, however late the last one
	// comes.
	engines := rig.handler.fleet.engines
	engines.timeout = time.Minute
	var waiting atomic.Int32
	all := make(chan struct{})
	engines.waiting = func() {
		if waiting.Add(1) == 6 {
			close(all)
		}
	}
	eng.OnList = func() {
		select {
		case <-all:
		case <-time.After(30 * time.Second):
			t.Errorf("%d of six requests waited for the read", waiting.Load())
		}
	}
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if w := rig.get("/web/host-groups/" + id); !strings.Contains(w.Body.String(), `data-host-state="rows"`) {
				t.Errorf("group: %s", w.Body)
			}
		})
	}
	wg.Wait()
	if n := eng.Lists(); n != 1 {
		t.Errorf("six requests made %d reads", n)
	}
}

func TestGroupDeniesWhoIsNotTheOwner(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("e", running("web")))
	for _, p := range []string{"/web/host-groups/" + id, "/hosts/" + id + "/containers/x", "/web/hosts/" + id + "/containers/x/logs"} {
		// A page goes to sign-in; a partial is asked as the page asks for it.
		if w := rig.do("GET", p, map[string]string{"HX-Request": "true"}, nil); w.Code != http.StatusUnauthorized {
			t.Errorf("anonymous %s: %d", p, w.Code)
		}
		if w := rig.do("GET", p, nil, nil); w.Code != http.StatusFound || w.Body.Len() > 0 && strings.Contains(w.Body.String(), "data-host-group") {
			t.Errorf("anonymous page %s: %d", p, w.Code)
		}
	}
	// Without hosts the routes are not there.
	rig.handler.fleet = nil
	if w := rig.get("/web/host-groups/" + id); w.Code != http.StatusNotFound {
		t.Errorf("hosts off: %d", w.Code)
	}
}

// ---------------------------------------------------------------- changes

// detail is a paired host's container page, where its actions are.
func (r *groupsRig) detail(id, container string) string {
	return r.get("/hosts/" + id + "/containers/" + container).Body.String()
}

func action(id, container, verb string) string {
	return "/web/hosts/" + id + "/containers/" + container + "/" + verb
}

func TestRemoteChangeDenials(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", running("web"))
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	web := hosttest.ContainerID("web")
	for _, verb := range []string{"start", "stop", "restart"} {
		p := action(id, web, verb)
		if w := rig.do("POST", p, nil, nil); w.Code != http.StatusUnauthorized {
			t.Errorf("%s anonymous: %d", verb, w.Code)
		}
		if w := rig.do("POST", p, map[string]string{"Cookie": rig.session["Cookie"]}, nil); w.Code != http.StatusForbidden {
			t.Errorf("%s no CSRF: %d", verb, w.Code)
		}
		if w := rig.do("POST", p, hostsBearer(), nil); w.Code != http.StatusForbidden {
			t.Errorf("%s API token: %d", verb, w.Code)
		}
		if w := rig.do("GET", p, rig.session, nil); w.Code == http.StatusOK {
			t.Errorf("%s by GET: %d", verb, w.Code)
		}
	}
	if len(eng.Changes()) != 0 {
		t.Fatalf("a refused request changed something: %v", eng.Changes())
	}
	rig.handler.fleet = nil
	if w := rig.post(action(id, web, "stop"), nil); w.Code != http.StatusNotFound {
		t.Errorf("hosts off: %d", w.Code)
	}
}

func TestRemoteChangeStopsAndStarts(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", running("web"))
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	web := hosttest.ContainerID("web")

	w := rig.post(action(id, web, "stop")+"?view=state", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Exited") || !strings.Contains(w.Body.String(), `id="container-status"`) {
		t.Fatalf("stop: %d %s", w.Code, w.Body)
	}
	if !strings.Contains(w.Header().Get("HX-Trigger"), `"text":""`) {
		t.Errorf("a change that worked left a notice: %s", w.Header().Get("HX-Trigger"))
	}
	w = rig.post(action(id, web, "start")+"?view=state", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Running") {
		t.Fatalf("start: %d %s", w.Code, w.Body)
	}
	if got := eng.Changes(); len(got) != 2 || got[0] != "stop "+web || got[1] != "start "+web {
		t.Errorf("changes: %v", got)
	}
	if w := rig.post(action(id, strings.Repeat("0", 64), "stop"), nil); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "Nothing was sent") {
		t.Errorf("missing container: %d %s", w.Code, w.Body)
	}
	if w := rig.post(action("nope", web, "stop"), nil); w.Code != http.StatusNotFound {
		t.Errorf("missing host: %d", w.Code)
	}
}

func TestRemoteChangeRefusedEarlyWhenReadOnlyOrUnknown(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", running("web"))
	id, _ := rig.pair("ro", agentapi.Access_ACCESS_READ_ONLY, eng)
	web := hosttest.ContainerID("web")
	w := rig.post(action(id, web, "stop"), nil)
	want := "ro's agent is read-only. To allow changes, open Hosts → ro → Change and run the new command with deploy access."
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), want) {
		t.Fatalf("read-only: %d %s", w.Code, w.Body)
	}
	if !strings.Contains(w.Header().Get("HX-Trigger"), "To allow changes") {
		t.Errorf("no notice: %s", w.Header().Get("HX-Trigger"))
	}
	if len(eng.Changes()) != 0 || eng.Lists() != 0 {
		t.Errorf("a refused change reached the agent: %v", eng.Changes())
	}

	// Access that was never reported is unknown, and unknown does not allow.
	rig.handler.fleet = rig.handler.hosts.newHostsAccess(unknownAccess{rig.lab.Manager()}, rig.lab.Manager())
	w = rig.post(action(id, web, "stop"), nil)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "Access unknown") || len(eng.Changes()) != 0 {
		t.Errorf("unknown access: %d %s %v", w.Code, w.Body, eng.Changes())
	}
	if g := rig.detail(id, web); !strings.Contains(g, "Access unknown") || !strings.Contains(g, `aria-disabled="true"`) {
		t.Errorf("unknown access page: %s", g)
	}
}

// unknownAccess is a directory whose hosts have not said what they allow.
type unknownAccess struct{ hosts.Directory }

func (u unknownAccess) Get(id string) (hosts.Host, bool) {
	h, ok := u.Directory.Get(id)
	if h.Description != nil {
		d := proto.Clone(h.Description).(*agentapi.DescribeResponse)
		d.Access = agentapi.Access_ACCESS_UNSPECIFIED
		h.Description = d
	}
	return h, ok
}

// thinksDeploy is a directory that says deploy for a host that is read-only.
type thinksDeploy struct{ hosts.Directory }

func (u thinksDeploy) Get(id string) (hosts.Host, bool) {
	h, ok := u.Directory.Get(id)
	if h.Description != nil {
		d := proto.Clone(h.Description).(*agentapi.DescribeResponse)
		d.Access = agentapi.Access_ACCESS_DEPLOY
		h.Description = d
	}
	return h, ok
}

func TestAgentDecidesWhenBrineThoughtDeploy(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", running("web"))
	id, _ := rig.pair("ro", agentapi.Access_ACCESS_READ_ONLY, eng)
	rig.handler.fleet = rig.handler.hosts.newHostsAccess(thinksDeploy{rig.lab.Manager()}, rig.lab.Manager())
	w := rig.post(action(id, hosttest.ContainerID("web"), "restart"), nil)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "ro's agent is read-only. To allow changes") {
		t.Fatalf("agent refusal: %d %s", w.Code, w.Body)
	}
	if len(eng.Changes()) != 0 {
		t.Errorf("changes: %v", eng.Changes())
	}
}

type logCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *logCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}
func (c *logCapture) String() string { c.mu.Lock(); defer c.mu.Unlock(); return c.buf.String() }

func TestManagedContainersOnAHost(t *testing.T) {
	var logs logCapture
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(previous)

	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", managedContainer("db"))
	stopped := managedContainer("old")
	stopped.State, stopped.Status = "exited", "Exited (0) 1 hour ago"
	eng.Add(stopped)
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	db, old := hosttest.ContainerID("db"), hosttest.ContainerID("old")

	restart, start := rig.detail(id, db), rig.detail(id, old)
	if !strings.Contains(restart, ">"+textManaged+"<") || !strings.Contains(restart, "Emergency stop") || strings.Contains(restart, `hx-post="/web/hosts/`+id+`/containers/`+db+`/restart?`) ||
		!strings.Contains(start, ">"+textManaged+"<") || strings.Contains(start, `hx-post="/web/hosts/`+id+`/containers/`+old+`/start?`) {
		t.Errorf("managed pages: %s %s", restart, start)
	}

	for _, tc := range []struct {
		verb, container string
	}{{"start", old}, {"restart", db}, {"stop", db}} {
		w := rig.post(action(id, tc.container, tc.verb), nil)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), textManaged) {
			t.Errorf("%s: %d %s", tc.verb, w.Code, w.Body)
		}
	}
	if len(eng.Changes()) != 0 {
		t.Fatalf("a managed container changed: %v", eng.Changes())
	}

	w := rig.post(action(id, db, "stop"), url.Values{"emergency": {"1"}})
	if w.Code != http.StatusOK || len(eng.Changes()) != 1 {
		t.Fatalf("emergency stop: %d %s %v", w.Code, w.Body, eng.Changes())
	}
	for _, want := range []string{"emergency stop of Dill-managed container bypasses Dill", "stack=app", "service=db", "host=" + id} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("no warning with %q: %s", want, logs.String())
		}
	}
}

func TestTheAgentsOwnContainerIsNotStoppedFromHere(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", running("brine-agent"), running("web"))
	self := hosttest.ContainerID("brine-agent")
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng, func(s *hosttest.Service) { s.Self = self })
	for _, verb := range []string{"stop", "restart"} {
		w := rig.post(action(id, self, verb), nil)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), textSelf) {
			t.Errorf("%s: %d %s", verb, w.Code, w.Body)
		}
	}
	if len(eng.Changes()) != 0 {
		t.Errorf("changes: %v", eng.Changes())
	}
	// Neither is offered for it, and both are for another container.
	base := "/web/hosts/" + id + "/containers/"
	other := hosttest.ContainerID("web")
	detail, web := rig.detail(id, self), rig.detail(id, other)
	for _, verb := range []string{"/stop", "/restart"} {
		if strings.Contains(detail, base+self+verb) || !strings.Contains(web, base+other+verb) {
			t.Errorf("%s offered wrongly", verb)
		}
	}
}

func TestAChangeThatRunsLongerThanTheReadDeadlineStillSucceeds(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	rig.handler.fleet.engines.timeout = 100 * time.Millisecond
	eng := hosttest.NewEngine("e", running("web"))
	eng.ChangeDelay = 400 * time.Millisecond
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	w := rig.post(action(id, hosttest.ContainerID("web"), "stop")+"?view=state", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Exited") {
		t.Fatalf("a slow change: %d %s", w.Code, w.Body)
	}
}

func TestAChangeWhoseDeadlinePassesIsUnknownAndReadAgain(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", running("web"))
	eng.ChangeDelay = 500 * time.Millisecond
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, "POST", action(id, hosttest.ContainerID("web"), "stop")+"?view=state", nil)
	for k, v := range rig.session {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	rig.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("HX-Trigger"), "The result is unknown; the container was read again.") || !strings.Contains(w.Body.String(), `id="container-status"`) {
		t.Fatalf("deadline: %d %s %s", w.Code, w.Header().Get("HX-Trigger"), w.Body)
	}
	// Nothing asked again, and the agent finished what it was asked.
	time.Sleep(700 * time.Millisecond)
	if got := eng.Changes(); len(got) != 1 {
		t.Errorf("changes: %v", got)
	}
}

func TestAChangeWhoseConnectionDropsIsUnknownAndNeverRetried(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", running("web"))
	id, agentHandle := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	eng.OnChange = func(string, string) { go agentHandle.Stop(); time.Sleep(300 * time.Millisecond) }
	w := rig.post(action(id, hosttest.ContainerID("web"), "stop"), nil)
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Header().Get("HX-Trigger"), "The result is unknown; the container could not be read.") {
		t.Fatalf("dropped: %d %s %s", w.Code, w.Header().Get("HX-Trigger"), w.Body)
	}
	time.Sleep(300 * time.Millisecond)
	if n := len(eng.Changes()); n > 1 {
		t.Errorf("the change was sent %d times", n)
	}
}

func TestChangeFailureTexts(t *testing.T) {
	t.Parallel()
	host := hosts.Host{Name: "alpha"}
	plain := &engine.ContainerInfo{}
	managed := &engine.ContainerInfo{Stack: "app"}
	for _, tc := range []struct {
		name string
		c    *engine.ContainerInfo
		verb string
		err  error
		want string // "" means unknown
	}{
		{"unrecognised", plain, "stop", context.Canceled, ""},
	} {
		_, _, text, unknown := changeFailure(host, tc.c, tc.verb, false, tc.err)
		if unknown != (tc.want == "") || !strings.Contains(text, tc.want) {
			t.Errorf("%s: %q unknown=%t", tc.name, text, unknown)
		}
	}
	if _, _, text, _ := changeFailure(host, managed, "start", false, cerrdefs.ErrNotImplemented); text != textManaged {
		t.Errorf("managed: %q", text)
	}
}

// ---------------------------------------------------------------- detail

func TestRemoteContainerDetail(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", running("web"), managedContainer("db"))
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	web, db := hosttest.ContainerID("web"), hosttest.ContainerID("db")

	w := rig.get("/hosts/" + id + "/containers/" + web)
	body := html.UnescapeString(strings.ReplaceAll(w.Body.String(), `\/`, "/"))
	for _, want := range []string{
		`id="console-remote-note"`, `aria-label="Breadcrumb"`, `href="/containers?host=` + id + `"`, ">alpha<",
		`hx-post="/web/hosts/` + id + `/containers/` + web + `/stop?view=state"`, `hx-post="/web/hosts/` + id + `/containers/` + web + `/restart?view=state"`,
		`data-log-url="/web/hosts/` + id + `/containers/` + web + `/logs"`, "/web/hosts/" + id + "/containers/" + web + "/metrics", "host-action-notice",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("detail: missing %q", want)
		}
	}
	if w.Code != http.StatusOK || strings.Contains(body, "data-console-open") || strings.Contains(body, `"/web/containers/`) {
		t.Errorf("detail: %d, a local path or console is on a remote page", w.Code)
	}
	managed := rig.get("/hosts/" + id + "/containers/" + db).Body.String()
	if !strings.Contains(managed, "Emergency stop") || !strings.Contains(managed, `aria-disabled="true"`) || !strings.Contains(managed, textManaged) || strings.Contains(managed, `/restart?view=state"`) {
		t.Errorf("managed detail: %s", managed)
	}
	if w := rig.get("/hosts/" + id + "/containers/" + strings.Repeat("0", 64)); w.Code != http.StatusNotFound {
		t.Errorf("missing container: %d", w.Code)
	}
	if w := rig.get("/hosts/nope/containers/" + web); w.Code != http.StatusNotFound {
		t.Errorf("missing host: %d", w.Code)
	}
	// This host's page keeps its routes.
	if local := rig.get("/containers/" + hosttest.ContainerID("local-web")).Body.String(); !strings.Contains(local, "/web/containers/"+hosttest.ContainerID("local-web")+"/stop") {
		t.Error("this host's detail changed")
	}
}

func TestRemoteDetailOfAReadOnlyHost(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	id, _ := rig.pair("ro", agentapi.Access_ACCESS_READ_ONLY, hosttest.NewEngine("e", running("web")))
	body := html.UnescapeString(rig.get("/hosts/" + id + "/containers/" + hosttest.ContainerID("web")).Body.String())
	if strings.Contains(body, "hx-post=\"/web/hosts") || strings.Count(body, `aria-disabled="true"`) != 3 || !strings.Contains(body, "ro's agent is read-only. To allow changes, open Hosts → ro → Change and run the new command with deploy access.") {
		t.Errorf("read-only detail: %s", body)
	}
}

func TestRemoteLogsAndMetrics(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", running("web"))
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	web := hosttest.ContainerID("web")
	logs := "/web/hosts/" + id + "/containers/" + web + "/logs"
	w := rig.get(logs + "?tail=500&follow=0")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "synthetic log line 1 from web") || !strings.Contains(w.Body.String(), "event: done") {
		t.Fatalf("logs: %d %s", w.Code, w.Body)
	}
	rig.get(logs + "?follow=0")
	for _, bad := range []string{"?tail=0", "?tail=1001", "?tail=-1", "?tail=x"} {
		if w := rig.get(logs + bad); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	for _, tail := range eng.LogTails() {
		if tail < 1 || tail > 1000 {
			t.Errorf("the agent was asked for a tail of %d", tail)
		}
	}
	if got := eng.LogTails(); len(got) != 2 || got[0] != 500 || got[1] != 100 {
		t.Errorf("tails: %v", got)
	}
	if w := rig.get("/web/hosts/nope/containers/" + web + "/logs"); w.Code != http.StatusNotFound {
		t.Errorf("logs of a missing host: %d", w.Code)
	}

	m := rig.get("/web/hosts/" + id + "/containers/" + web + "/metrics")
	if m.Code != http.StatusOK || !strings.Contains(m.Body.String(), "No metrics from the engine") && !strings.Contains(m.Body.String(), "%") {
		t.Errorf("metrics: %d %s", m.Code, m.Body)
	}
}

func TestTimeoutTextIsWholeSeconds(t *testing.T) {
	t.Parallel()
	for d, want := range map[time.Duration]string{5 * time.Second: "5 s", 10 * time.Second: "10 s", time.Minute: "60 s"} {
		if got := timeoutText(d); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}

// deadlineEngine answers every inspect with the status gRPC gives when its own
// deadline passes first, which is not context.DeadlineExceeded.
type deadlineEngine struct{ engine.Engine }

func (deadlineEngine) InspectContainer(context.Context, string) (*engine.ContainerInfo, error) {
	return nil, status.Error(codes.DeadlineExceeded, "context deadline exceeded")
}

func TestDetailTimeoutIsAnswerNotReadFailureWhateverSideNoticedFirst(t *testing.T) {
	t.Parallel()
	if !hostengine.TimedOut(status.Error(codes.DeadlineExceeded, "x")) || !hostengine.TimedOut(context.DeadlineExceeded) || hostengine.TimedOut(errors.New("x")) || hostengine.TimedOut(status.Error(codes.Unavailable, "x")) {
		t.Fatal("TimedOut does not classify both deadlines")
	}
	for _, d := range []time.Duration{5 * time.Second, 10 * time.Second, time.Minute} {
		rig := newGroupsRig(t)
		id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("e", running("web")))
		rig.handler.fleet.engines.timeout = d
		rig.handler.fleet.engines.open = func(string) engine.Engine { return deadlineEngine{} }
		w := rig.get("/hosts/" + id + "/containers/" + hosttest.ContainerID("web"))
		want := "alpha didn't answer in " + strconv.Itoa(int(d/time.Second)) + " s."
		if w.Code != http.StatusGatewayTimeout || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%v: %d %q, want %q", d, w.Code, w.Body, want)
		}
	}
}

func TestNoticeHeaderIsASCIIAndRoundTrips(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"open Hosts → nas → Change", "nås-ü host", "rocket 🚀 <b>&</b>", "plain"} {
		w := httptest.NewRecorder()
		setNotice(w, hostNotice{Title: text, Text: text, Tone: "warn"})
		raw := w.Header().Get("HX-Trigger")
		for i := 0; i < len(raw); i++ {
			if raw[i] >= 0x80 || raw[i] < 0x20 {
				t.Fatalf("%q: header byte %#x is not printable ASCII: %s", text, raw[i], raw)
			}
		}
		var got map[string]hostNotice
		testutil.OK(t, json.Unmarshal([]byte(raw), &got))
		if n := got["brine-host-notice"]; n.Title != text || n.Text != text || n.Tone != "warn" {
			t.Errorf("round trip of %q: %+v", text, n)
		}
	}
}

// lateEngine answers that its engine is not answering, but only once the
// read's deadline has passed, as an agent that sees the propagated deadline
// first does. The order is forced: no timing is involved.
type lateEngine struct{ engine.Engine }

func (lateEngine) late(ctx context.Context) error {
	<-ctx.Done()
	return agentapi.NewError(agentapi.ReasonEngineUnavailable, "the container engine is not answering")
}
func (e lateEngine) ListContainers(ctx context.Context) ([]engine.ContainerInfo, error) {
	return nil, e.late(ctx)
}
func (e lateEngine) ListImages(ctx context.Context) ([]engine.ImageInfo, error) {
	return nil, e.late(ctx)
}
func (e lateEngine) InspectContainer(ctx context.Context, _ string) (*engine.ContainerInfo, error) {
	return nil, e.late(ctx)
}

func TestASlowEngineIsATimeoutNotADownEngine(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	id, _ := rig.pair("slow", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("e", running("web")))
	rig.handler.fleet.engines.timeout = 50 * time.Millisecond
	rig.handler.fleet.engines.open = func(string) engine.Engine { return lateEngine{} }

	if body := rig.get("/web/host-groups/" + id).Body.String(); !strings.Contains(body, `data-host-state="timeout"`) {
		t.Errorf("group: %s", body)
	}
	host, _ := rig.handler.fleet.dir.Get(id)
	if _, err := rig.handler.fleet.engines.readWithin(context.Background(), host.ID, kindContainers, attentionReread); readState(err) != groupTimeout {
		t.Errorf("dashboard read: %q", readState(err))
	}
	w := rig.get("/hosts/" + id + "/containers/" + hosttest.ContainerID("web"))
	if w.Code != http.StatusGatewayTimeout || !strings.Contains(w.Body.String(), "slow didn't answer in") {
		t.Errorf("detail: %d %s", w.Code, w.Body)
	}

	// An engine that is down in time is still reported as down.
	rig.handler.fleet.engines.open = func(string) engine.Engine { return downEngine{} }
	rig.handler.fleet.engines.last = map[string]*hostRead{}
	if body := rig.get("/web/host-groups/" + id).Body.String(); !strings.Contains(body, `data-host-state="unavailable"`) {
		t.Errorf("down group: %s", body)
	}
}

type downEngine struct{ engine.Engine }

func (downEngine) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	return nil, agentapi.NewError(agentapi.ReasonEngineUnavailable, "the container engine is not answering")
}

// An engine replaced behind a host shows nothing read of the old one, also on a
// group nobody had viewed before the replacement.
func TestAReplacedEnginesRowsAreNotShownAsOutOfDate(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", running("old-web"))
	var svc *hosttest.Service
	id, agentHandle := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng, func(s *hosttest.Service) { svc = s })
	// Read in the background, so no group of the host has been viewed.
	watch := rig.handler.HostWatcher(nil)
	watch.Pass(t.Context())
	watch.Wait()

	agentHandle.Stop()
	svc.Description.Engine.Id = "replaced"
	testutil.OK(t, agentHandle.Reconnect(rig.lab.Manager(), "alpha"))
	if host, _ := rig.handler.fleet.dir.Get(id); host.Description.GetEngine().GetId() != "replaced" {
		t.Fatalf("engine: %q", host.Description.GetEngine().GetId())
	}
	eng.SetDown(true)
	body := rig.get("/web/host-groups/" + id).Body.String()
	if strings.Contains(body, "old-web") || !strings.Contains(body, `data-host-state="unavailable"`) {
		t.Errorf("the replaced engine's rows are shown: %s", body)
	}
}
