package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// Git auto-deploy runs for host stacks, so the API turns it on for one.
func TestHostStackTurnsOnGitAutoDeploy(t *testing.T) {
	t.Parallel()
	st := testutil.Stacks(t, "")
	repo, _ := st.RepoDir("g")
	testutil.Write(t, filepath.Join(repo, "compose.pkl"), "x\n")
	if _, err := st.CreateFromGit("g", "", "g", &store.GitSource{URL: "https://example.invalid/r.git", Branch: "main"}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	testutil.OK(t, st.SetHost("g", "h1"))
	h := stackHandler{whole(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, dill.New()), DeployTimeout: time.Second})}
	route := chi.NewRouteContext()
	route.URLParams.Add("host", "h1")
	route.URLParams.Add("name", "g")
	r := httptest.NewRequest("PATCH", "/", strings.NewReader(`{"auto_deploy":true}`)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
	w := httptest.NewRecorder()
	h.gitUpdateSource(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"auto_deploy":true`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if got, _ := st.Get("g"); !got.Git.AutoDeploy || got.Host != "h1" {
		t.Fatalf("saved: %+v", got)
	}
}

// Rollback is asked for in the body of up and update/pull, and recover needs a
// choice. Without them nothing changes. Expired snapshots are deleted only when
// the call says so.
func TestAPIRollbackAndRecover(t *testing.T) {
	t.Parallel()
	st := testutil.Stacks(t, "")
	testutil.Create(t, st, "demo", "x")
	testutil.OK(t, st.SetHost("demo", "h1"))
	host := newDeployRig(t, st)
	host.Outcome, host.Resources = "failed", []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app"}, Verb: "recreate", State: "restored"}}
	h := stackHandler{whole(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, dill.New()), DeployTimeout: time.Second, Deploys: host.service})}
	do := func(handler http.HandlerFunc, body string) *httptest.ResponseRecorder {
		route := chi.NewRouteContext()
		route.URLParams.Add("host", "h1")
		route.URLParams.Add("name", "demo")
		r := httptest.NewRequest("POST", "/", strings.NewReader(body)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		handler(w, r)
		return w
	}
	for _, tc := range []struct {
		handler http.HandlerFunc
		body    string
		status  int
		call    string
	}{
		{h.up, "", 200, "up:demo"},
		{h.up, `{"rollback":false}`, 200, "up:demo"},
		{h.up, `{"rollback":true}`, 200, "rollback up:demo"},
		{h.up, `{"rollbak":true}`, 400, ""},
		{h.up, `{"remove_snapshots":false}`, 200, "up:demo"},
		{h.up, `{"remove_snapshots":true}`, 200, "remove up:demo"},
		{h.up, `{"rollback":true,"remove_snapshots":true}`, 200, "rollback remove up:demo"},
		{h.up, `{"remove_snapshots":true,"remove_snapshots":true}`, 400, ""},
		{h.up, `{"remove_snapshots":"yes"}`, 400, ""},
		{h.up, `{"remove_snapshots":null}`, 400, ""},
		{h.up, `{"remove_snapshots":true}{}`, 400, ""},
		{h.up, `{"remove_snapshots":true`, 400, ""},
		{h.recover, `{"choice":"previous"}`, 200, "recover previous:demo"},
		{h.recover, `{"choice":"current"}`, 200, "recover current:demo"},
		{h.recover, "", 400, ""},
		{h.recover, `{"choice":"both"}`, 400, ""},
	} {
		host.calls = nil
		w := do(tc.handler, tc.body)
		if got := strings.Join(host.calls, ","); w.Code != tc.status || got != tc.call {
			t.Errorf("%q: %d %q, want %d %q", tc.body, w.Code, got, tc.status, tc.call)
		}
		rolledBack := strings.HasPrefix(tc.call, "rollback")
		if tc.status == 200 && (rolledBack != strings.Contains(w.Body.String(), "the previous containers are back") || strings.Contains(w.Body.String(), "[brine:done]")) {
			t.Errorf("%q: %s", tc.body, w.Body.String())
		}
	}
	// An update chooses when it plans; the apply takes the plan as it is.
	for body, want := range map[string]struct{ rollback, remove bool }{"": {}, `{"rollback":true}`: {rollback: true}, `{"remove_snapshots":true}`: {remove: true}} {
		host.calls, host.PlanReqs = nil, nil
		w := do(h.updatePull, body)
		if w.Code != 200 || len(host.calls) != 0 || len(host.PlanReqs) == 0 {
			t.Fatalf("%q: %d %s %v", body, w.Code, w.Body, host.calls)
		}
		if got := host.PlanReqs[len(host.PlanReqs)-1].GetRequest(); got.GetRollback() != want.rollback || got.GetRemoveSnapshots() != want.remove {
			t.Errorf("%q: planned %v", body, got)
		}
	}
}

// Up, down and stop of a host stack go to the host, and nothing else does.
func TestHostStackLifecycleGoesToTheHostAndNothingElseDoes(t *testing.T) {
	t.Parallel()
	st := testutil.Stacks(t, "")
	testutil.Create(t, st, "demo", "x")
	testutil.OK(t, st.SetHost("demo", "h1"))
	host := newDeployRig(t, st)
	h := stackHandler{whole(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, dill.New()), DeployTimeout: time.Second, Deploys: host.service})}
	do := func(action string, header map[string]string) *httptest.ResponseRecorder {
		route := chi.NewRouteContext()
		route.URLParams.Add("host", "h1")
		route.URLParams.Add("name", "demo")
		r := httptest.NewRequest("POST", "/", nil).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		for k, v := range header {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.lifecycle(w, r, action)
		return w
	}
	for _, action := range []string{"up", "down", "stop", "start", "restart"} {
		if w := do(action, nil); w.Code != 200 || !strings.Contains(w.Body.String(), "[brine:done] "+action+" complete") {
			t.Errorf("%s: %d %s", action, w.Code, w.Body.String())
		}
	}
	if got := strings.Join(host.calls, ","); got != "up:demo,down:demo,stop:demo,start:demo,restart:demo" {
		t.Fatalf("calls: %s", got)
	}
	// Teardown goes to the host only with the stack's exact name, checked here
	// and passed on for hostdeploy to check again.
	if w := teardown(t, &h, "Demo"); w.Code != 409 || len(host.calls) != 5 {
		t.Errorf("teardown with the wrong name: %d calls=%v", w.Code, host.calls)
	}
	if w := teardown(t, &h, "demo"); w.Code != 200 || host.calls[len(host.calls)-1] != "teardown:demo" {
		t.Errorf("teardown: %d %s calls=%v", w.Code, w.Body.String(), host.calls)
	}
	// What the host answers is reported as the local routes report theirs.
	host.Outcome = "failed"
	if w := do("stop", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "[brine:error] stop failed") {
		t.Errorf("failure: %d %s", w.Code, w.Body.String())
	}
	host.NoResult = true
	if w := do("down", nil); !strings.Contains(w.Body.String(), "[brine:unknown] down outcome unknown") || strings.Contains(w.Body.String(), "[brine:done]") {
		t.Errorf("unknown: %s", w.Body.String())
	}
	// A refusal sends nothing and says why, with a status for each kind.
	sent := len(host.calls)
	if w := do("stop", nil); w.Code != 409 || !strings.Contains(w.Body.String(), "unresolved_request") || !strings.Contains(w.Body.String(), "No operation was started") || len(host.calls) != sent {
		t.Errorf("unresolved: %d %s", w.Code, w.Body.String())
	}
	for reason, status := range map[string]int{"stack_busy": 409, "unresolved_request": 409, "engine_mismatch": 409, "host_unavailable": 503, "admission_denied": 404} {
		w := httptest.NewRecorder()
		writeHostRun(w, "stop", HostRun{Refused: reason})
		if w.Code != status || !strings.Contains(w.Body.String(), reason) || !strings.Contains(w.Body.String(), "No operation was started") {
			t.Errorf("%s: %d %s", reason, w.Code, w.Body.String())
		}
	}
}

// A host stack's plan is the host's, returned as it came and saving nothing; its
// refusals are the same words as an action's.
func TestHostStackPlanIsTheHostsPlan(t *testing.T) {
	t.Parallel()
	st := testutil.Stacks(t, "")
	testutil.Create(t, st, "demo", "x")
	testutil.OK(t, st.SetHost("demo", "h1"))
	host := newDeployRig(t, st)
	h := stackHandler{whole(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, dill.New()), DeployTimeout: time.Second, Deploys: host.service})}
	route := chi.NewRouteContext()
	route.URLParams.Add("host", "h1")
	route.URLParams.Add("name", "demo")
	do := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/", nil).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		h.plan(w, r)
		return w
	}
	w := do()
	var got struct {
		Target, Host, Action string
		Plan                 struct{ Changes []struct{ Verb string } }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || got.Target != "host" || got.Host != "h1" || got.Action != "up" || len(got.Plan.Changes) != 1 || got.Plan.Changes[0].Verb != "create" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	// A refusal carries the words the page shows beside its code.
	host.Refusal = &agentapi.Refusal{Reason: "synthetic"}
	h.Words = func(context.Context, store.StackID, error) string {
		return "Secret files the host cannot use: db-password (missing)."
	}
	if w := do(); w.Code != 409 || !strings.Contains(w.Body.String(), "plan was refused (plan_refused). Secret files the host cannot use: db-password (missing). No operation was started.") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	host.unanswered(t, "demo", "h1")
	if w := do(); w.Code != 409 || !strings.Contains(w.Body.String(), "unresolved_request") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

// A host stack's containers come from that host's engine, never this machine's,
// even when a local container carries the same stack label.
func TestHostStackContainersAreReadFromItsHost(t *testing.T) {
	t.Parallel()
	rig := newHostsAPIRigWithStore(t)
	remoteWeb := engine.ContainerInfo{Name: "remote-web", Stack: "demo", Image: "nginx:1", State: "running", Labels: map[string]string{"dill.service": "web"}}
	id, _ := rig.pair("edge", agentapi.Access_ACCESS_READ_ONLY, hosttest.NewEngine("e1", remoteWeb, engine.ContainerInfo{Name: "remote-other", Stack: "other", State: "running"}))
	rig.local.Add(engine.ContainerInfo{Name: "local-demo", Stack: "demo", State: "running"})
	testutil.Create(t, rig.stacks, "demo", "x")
	testutil.Create(t, rig.stacks, "plain", "x")
	rig.local.Add(engine.ContainerInfo{Name: "local-plain", Stack: "plain", State: "running"})
	// A local stack still answers from this machine.
	if got := names(t, rig.do("GET", "/api/stacks/local/plain/containers", "", true)); strings.Join(got, ",") != "local-plain" {
		t.Fatalf("local stack: %v", got)
	}
	testutil.OK(t, rig.stacks.SetHost("demo", id))
	if got := names(t, rig.do("GET", "/api/stacks/"+id+"/demo/containers", "", true)); strings.Join(got, ",") != "remote-web" {
		t.Fatalf("host stack: %v", got)
	}
	if w := rig.do("GET", "/api/stacks/"+id+"/demo/containers", "", true); !strings.Contains(w.Body.String(), `"service":"web"`) {
		t.Errorf("no service: %s", w.Body)
	}
	// Logs are of the stack's own containers, where it runs.
	for path, want := range map[string]int{"demo/containers/remote-web": 200, "plain/containers/local-plain": 200,
		"demo/containers/remote-other": 404, "demo/containers/local-demo": 404, "plain/containers/local-web": 404, "plain/containers/remote-web": 404} {
		// demo is on the paired host and plain on this machine.
		host := "local"
		if strings.HasPrefix(path, "demo/") {
			host = id
		}
		w := rig.do("GET", "/api/stacks/"+host+"/"+path+"/logs", "", true)
		_, name, _ := strings.Cut(path, "containers/")
		if w.Code != want || (want == 200) != strings.Contains(w.Body.String(), "line 3 from "+name) {
			t.Errorf("logs of %s: %d %s", path, w.Code, w.Body)
		}
	}
}

// With unreadable stack metadata the containers route answers an error, never
// this machine's containers for what may be a host stack.
func TestContainersNeverFallBackToTheLocalEngineOnAStoreError(t *testing.T) {
	t.Parallel()
	st := testutil.Stacks(t, "", &store.Stack{ID: "demo", Name: "demo"})
	testutil.Unreadable(t, st, "demo", "meta.json")
	h := stackHandler{whole(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(hosttest.NewEngine("local", engine.ContainerInfo{Name: "local-demo", Stack: "demo"}), dill.New()), DeployTimeout: time.Second})}
	route := chi.NewRouteContext()
	route.URLParams.Add("host", "local")
	route.URLParams.Add("name", "demo")
	r := httptest.NewRequest("GET", "/", nil).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
	w := httptest.NewRecorder()
	h.containers(w, r)
	if w.Code != 500 || strings.Contains(w.Body.String(), "local-demo") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

// With local deploys on, a local stack's lifecycle, teardown and plan go
// through Brine's own agent. With them off, every action is refused.
func TestLocalStackLifecycleThroughBrinesOwnAgent(t *testing.T) {
	t.Parallel()
	st := testutil.Stacks(t, "")
	testutil.Create(t, st, "demo", "x")
	host := newDeployRig(t, st)
	h := stackHandler{whole(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, dill.New()), DeployTimeout: time.Second, Deploys: host.service})}
	route := chi.NewRouteContext()
	route.URLParams.Add("host", "local")
	route.URLParams.Add("name", "demo")
	request := func(method string) *http.Request {
		return httptest.NewRequest(method, "/", nil).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
	}
	do := func(action string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.lifecycle(&deadlineRecorder{w}, request("POST"), action)
		return w
	}
	for _, action := range []string{"up", "down", "stop", "start", "restart"} {
		if w := do(action); w.Code != 200 || !strings.Contains(w.Body.String(), "[brine:done] "+action+" complete") {
			t.Errorf("%s: %d %s", action, w.Code, w.Body.String())
		}
	}
	if w := teardown(t, &h, "demo"); w.Code != 200 {
		t.Errorf("teardown: %d %s", w.Code, w.Body.String())
	}
	if got := strings.Join(host.calls, ","); got != "up:demo,down:demo,stop:demo,start:demo,restart:demo,teardown:demo" {
		t.Fatalf("through the agent: %s", got)
	}
	w := httptest.NewRecorder()
	h.plan(w, request("GET"))
	var plan struct{ Target, Host string }
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil || plan.Target != "host" || plan.Host != hostdeploy.LocalHost {
		t.Fatalf("plan: %d %s", w.Code, w.Body.String())
	}
	// A local stack is not refused as a host stack anywhere else.
	if refuseHostStack(httptest.NewRecorder(), mustGet(t, st, "demo")) {
		t.Fatal("a local stack was refused as a host stack")
	}

	// With local deploys off, every local action is refused and nothing runs.
	h.LocalOff, host.calls = "Brine's own agent did not start", nil
	for _, action := range []string{"up", "down", "stop", "start", "restart"} {
		if w := do(action); w.Code != 503 || !strings.Contains(w.Body.String(), `"local_deploys_off"`) || !strings.Contains(w.Body.String(), "Nothing was run.") {
			t.Errorf("%s with local deploys off: %d %s", action, w.Code, w.Body.String())
		}
	}
	if w := teardown(t, &h, "demo"); w.Code != 503 {
		t.Errorf("teardown with local deploys off: %d %s", w.Code, w.Body.String())
	}
	pw := httptest.NewRecorder()
	h.plan(pw, request("GET"))
	if pw.Code != 503 || !strings.Contains(pw.Body.String(), "local_deploys_off") {
		t.Errorf("plan with local deploys off: %d %s", pw.Code, pw.Body.String())
	}
	if len(host.calls) != 0 {
		t.Fatalf("local deploys off: agent %v", host.calls)
	}
}

func mustGet(t *testing.T, st *store.FSStore, name string) *store.Stack {
	t.Helper()
	s, err := st.Get(store.StackID(name))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// teardown calls the teardown route of the stack demo with the typed name.
func teardown(t *testing.T, h *stackHandler, confirm string) *httptest.ResponseRecorder {
	t.Helper()
	route := chi.NewRouteContext()
	route.URLParams.Add("host", cmp.Or(mustGet(t, h.Stacks, "demo").Host, "local"))
	route.URLParams.Add("name", "demo")
	body, _ := json.Marshal(map[string]string{"confirm": confirm})
	r := httptest.NewRequest("POST", "/", bytes.NewReader(body)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.teardown(&deadlineRecorder{w}, r)
	return w
}

// With local deploys on, deleting a stack with its containers takes it down
// through Brine's own agent with the typed name. A refusal or an unconfirmed
// removal leaves the stack in place; a removal by labels is said in the answer.
func TestLocalDeleteWithContainersThroughBrinesOwnAgent(t *testing.T) {
	t.Parallel()
	setup := func() (*stackHandler, *deployRig, *store.FSStore) {
		st := testutil.Stacks(t, "")
		testutil.Create(t, st, "demo", "x")
		host := newDeployRig(t, st)
		return &stackHandler{whole(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, dill.New()), DeployTimeout: time.Second, Deploys: host.service})}, host, st
	}
	del := func(h *stackHandler, body string) *httptest.ResponseRecorder {
		route := chi.NewRouteContext()
		route.URLParams.Add("host", "local")
		route.URLParams.Add("name", "demo")
		r := httptest.NewRequest("DELETE", "/", strings.NewReader(body)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		h.delete(&deadlineRecorder{w}, r)
		return w
	}
	exists := func(st *store.FSStore) bool { _, err := st.Get("demo"); return err == nil }

	h, host, st := setup()
	if w := del(h, `{"remove_containers":true,"confirm":"demo"}`); w.Code != 204 || exists(st) || strings.Join(host.calls, ",") != "down:demo" {
		t.Fatalf("delete: %d %s calls=%v", w.Code, w.Body.String(), host.calls)
	}

	h, host, st = setup()
	host.Unevaluable = true
	w := del(h, `{"remove_containers":true,"confirm":"demo"}`)
	if w.Code != 200 || exists(st) || !strings.Contains(w.Body.String(), `"containers":"stopped by labels, recipe unreadable"`) {
		t.Fatalf("delete by labels: %d %s", w.Code, w.Body.String())
	}

	for name, answer := range map[string]func(*deployRig){
		"refused": func(d *deployRig) { d.ReadOnly = true },
		"unknown": func(d *deployRig) { d.NoResult = true },
		"failed":  func(d *deployRig) { d.Outcome = "failed" },
	} {
		h, host, st = setup()
		answer(host)
		w := del(h, `{"remove_containers":true}`)
		if w.Code < 400 || !exists(st) || !strings.Contains(w.Body.String(), `"code":"not_deleted"`) {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}

	// Without a typed name, a project that cannot be used points to the stack
	// page, where the name lets the down run by labels.
	h, host, _ = setup()
	host.Unevaluable = true
	if w := del(h, `{"remove_containers":true}`); !strings.Contains(w.Body.String(), "from the stack page") {
		t.Fatalf("no pointer to the stack page: %s", w.Body.String())
	}
	h, host, _ = setup()
	host.unanswered(t, "demo", hostdeploy.LocalHost)
	if w := del(h, `{"remove_containers":true}`); !strings.Contains(w.Body.String(), "unresolved_request") || strings.Contains(w.Body.String(), "from the stack page") {
		t.Fatalf("a busy stack points to the stack page: %s", w.Body.String())
	}

	// Without remove_containers nothing is asked of the agent, and the stack is
	// deleted only once none of its containers is left, or told to keep them.
	ours := []engine.ContainerInfo{{Name: "web", Labels: map[string]string{"dill.stack": "demo"}}}
	others := []engine.ContainerInfo{{Name: "demo-web", Stack: "other"}, {Name: "demo"}}
	for _, tc := range []struct {
		name, body string
		eng        engine.Engine
		unresolved bool
		status     int
		says       string
	}{
		{name: "none left", eng: stackInventoryEngine{containers: others}, status: 204},
		{name: "one left", eng: stackInventoryEngine{containers: append(ours, others...)}, status: 409, says: "1 of this stack's containers remain"},
		{name: "one left, false options", body: `{"remove_containers":false,"keep_containers":false}`, eng: stackInventoryEngine{containers: ours}, status: 409, says: "keep_containers"},
		{name: "one left, kept", body: `{"keep_containers":true}`, eng: stackInventoryEngine{containers: ours}, status: 204},
		{name: "unreadable", eng: stackInventoryEngine{err: errTest}, status: 502, says: "unknown"},
		{name: "unreadable, kept", body: `{"keep_containers":true}`, eng: stackInventoryEngine{err: errTest}, status: 204},
		{name: "a request with no answer", eng: stackInventoryEngine{}, unresolved: true, status: 409, says: "no final answer"},
		{name: "both", body: `{"remove_containers":true,"keep_containers":true}`, eng: stackInventoryEngine{}, status: 400},
	} {
		h, host, st = setup()
		h.Agent = agent.NewLocalAgent(tc.eng, dill.New())
		if tc.unresolved {
			host.unanswered(t, "demo", hostdeploy.LocalHost)
		}
		w := del(h, tc.body)
		if w.Code != tc.status || exists(st) != (tc.status != 204) || !strings.Contains(w.Body.String(), tc.says) {
			t.Errorf("%s: %d %s, kept %v", tc.name, w.Code, w.Body, exists(st))
		}
		if len(host.calls) != 0 || host.held("demo") {
			t.Errorf("%s: calls %v, held %v", tc.name, host.calls, host.held("demo"))
		}
	}
}

// The job route takes a job name and the caller's explicit retry, and nothing
// else; per job it reports what Dill did.
func TestHostStackJobRoute(t *testing.T) {
	t.Parallel()
	st := testutil.Stacks(t, "")
	testutil.Create(t, st, "demo", "x")
	host := newDeployRig(t, st)
	h := stackHandler{whole(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, dill.New()), DeployTimeout: time.Second, Deploys: host.service})}
	do := func(body string) *httptest.ResponseRecorder {
		route := chi.NewRouteContext()
		route.URLParams.Add("host", "local")
		route.URLParams.Add("name", "demo")
		r := httptest.NewRequest("POST", "/", strings.NewReader(body)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		h.job(w, r)
		return w
	}
	for _, body := range []string{``, `{}`, `{"job":""}`, `{"job":"seed","prune":true}`, `{"job":"seed"}{}`, `{"job":"seed","retry_job":"yes"}`} {
		if w := do(body); w.Code != 400 || len(host.calls) != 0 {
			t.Errorf("%q: %d calls=%v", body, w.Code, host.calls)
		}
	}
	for _, body := range []string{`{"job":"seed"}`, `{"job":"seed","retry_job":true}`} {
		if w := do(body); w.Code != 200 || w.Body.String() != `{"run":"`+host.Applied.GetRequestId()+`","state":"running"}`+"\n" {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	if got := strings.Join(host.calls, ","); got != "job_start seed:demo,job_start seed retry:demo" {
		t.Errorf("calls: %s", got)
	}
	// A start whose outcome nobody said is never answered as one that started.
	host.Outcome = hostdeploy.OutcomeUnknown
	w := do(`{"job":"seed"}`)
	if w.Code != 502 || !strings.Contains(w.Body.String(), "host_no_answer") || !strings.Contains(w.Body.String(), host.Applied.GetRequestId()) {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}

// Going back takes the earlier request's ID, pauses auto-deploy unless told
// not to, and the checks a host declined it over are in the answer.
func TestAPIGoBack(t *testing.T) {
	st := testutil.Stacks(t, "")
	hosttest.GitStack(t, st)
	host := newDeployRig(t, st)
	host.Images = []*agentapi.PlannedImage{hosttest.PlannedImage(hosttest.WebImage, "web")}
	host.Resources = []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app", Service: "web"}, Verb: "create", State: "created", ImageId: "sha256:web"}}
	h := stackHandler{whole(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, dill.New()), DeployTimeout: time.Second, Deploys: host.service})}
	do := func(handler http.HandlerFunc, body string) *httptest.ResponseRecorder {
		route := chi.NewRouteContext()
		route.URLParams.Add("host", "local")
		route.URLParams.Add("name", "g")
		r := httptest.NewRequest("POST", "/", strings.NewReader(body)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		handler(w, r)
		return w
	}
	do(h.up, "")
	records, err := host.records.List("g")
	testutil.OK(t, err)
	earlier := records[0]
	host.Snapshots = []*agentapi.Snapshot{{Stack: "g", SnapshotId: earlier.SnapshotID, Digest: earlier.ArchiveDigest}}
	autoDeploys := func() bool { return host.service.AutoDeploys(mustGet(t, st, "g")) }

	w := do(h.goBack, `{"request":"`+earlier.RequestID+`","pause_auto_deploy":false}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "[brine:done] goback complete") || !autoDeploys() {
		t.Fatalf("%d %s, auto-deploys %v", w.Code, w.Body.String(), autoDeploys())
	}
	host.Outcome, host.Reason = "declined", "check_failed"
	host.ResultChecks = []*agentapi.PlanCheck{{Id: "port.available", Status: "fail", Detail: "in use", Remedy: "free it",
		Resource: &agentapi.DeployResource{Kind: "port", Name: "0.0.0.0:80/tcp", Service: "web"}}}
	w = do(h.goBack, `{"request":"`+earlier.RequestID+`"}`)
	want := `[brine] check {"id":"port.available","status":"fail","kind":"port","name":"0.0.0.0:80/tcp","service":"web","detail":"in use","remedy":"free it"}`
	if w.Code != 200 || !strings.Contains(w.Body.String(), want) || !strings.Contains(w.Body.String(), "[brine:error] goback failed: check_failed") || autoDeploys() {
		t.Fatalf("%d %s, auto-deploys %v", w.Code, w.Body.String(), autoDeploys())
	}
	if w := do(h.goBack, `{"request":"r2"}`); w.Code != 409 || !strings.Contains(w.Body.String(), "cannot_go_back") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	sent := len(host.calls)
	for _, body := range []string{"", "{}", `{"request":"r1","more":1}`} {
		if w := do(h.goBack, body); w.Code != 400 {
			t.Errorf("%q: %d", body, w.Code)
		}
	}
	if len(host.calls) != sent || sent != 3 {
		t.Fatal(host.calls)
	}
}

// A restore carries the confirmation of an unrecorded snapshot only when the
// body says so in its own field.
func TestRestoreDataPassesTheUnrecordedConfirmation(t *testing.T) {
	t.Parallel()
	st := testutil.Stacks(t, "")
	testutil.Create(t, st, "demo", "x")
	host := newDeployRig(t, st)
	host.Saved, host.EngineImages = []*agentapi.DataSnapshot{{Id: "s1", Service: "db", State: "saved", Kind: "save", ImageId: "sha256:db"}}, []string{"sha256:db"}
	h := stackHandler{whole(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, dill.New()), DeployTimeout: time.Second, Deploys: host.service})}
	for extra, sent := range map[string]bool{``: false, `,"restore_unrecorded":false`: false, `,"restore_unrecorded":true`: true} {
		route := chi.NewRouteContext()
		route.URLParams.Add("host", "local")
		route.URLParams.Add("name", "demo")
		body := `{"service":"db","snapshot":"s1","confirm":"demo"` + extra + `}`
		r := httptest.NewRequest("POST", "/", strings.NewReader(body)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		host.calls = nil
		w := httptest.NewRecorder()
		h.restoreData(w, r)
		if sent != (len(host.calls) == 1) || sent && host.Applied.GetRequest().GetRestore()["db"] != "s1" {
			t.Errorf("%q: %d %s calls=%v", extra, w.Code, w.Body, host.calls)
		}
	}
}

