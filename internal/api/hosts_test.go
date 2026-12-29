package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"google.golang.org/protobuf/proto"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

const hostsAPIToken = "synthetic-hosts-api-token"

type hostsAPIRig struct {
	stacks *store.FSStore
	t      *testing.T
	router http.Handler
	lab    *hosttest.Lab
	local  *hosttest.Engine
	api    *API
	authn  *auth.Authenticator
	fake   *deployRig
}

func newHostsAPIRig(t *testing.T, enable bool) *hostsAPIRig {
	return newHostsAPIRigWith(t, enable, nil)
}

// newHostsAPIRigWithStore is the rig with a stack store, hosts on.
func newHostsAPIRigWithStore(t *testing.T) *hostsAPIRig {
	t.Helper()
	st := testutil.Stacks(t, "")
	return newHostsAPIRigWith(t, true, st)
}

func newHostsAPIRigWith(t *testing.T, enable bool, stacks *store.FSStore) *hostsAPIRig {
	t.Helper()
	authn := testutil.Auth(t, auth.Config{User: "admin", Password: "synthetic-password", APIToken: hostsAPIToken})
	lab, err := hosttest.NewLab(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lab.Close)
	local := hosttest.NewEngine("local-engine", apiRunning("local-web"))
	local.AddImage(engine.ImageInfo{Tags: []string{"local:1"}})
	r := chi.NewRouter()
	r.Use(authn.Middleware)
	if stacks == nil {
		stacks = testutil.Stacks(t, "")
	}
	fake := newDeployRig(t, stacks)
	d := Deps{Agent: agent.NewLocalAgent(local, nil), Stacks: stacks, Deploys: fake.service, Timeouts: httpx.Timeouts{Default: 10 * time.Second, Lifecycle: 10 * time.Second}, DeployTimeout: 10 * time.Second}
	if enable {
		d.Paired = lab.Manager()
	}
	return &hostsAPIRig{stacks: stacks, t: t, router: r, lab: lab, local: local, api: mount(t, r, d), fake: fake, authn: authn}
}

func apiRunning(name string) engine.ContainerInfo {
	return engine.ContainerInfo{Name: name, Image: "nginx:1", State: "running", Status: "Up 2 hours"}
}

// pair adds a synthetic host served by the real agent with this access.
func (r *hostsAPIRig) pair(name string, access agentapi.Access, eng *hosttest.Engine) (string, *hosttest.Agent) {
	r.t.Helper()
	svc := &hosttest.Service{Engine: eng, Description: &agentapi.DescribeResponse{
		AgentVersion: "1.2.3", DillVersion: "0.25.0",
		Engine: &agentapi.EngineInfo{Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER, Version: "27.4", Id: "eng-" + name},
	}}
	a, err := r.lab.Pair(name, access, svc)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, h := range r.lab.Manager().List() {
		if h.Name == name {
			return h.ID, a
		}
	}
	r.t.Fatalf("host %s is not listed", name)
	return "", nil
}

// session signs the owner in and returns the browser session's cookie and CSRF token.
func (r *hostsAPIRig) session(t *testing.T) (cookie, csrf string) {
	t.Helper()
	form := url.Values{"user": {"admin"}, "password": {"synthetic-password"}}
	req := httptest.NewRequest("POST", "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	r.authn.HandleLogin(w, req)
	cookies := w.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("login: %d", w.Code)
	}
	cookie = cookies[0].Name + "=" + cookies[0].Value
	probe := httptest.NewRequest("GET", "/", nil)
	probe.Header.Set("Cookie", cookie)
	r.authn.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, pr *http.Request) { csrf = r.authn.CSRFFor(pr) })).ServeHTTP(httptest.NewRecorder(), probe)
	if csrf == "" {
		t.Fatal("no CSRF token for the session")
	}
	return cookie, csrf
}

func (r *hostsAPIRig) do(method, path, body string, bearer bool) *httptest.ResponseRecorder {
	r.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer {
		req.Header.Set("Authorization", "Bearer "+hostsAPIToken)
	}
	w := httptest.NewRecorder()
	r.router.ServeHTTP(w, req)
	return w
}

