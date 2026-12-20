//go:build unix

package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
)

// serviceRig is a paired host with a managed stack "app" that Brine deploys to
// it, whose containers the host lists and whose deploys go to a fake host.
type serviceRig struct {
	*groupsRig
	id     string
	eng    *hosttest.Engine
	deploy *deployHost
	store  *store.FSStore
	web    string // the id of a running service container
	old    string // the id of a stopped one
}

func managedService(name, service string, labels map[string]string) engine.ContainerInfo {
	c := running(name)
	c.Stack = "app"
	c.Labels = map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": service}
	for k, v := range labels {
		c.Labels[k] = v
	}
	return c
}

func newServiceRig(t *testing.T, access agentapi.Access, actions []string) *serviceRig {
	t.Helper()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", managedService("app-web", "web", nil))
	stopped := managedService("app-old", "worker", nil)
	stopped.State, stopped.Status = "exited", "Exited (0) 1 hour ago"
	eng.Add(stopped)
	id, _ := rig.pair("alpha", access, eng)
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("app", "amends \"x\"\n"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHost("app", id); err != nil {
		t.Fatal(err)
	}
	dh := &deployHost{actions: actions}
	dir := &deployDir{host: dh, listed: []hosts.Host{{ID: id, Name: "alpha", Connected: true}}}
	rig.handler.store = st
	rig.handler.EnableHostDeploys(hostdeploy.New(dir, hostdeploy.NewStore(t.TempDir()), nil))
	return &serviceRig{groupsRig: rig, id: id, eng: eng, deploy: dh, store: st,
		web: hosttest.ContainerID("app-web"), old: hosttest.ContainerID("app-old")}
}

// A managed container on a paired host starts, stops and restarts through the
// host's agent for its one service, planned and applied as the stack's own
// actions are. The emergency stop still goes to the engine, and nothing else does.
func TestManagedContainerOnAHostGoesThroughTheAgent(t *testing.T) {
	r := newServiceRig(t, agentapi.Access_ACCESS_DEPLOY, allActions)
	group := r.get("/web/host-groups/" + r.id).Body.String()
	for _, want := range []string{
		`hx-post="/web/hosts/` + r.id + `/containers/` + r.web + `/restart"`,
		`hx-post="/web/hosts/` + r.id + `/containers/` + r.old + `/start"`,
		"Emergency stop",
	} {
		if !strings.Contains(group, want) {
			t.Fatalf("the group does not offer %q: %s", want, group)
		}
	}
	if strings.Contains(group, ">"+textManaged+"<") {
		t.Error("a container Brine can run says it is Dill's")
	}
	detail := r.get("/hosts/" + r.id + "/containers/" + r.web).Body.String()
	if !strings.Contains(detail, `/restart?view=state"`) || !strings.Contains(detail, "Emergency stop") {
		t.Errorf("the detail page: %s", detail)
	}

	for i, tc := range []struct{ verb, container string }{{"start", r.old}, {"stop", r.web}, {"restart", r.web}} {
		w := r.post(action(r.id, tc.container, tc.verb), nil)
		if w.Code != http.StatusOK || r.deploy.applies != i+1 {
			t.Fatalf("%s: %d %s applies=%d", tc.verb, w.Code, w.Body, r.deploy.applies)
		}
		req := r.deploy.planReqs[len(r.deploy.planReqs)-1].GetRequest()
		service := "web"
		if tc.container == r.old {
			service = "worker"
		}
		if req.GetAction().String() != "DEPLOY_ACTION_"+strings.ToUpper(tc.verb) || strings.Join(req.GetServices(), ",") != service || req.GetRecipe() == nil || req.GetStack() != "app" {
			t.Fatalf("%s sent as %v", tc.verb, req)
		}
	}
	if len(r.eng.Changes()) != 0 {
		t.Fatalf("the engine was asked directly: %v", r.eng.Changes())
	}
	if w := r.post(action(r.id, r.web, "stop"), url.Values{"emergency": {"1"}}); w.Code != http.StatusOK || len(r.eng.Changes()) != 1 || r.deploy.applies != 3 {
		t.Fatalf("emergency stop: %d %s changes=%v applies=%d", w.Code, w.Body, r.eng.Changes(), r.deploy.applies)
	}
}

// What the agent refuses, or Brine cannot place on this host, leaves the
// container Dill's, and nothing is sent.
func TestManagedContainerOnAHostStaysDillsUnlessBrineDeploysItThere(t *testing.T) {
	for name, tc := range map[string]struct {
		prepare func(*serviceRig)
		code    int
		text    string
	}{
		"the agent does not list the action": {func(r *serviceRig) { r.deploy.actions = []string{"up", "stop"} }, http.StatusConflict, "Nothing was sent"},
		"the agent refuses the plan":         {func(r *serviceRig) { r.deploy.refusal = &agentapi.Refusal{Reason: "stack_busy"} }, http.StatusConflict, "stack_busy"},
		"the stack deploys to another host":  {func(r *serviceRig) { _ = r.store.SetHost("app", "elsewhere") }, http.StatusConflict, textManaged},
		"the stack deploys to this machine":  {func(r *serviceRig) { _ = r.store.SetHost("app", "") }, http.StatusConflict, textManaged},
		"the stack is not Brine's":           {func(r *serviceRig) { _ = r.store.Delete("app") }, http.StatusConflict, textManaged},
	} {
		t.Run(name, func(t *testing.T) {
			r := newServiceRig(t, agentapi.Access_ACCESS_DEPLOY, allActions)
			tc.prepare(r)
			w := r.post(action(r.id, r.web, "restart"), nil)
			if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.text) || r.deploy.applies != 0 || len(r.eng.Changes()) != 0 {
				t.Fatalf("%d %s applies=%d changes=%v", w.Code, w.Body, r.deploy.applies, r.eng.Changes())
			}
		})
	}
	for name, labels := range map[string]map[string]string{
		"secret-enabled":     {"dill.secret-enabled": "true"},
		"not managed":        {"dill.managed": "false"},
		"another stack":      {"dill.stack": "other"},
		"an invalid service": {"dill.service": "../x"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newServiceRig(t, agentapi.Access_ACCESS_DEPLOY, allActions)
			c := managedService("odd", "web", labels)
			c.Stack = labels["dill.stack"]
			if c.Stack == "" {
				c.Stack = "app"
			}
			r.eng.Add(c)
			w := r.post(action(r.id, hosttest.ContainerID("odd"), "restart"), nil)
			if w.Code != http.StatusConflict || r.deploy.applies != 0 || len(r.eng.Changes()) != 0 {
				t.Fatalf("%d %s applies=%d changes=%v", w.Code, w.Body, r.deploy.applies, r.eng.Changes())
			}
		})
	}
}