// Accepting data takes the stack's name, the services and, to pass on, the
// caller's word that the restore command may still be writing.
func TestAcceptDataRoute(t *testing.T) {
	t.Parallel()
	var host *deployRig
	var h stackHandler
	do := func(body string) int {
		st := testutil.Stacks(t, "")
		testutil.Create(t, st, "demo", "x")
		host = newDeployRig(t, st)
		host.DataUnknown = []*agentapi.UnknownData{{Service: "db"}, {Service: "web"}}
		host.Images = []*agentapi.PlannedImage{hosttest.PlannedImage(hosttest.WebImage, "web")}
		h = stackHandler{whole(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, dill.New()), DeployTimeout: time.Second, Deploys: host.service})}
		route := chi.NewRouteContext()
		route.URLParams.Add("host", "local")
		route.URLParams.Add("name", "demo")
		r := httptest.NewRequest("POST", "/", strings.NewReader(body)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		if body == "" {
			h.lifecycle(&deadlineRecorder{httptest.NewRecorder()}, r, "up")
			return 0
		}
		w := httptest.NewRecorder()
		h.acceptData(w, r)
		return w.Code
	}
	for body, want := range map[string]int{
		`{}`: 400, `{"services":[],"confirm":"demo"}`: 400, `{"services":[""],"confirm":"demo"}`: 400,
		`{"services":["db"],"confirm":"demo","force":true}`: 400, `{"services":["db"]}`: 409, `{"services":["db"],"confirm":"Demo"}`: 409,
	} {
		if got := do(body); got != want || len(host.PlanReqs) != 0 {
			t.Errorf("%s: %d plans=%d", body, got, len(host.PlanReqs))
		}
	}
	// Without the word that it may still be writing, nothing is sent.
	if got := do(`{"services":["db","web"],"confirm":"demo"}`); got != 409 || len(host.calls) != 0 {
		t.Errorf("%d %v", got, host.calls)
	}
	for body, want := range map[string]struct{ accepted, fresh string }{
		`{"services":["db","web"],"confirm":"demo","may_be_writing":true}`:              {accepted: "db+web"},
		`{"services":["db"],"confirm":"demo","may_be_writing":true,"start_fresh":true}`: {"db", "db"},
	} {
		do(body)
		got := host.Applied.GetRequest()
		if len(host.calls) != 1 || strings.Join(got.GetAcceptData(), "+") != want.accepted || strings.Join(got.GetSkipSnapshots(), "+") != want.fresh {
			t.Errorf("%s: %v %v", body, host.calls, got)
		}
	}
}