func names(t *testing.T, w *httptest.ResponseRecorder) []string {
	t.Helper()
	var list []engine.ContainerInfo
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var out []string
	for _, c := range list {
		out = append(out, c.Name)
	}
	return out
}

// Without ?host= every route answers for Brine's own host, as before; with one,
// for that host.
func TestAPIReadsAPairedHostWhenNamed(t *testing.T) {
	t.Parallel()
	rig := newHostsAPIRig(t, true)
	eng := hosttest.NewEngine("e1", apiRunning("remote-web"))
	eng.AddImage(engine.ImageInfo{Tags: []string{"remote:1"}})
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)

	if got := names(t, rig.do("GET", "/api/containers", "", true)); len(got) != 1 || got[0] != "local-web" {
		t.Errorf("this host: %v", got)
	}
	if got := names(t, rig.do("GET", "/api/containers?host="+id, "", true)); len(got) != 1 || got[0] != "remote-web" {
		t.Errorf("paired host: %v", got)
	}
	w := rig.do("GET", "/api/containers/"+hosttest.ContainerID("remote-web")+"?host="+id, "", true)
	var c engine.ContainerInfo
	if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil || w.Code != 200 || c.Name != "remote-web" {
		t.Errorf("inspect: %d %s", w.Code, w.Body)
	}
	if w := rig.do("GET", "/api/containers/"+hosttest.ContainerID("nope")+"?host="+id, "", true); w.Code != http.StatusNotFound {
		t.Errorf("inspect missing: %d %s", w.Code, w.Body)
	}
	w = rig.do("GET", "/api/images?host="+id, "", true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "remote:1") || strings.Contains(w.Body.String(), "local:1") {
		t.Errorf("images: %d %s", w.Code, w.Body)
	}
	if w := rig.do("GET", "/api/images", "", true); !strings.Contains(w.Body.String(), "local:1") || strings.Contains(w.Body.String(), "remote:1") {
		t.Errorf("this host's images: %s", w.Body)
	}
	w = rig.do("GET", "/api/containers/"+hosttest.ContainerID("remote-web")+"/logs?host="+id+"&tail=5", "", true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "event: done\ndata: stream ended") {
		t.Errorf("logs: %d %s", w.Code, w.Body)
	}
	if tails := eng.LogTails(); len(tails) != 1 || tails[0] != 5 {
		t.Errorf("log tails: %v", tails)
	}
	if w := rig.do("GET", "/api/containers/x/logs?host="+id+"&tail=0", "", true); w.Code != http.StatusBadRequest {
		t.Errorf("tail 0: %d", w.Code)
	}

	for _, p := range []string{"/api/containers?host=nope", "/api/images?host=", "/api/containers?host=" + id + "&host=" + id} {
		if w := rig.do("GET", p, "", true); w.Code != http.StatusNotFound && w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
}

func TestAPIReadOfAPairedHostTimesOutAndSaysWhy(t *testing.T) {
	t.Parallel()
	rig := newHostsAPIRig(t, true)
	slow := hosttest.NewEngine("e1", apiRunning("web"))
	// It never answers, so only the read's deadline ends the wait.
	slow.SetListDelay(time.Hour)
	id, a := rig.pair("slow", agentapi.Access_ACCESS_DEPLOY, slow)
	open, timeout := rig.api.Fleet.Engine, rig.api.paired.timeout
	rig.api.paired.timeout, rig.api.Fleet.Timeout = 100*time.Millisecond, 100*time.Millisecond
	var given deadlineEngine
	rig.api.Fleet.Engine = func(id string) engine.Engine { given.Engine = open(id); return &given }
	if w := rig.do("GET", "/api/containers?host="+id, "", true); w.Code != http.StatusGatewayTimeout || !strings.Contains(w.Body.String(), "slow didn't answer in") {
		t.Errorf("slow: %d %s", w.Code, w.Body)
	}
	if !given.bounded || given.left > 100*time.Millisecond {
		t.Errorf("the read was given %s to answer, with a deadline: %v", given.left, given.bounded)
	}
	// What follows is not about the deadline: a busy machine needs more than that.
	rig.api.Fleet.Engine, rig.api.paired.timeout, rig.api.Fleet.Timeout = open, timeout, timeout
	slow.SetListDelay(0)
	slow.SetDown(true)
	if w := rig.do("GET", "/api/images?host="+id, "", true); w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "container engine is not answering") {
		t.Errorf("down: %d %s", w.Code, w.Body)
	}
	a.Stop()
	waitDisconnected(t, rig, id)
	if w := rig.do("GET", "/api/containers?host="+id, "", true); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "disconnected") {
		t.Errorf("disconnected: %d %s", w.Code, w.Body)
	}
}