// Only the owner's browser session, on a host with deploy access that is
// connected, may run a service action; a denied request sends nothing.
func TestManagedContainerOnAHostKeepsItsDenials(t *testing.T) {
	r := newServiceRig(t, agentapi.Access_ACCESS_DEPLOY, allActions)
	path := action(r.id, r.web, "restart")
	for name, header := range map[string]map[string]string{"an API token": hostsBearer(), "nobody": nil} {
		if w := r.do("POST", path, header, nil); w.Code == http.StatusOK || r.deploy.applies != 0 {
			t.Errorf("%s: %d applies=%d", name, w.Code, r.deploy.applies)
		}
	}
	if w := r.do("GET", path, r.session, nil); w.Code == http.StatusOK || r.deploy.applies != 0 {
		t.Errorf("a GET: %d", w.Code)
	}
	ro := newServiceRig(t, agentapi.Access_ACCESS_READ_ONLY, allActions)
	if w := ro.post(action(ro.id, ro.web, "restart"), nil); w.Code != http.StatusForbidden || ro.deploy.applies != 0 {
		t.Errorf("a read-only host: %d %s applies=%d", w.Code, w.Body, ro.deploy.applies)
	}
	// A read-only host offers no service buttons either.
	if group := ro.get("/web/host-groups/" + ro.id).Body.String(); strings.Contains(group, `hx-post="/web/hosts/`+ro.id+`/containers/`+ro.web+`/restart"`) {
		t.Error("a read-only host offers a restart")
	}
	if len(r.eng.Changes()) != 0 || len(ro.eng.Changes()) != 0 {
		t.Error("an engine was changed")
	}
}

// A service action whose record is not final is unknown, never success: the
// answer says so, whatever the container reads as now, and no success notice is
// sent.
func TestManagedContainerOnAHostWithNoFinalRecordIsUnknown(t *testing.T) {
	r := newServiceRig(t, agentapi.Access_ACCESS_DEPLOY, allActions)
	r.deploy.noResult = true
	w := r.post(action(r.id, r.web, "restart"), nil)
	notice := w.Header().Get("HX-Trigger")
	if w.Code != http.StatusOK || r.deploy.applies != 1 {
		t.Fatalf("%d %s applies=%d", w.Code, w.Body, r.deploy.applies)
	}
	for _, want := range []string{"Result unknown", "The result is unknown; the container was read again.", `"tone":"warn"`} {
		if !strings.Contains(notice, want) {
			t.Errorf("the notice lacks %q: %q", want, notice)
		}
	}
	if strings.Contains(notice, "ended") || strings.Contains(notice, `"title":""`) {
		t.Errorf("the notice reads as an outcome or as nothing: %q", notice)
	}
	// The stack's history keeps the request as not final, so a person can open it.
	if recs, err := r.handler.hostDeploy.Store.List("app"); err != nil || len(recs) == 0 || recs[len(recs)-1].Final() {
		t.Errorf("the record is final or missing: %v %v", recs, err)
	}
}

// A service action that did not succeed is not shown as one.
func TestManagedContainerOnAHostSaysWhenItDidNotSucceed(t *testing.T) {
	r := newServiceRig(t, agentapi.Access_ACCESS_DEPLOY, allActions)
	r.deploy.outcome = "failed"
	w := r.post(action(r.id, r.web, "restart"), nil)
	notice := w.Header().Get("HX-Trigger")
	if w.Code != http.StatusOK || !strings.Contains(notice, "ended failed") || !strings.Contains(notice, "History") {
		t.Fatalf("%d notice=%q", w.Code, notice)
	}
}