// deadlineEngine notes how long a list of containers was given to answer.
type deadlineEngine struct {
	engine.Engine
	left    time.Duration
	bounded bool
}

func (e *deadlineEngine) ListContainers(ctx context.Context) ([]engine.ContainerInfo, error) {
	deadline, bounded := ctx.Deadline()
	e.left, e.bounded = time.Until(deadline), bounded
	return e.Engine.ListContainers(ctx)
}

func waitDisconnected(t *testing.T, rig *hostsAPIRig, id string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if h, _ := rig.lab.Manager().Get(id); !h.Connected {
			return
		}
	}
	t.Fatal("the host stayed connected")
}

func TestAPIChangesAPairedHostForTheOwnerToken(t *testing.T) {
	t.Parallel()
	rig := newHostsAPIRig(t, true)
	eng := hosttest.NewEngine("e1", apiRunning("web"))
	eng.AddImage(engine.ImageInfo{Tags: []string{"old:1"}})
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	web := hosttest.ContainerID("web")
	for _, tc := range []struct{ verb, status string }{{"stop", "stopped"}, {"start", "started"}, {"restart", "restarted"}} {
		w := rig.do("POST", "/api/containers/"+web+"/"+tc.verb+"?host="+id, "", true)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"`+tc.status+`"`) {
			t.Errorf("%s: %d %s", tc.verb, w.Code, w.Body)
		}
	}
	if got := strings.Join(eng.Changes(), ","); got != "stop "+web+",start "+web+",restart "+web {
		t.Errorf("changes: %s", got)
	}
	if got := rig.local.Changes(); len(got) != 0 {
		t.Errorf("this host was changed: %v", got)
	}
	w := rig.do("POST", "/api/images/pull?host="+id, `{"ref":"nginx:1"}`, true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "event: done") {
		t.Errorf("pull: %d %s", w.Code, w.Body)
	}
	if got := eng.Pulls(); len(got) != 1 || got[0] != "nginx:1" {
		t.Errorf("pulls: %v", got)
	}
	if w := rig.do("DELETE", "/api/images/"+hosttest.ImageID("old:1")+"?host="+id, "", true); w.Code != http.StatusNoContent {
		t.Errorf("remove: %d %s", w.Code, w.Body)
	}
	if got := eng.Removed(); len(got) != 1 {
		t.Errorf("removed: %v", got)
	}
	if w := rig.do("POST", "/api/containers/"+hosttest.ContainerID("nope")+"/stop?host="+id, "", true); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "nothing was sent") {
		t.Errorf("missing: %d %s", w.Code, w.Body)
	}
}

// accessDir reports a host's access as something other than what its agent has,
// so that the agent's own answer can be seen to decide.
type accessDir struct {
	hosts.Directory
	access agentapi.Access
}

func (d accessDir) Get(id string) (hosts.Host, bool) {
	h, ok := d.Directory.Get(id)
	if ok && h.Description != nil {
		desc := proto.Clone(h.Description).(*agentapi.DescribeResponse)
		desc.Access = d.access
		h.Description = desc
	}
	return h, ok
}

func TestAPIRefusesChangesThePagesRefuse(t *testing.T) {
	t.Parallel()
	rig := newHostsAPIRig(t, true)
	ro := hosttest.NewEngine("e1", apiRunning("web"))
	roID, _ := rig.pair("viewer", agentapi.Access_ACCESS_READ_ONLY, ro)
	deploy := hosttest.NewEngine("e2", apiRunning("web"))
	managed := apiRunning("db")
	managed.Labels = map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": "db"}
	deploy.Add(managed)
	depID, depAgent := rig.pair("deploy", agentapi.Access_ACCESS_DEPLOY, deploy)
	web, db := hosttest.ContainerID("web"), hosttest.ContainerID("db")

	changes := func(host, container string) []struct{ method, path, body string } {
		return []struct{ method, path, body string }{
			{"POST", "/api/containers/" + container + "/start?host=" + host, ""},
			{"POST", "/api/containers/" + container + "/stop?host=" + host, ""},
			{"POST", "/api/containers/" + container + "/restart?host=" + host, ""},
			{"POST", "/api/images/pull?host=" + host, `{"ref":"nginx:1"}`},
			{"DELETE", "/api/images/" + hosttest.ImageID("x:1") + "?host=" + host, ""},
		}
	}
	refused := func(name string, host, container string, want int, text string) {
		t.Helper()
		for _, c := range changes(host, container) {
			if w := rig.do(c.method, c.path, c.body, true); w.Code != want || !strings.Contains(w.Body.String(), text) {
				t.Errorf("%s %s %s: %d %s", name, c.method, c.path, w.Code, w.Body)
			}
		}
	}

	refused("read-only", roID, web, http.StatusForbidden, "read-only")
	if got := ro.Calls(); got != 0 {
		t.Errorf("a read-only host was called %d times", got)
	}

	// Brine thinks the host allows changes; its agent says no, and that decides.
	rig.api.paired.dir = accessDir{rig.lab.Manager(), agentapi.Access_ACCESS_DEPLOY}
	for _, c := range changes(roID, web)[:3] {
		if w := rig.do(c.method, c.path, c.body, true); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "read-only") {
			t.Errorf("agent decides, %s: %d %s", c.path, w.Code, w.Body)
		}
	}
	if got := ro.Changes(); len(got) != 0 {
		t.Errorf("a read-only agent changed %v", got)
	}

	rig.api.paired.dir = accessDir{rig.lab.Manager(), agentapi.Access_ACCESS_UNSPECIFIED}
	refused("unknown access", depID, web, http.StatusForbidden, "access is unknown")
	rig.api.paired.dir = rig.lab.Manager()

	for _, verb := range []string{"start", "stop", "restart"} {
		if w := rig.do("POST", "/api/containers/"+db+"/"+verb+"?host="+depID, "", true); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Managed by Dill") {
			t.Errorf("managed %s: %d %s", verb, w.Code, w.Body)
		}
	}
	if got := deploy.Changes(); len(got) != 0 {
		t.Errorf("a Dill-managed container was changed: %v", got)
	}
	if w := rig.do("POST", "/api/containers/"+db+"/stop?host="+depID+"&emergency=true", "", true); w.Code != 200 {
		t.Errorf("emergency stop: %d %s", w.Code, w.Body)
	}
	if got := deploy.Changes(); len(got) != 1 || got[0] != "stop "+db {
		t.Errorf("emergency stop changes: %v", got)
	}

	depAgent.Stop()
	waitDisconnected(t, rig, depID)
	refused("disconnected", depID, web, http.StatusServiceUnavailable, "disconnected")
}

// Only the owner names a host. Without authentication (development mode) the
// request is not the owner's and is refused before any host is read.
func TestAPIRefusesAHostToAnyoneButTheOwner(t *testing.T) {
	t.Parallel()
	local := hosttest.NewEngine("local", apiRunning("local-web"))
	r := chi.NewRouter()
	lab, err := hosttest.NewLab(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lab.Close)
	mount(t, r, Deps{Agent: agent.NewLocalAgent(local, nil), Paired: lab.Manager(), Timeouts: httpx.Timeouts{Default: 5 * time.Second, Lifecycle: 5 * time.Second}, DeployTimeout: 5 * time.Second})
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/containers?host=h"}, {"GET", "/api/containers/c?host=h"}, {"GET", "/api/containers/c/logs?host=h"},
		{"POST", "/api/containers/c/start?host=h"}, {"POST", "/api/containers/c/stop?host=h"}, {"POST", "/api/containers/c/restart?host=h"},
		{"GET", "/api/images?host=h"}, {"DELETE", "/api/images/i?host=h"},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s: %d", tc.method, tc.path, w.Code)
		}
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/api/images/pull?host=h", strings.NewReader(`{"ref":"nginx:1"}`)))
	if w.Code != http.StatusForbidden {
		t.Errorf("pull: %d", w.Code)
	}
	if local.Calls() != 0 || len(local.Changes()) != 0 {
		t.Error("this host's engine was used for a request that named another host")
	}
}

// With hosts off a named host is not found, and this host is never used instead.
func TestAPIHostIsNotFoundWhenHostsAreOff(t *testing.T) {
	t.Parallel()
	rig := newHostsAPIRig(t, false)
	for _, p := range []string{"/api/containers?host=h", "/api/images?host=h"} {
		if w := rig.do("GET", p, "", true); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d %s", p, w.Code, w.Body)
		}
	}
	if w := rig.do("POST", "/api/containers/"+hosttest.ContainerID("local-web")+"/stop?host=h", "", true); w.Code != http.StatusNotFound {
		t.Errorf("stop: %d", w.Code)
	}
	if len(rig.local.Changes()) != 0 {
		t.Error("this host was changed")
	}
}

// Nobody who is not signed in is given a list, and no engine is asked for them.
func TestAPIListsNeedSignIn(t *testing.T) {
	t.Parallel()
	rig := newHostsAPIRig(t, true)
	far := hosttest.NewEngine("e1", apiRunning("remote-web"))
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, far)
	for _, path := range []string{"/api/containers", "/api/containers?host=" + id, "/api/images", "/api/images?host=" + id,
		"/api/stacks/local/demo/containers", "/api/stacks/local/demo/containers/web/logs"} {
		if w := rig.do("GET", path, "", false); w.Code != http.StatusUnauthorized || strings.Contains(w.Body.String(), "-web") {
			t.Errorf("%s signed out: %d %s", path, w.Code, w.Body)
		}
	}
	if n := rig.local.Calls() + far.Calls(); n != 0 {
		t.Errorf("engines asked %d times", n)
	}
}

// Each list is read when it is asked for. A read that fails is answered as one,
// never with what was read before it.
func TestAPIListsAreNeverOfAnEarlierRead(t *testing.T) {
	t.Parallel()
	rig := newHostsAPIRig(t, true)
	far := hosttest.NewEngine("e1", apiRunning("remote-web"))
	far.AddImage(engine.ImageInfo{Tags: []string{"remote:1"}})
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, far)
	for _, tc := range []struct {
		path string
		eng  *hosttest.Engine
		code int
	}{
		{"/api/containers", rig.local, http.StatusInternalServerError},
		{"/api/images", rig.local, http.StatusInternalServerError},
		{"/api/containers?host=" + id, far, http.StatusBadGateway},
		{"/api/images?host=" + id, far, http.StatusBadGateway},
	} {
		calls := tc.eng.Calls()
		for range 2 {
			if w := rig.do("GET", tc.path, "", true); w.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", tc.path, w.Code, w.Body)
			}
		}
		if n := tc.eng.Calls() - calls; n != 2 {
			t.Errorf("%s twice asked the engine %d times", tc.path, n)
		}
		tc.eng.SetDown(true)
		if w := rig.do("GET", tc.path, "", true); w.Code != tc.code || strings.Contains(w.Body.String(), "-web") || strings.Contains(w.Body.String(), ":1") {
			t.Errorf("%s of a down engine: %d %s", tc.path, w.Code, w.Body)
		}
		tc.eng.SetDown(false)
	}
}

// restartingEngine is an engine that counts restarts apart from its list, as
// Docker does.
type restartingEngine struct{ *hosttest.Engine }

func (e restartingEngine) ReadRestartCounts(_ context.Context, list []engine.ContainerInfo) map[string]uint64 {
	out := map[string]uint64{}
	for _, c := range list {
		out[c.ID] = 3
	}
	return out
}

// This machine's lists say how often a container was restarted, as a paired
// host's do.
func TestAPIListsOfThisMachineSayRestartCounts(t *testing.T) {
	t.Parallel()
	c := apiRunning("demo-web")
	c.ID, c.Stack = "c1", "demo"
	router := chi.NewRouter()
	mount(t, router, Deps{Agent: agent.NewLocalAgent(restartingEngine{hosttest.NewEngine("local-engine", c)}, nil)})
	for _, path := range []string{"/api/containers", "/api/stacks/local/demo/containers"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"restart_count":3`) {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
}
