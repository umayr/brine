package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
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
)

// A stack that deploys to a host is never operated on this machine instead.
func TestHostStackIsNeverRunLocally(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("demo", "x"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHost("demo", "h1"); err != nil {
		t.Fatal(err)
	}
	h := stackHandler{store: st, agent: agent.NewLocalAgent(nil, dill.New()), deployTimeout: time.Second}
	request := func(body string) *httptest.ResponseRecorder {
		route := chi.NewRouteContext()
		route.URLParam("name")
		route.URLParams.Add("name", "demo")
		r := httptest.NewRequest("POST", "/", strings.NewReader(body)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		switch body {
		case "teardown":
			r = httptest.NewRequest("POST", "/", strings.NewReader(`{"confirm":"demo"}`)).WithContext(r.Context())
			h.teardown(w, r)
		case "delete":
			r = httptest.NewRequest("DELETE", "/", strings.NewReader(`{"remove_containers":true}`)).WithContext(r.Context())
			h.delete(w, r)
		case "delete-keep":
			r = httptest.NewRequest("DELETE", "/", strings.NewReader(`{"remove_containers":false}`)).WithContext(r.Context())
			h.delete(w, r)
		case "plan":
			h.plan(w, r)
		case "update":
			r = httptest.NewRequest("POST", "/", strings.NewReader(`{"request":"x"}`)).WithContext(r.Context())
			h.updateApply(w, r)
		case "update/pull":
			r = httptest.NewRequest("POST", "/", nil).WithContext(r.Context())
			h.updatePull(w, r)
		default:
			h.lifecycle(w, r, body)
		}
		return w
	}
	for _, action := range []string{"up", "update", "update/pull", "down", "stop", "start", "restart", "teardown", "delete", "delete-keep", "plan"} {
		if w := request(action); w.Code != 409 || !strings.Contains(w.Body.String(), "Nothing was run on Brine's own host") {
			t.Errorf("%s: %d %s", action, w.Code, w.Body.String())
		}
	}
	if _, err := st.Get("demo"); err != nil {
		t.Fatalf("the stack was deleted: %v", err)
	}
}

// Git auto-deploy runs for host stacks, so the API turns it on for one.
func TestHostStackTurnsOnGitAutoDeploy(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, _ := st.RepoDir("g")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateFromGit("g", &store.GitSource{URL: "https://example.invalid/r.git", Branch: "main"}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHost("g", "h1"); err != nil {
		t.Fatal(err)
	}
	h := stackHandler{store: st, agent: agent.NewLocalAgent(nil, dill.New()), deployTimeout: time.Second}
	route := chi.NewRouteContext()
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

type fakeHostStacks struct {
	calls []string
	run   HostRun
	// unresolved and unresolvedErr answer Unresolved.
	unresolved    bool
	unresolvedErr error
	holdErr       error
	// onRun, when set, runs inside Run with the request the agent would get.
	onRun func(*http.Request)
}

func (f *fakeHostStacks) Remove(_ *http.Request, stack, actor, confirm string) HostRun {
	f.calls = append(f.calls, "remove:"+stack+":"+confirm)
	return f.run
}

func (f *fakeHostStacks) Moving(string) error { return nil }

func (f *fakeHostStacks) Hold(_ context.Context, stack string) (func(), error) {
	f.calls = append(f.calls, "hold:"+stack)
	return func() { f.calls = append(f.calls, "release:"+stack) }, f.holdErr
}

func (f *fakeHostStacks) Unresolved(stack string) (bool, error) {
	f.calls = append(f.calls, "unresolved:"+stack)
	return f.unresolved, f.unresolvedErr
}

func (f *fakeHostStacks) Plan(_ *http.Request, stack, actor string) (json.RawMessage, string, string) {
	f.calls = append(f.calls, "plan:"+stack)
	if f.run.Refused != "" {
		return nil, f.run.Refused, f.run.Words
	}
	return json.RawMessage(`{"stack":"demo","changes":[{"verb":"create"}]}`), "", ""
}

func (f *fakeHostStacks) UpdatePull(_ *http.Request, stack, _ string, logins []engine.RegistryPullCredentials, rollback, removeSnapshots bool) (HostUpdate, string, string) {
	call := fmt.Sprintf("update/pull:%s:%d", stack, len(logins))
	if rollback {
		call += ":rollback"
	}
	if removeSnapshots {
		call += ":remove"
	}
	f.calls = append(f.calls, call)
	if f.run.Refused != "" {
		return HostUpdate{}, f.run.Refused, f.run.Words
	}
	return HostUpdate{RequestID: f.run.RequestID, Pulled: true, Plan: json.RawMessage(`{}`)}, "", ""
}

func (f *fakeHostStacks) UpdateApply(_ *http.Request, stack, _, request string) HostRun {
	f.calls = append(f.calls, "update:"+stack+":"+request)
	return f.run
}

func (f *fakeHostStacks) Run(r *http.Request, stack, actor, action, confirm string) HostRun {
	call := action + ":" + stack
	if confirm != "" {
		call += ":" + confirm
	}
	f.calls = append(f.calls, call)
	if f.onRun != nil {
		f.onRun(r)
	}
	return f.run
}

func (f *fakeHostStacks) PlanUp(_ *http.Request, stack, _ string) (HostPlan, string, string) {
	f.calls = append(f.calls, "plan-up:"+stack)
	return HostPlan{RequestID: "r1", Plan: json.RawMessage(`{}`)}, f.run.Refused, f.run.Words
}

func (f *fakeHostStacks) SendPlan(_ *http.Request, stack, _, request string) (*HostRequest, string, string) {
	f.calls = append(f.calls, "send:"+stack+":"+request)
	return &HostRequest{ID: request, State: RequestRunning}, f.run.Refused, f.run.Words
}

func (f *fakeHostStacks) Request(_ *http.Request, stack, id string) (*HostRequest, error) {
	f.calls = append(f.calls, "request:"+stack+":"+id)
	if id != "r1" {
		return nil, nil
	}
	return &HostRequest{ID: id, State: RequestEnded, Outcome: "success"}, nil
}

func (f *fakeHostStacks) Requests(_ *http.Request, stack string) ([]HostRequest, error) {
	f.calls = append(f.calls, "requests:"+stack)
	return []HostRequest{{ID: "r1"}}, nil
}

func (f *fakeHostStacks) RunJob(r *http.Request, stack, actor, job string, retry bool) HostRun {
	return f.Run(r, stack, actor, "job "+job+map[bool]string{true: " retry"}[retry], "")
}

func (f *fakeHostStacks) RunService(r *http.Request, stack, actor, action, service string) HostRun {
	f.calls = append(f.calls, "service:"+action+":"+stack+":"+service)
	if f.onRun != nil {
		f.onRun(r)
	}
	return f.run
}

func (f *fakeHostStacks) RunUp(r *http.Request, stack, actor string, rollback, removeSnapshots bool) HostRun {
	return f.Run(r, stack, actor, map[bool]string{true: "rollback "}[rollback]+map[bool]string{true: "remove "}[removeSnapshots]+"up", "")
}

func (f *fakeHostStacks) RunRecover(r *http.Request, stack, actor string, choice hostdeploy.RecoverChoice) HostRun {
	return f.Run(r, stack, actor, "recover "+string(choice), "")
}

// Rollback is asked for in the body of up and update/pull, and recover needs a
// choice. Without them nothing changes. Expired snapshots are deleted only when
// the call says so.
func TestAPIRollbackAndRecover(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("demo", "x"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHost("demo", "h1"); err != nil {
		t.Fatal(err)
	}
	fake := &fakeHostStacks{run: HostRun{Outcome: "failure", Reason: "rolled_back", Note: "the previous containers are back"}}
	h := stackHandler{store: st, agent: agent.NewLocalAgent(nil, dill.New()), deployTimeout: time.Second, hosts: fake}
	do := func(handler http.HandlerFunc, body string) *httptest.ResponseRecorder {
		route := chi.NewRouteContext()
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
		fake.calls = nil
		w := do(tc.handler, tc.body)
		if got := strings.Join(fake.calls, ","); w.Code != tc.status || got != tc.call {
			t.Errorf("%q: %d %q, want %d %q", tc.body, w.Code, got, tc.status, tc.call)
		}
		if tc.status == 200 && (!strings.Contains(w.Body.String(), "[brine] the previous containers are back") || strings.Contains(w.Body.String(), "[brine:done]")) {
			t.Errorf("%q: %s", tc.body, w.Body.String())
		}
	}
	// An update chooses when it plans; the apply takes the plan as it is.
	for body, call := range map[string]string{"": "update/pull:demo:0", `{"rollback":true}`: "update/pull:demo:0:rollback", `{"remove_snapshots":true}`: "update/pull:demo:0:remove"} {
		fake.calls, fake.run = nil, HostRun{RequestID: "abc"}
		w := do(h.updatePull, body)
		if got := strings.Join(fake.calls, ","); w.Code != 200 || got != call {
			t.Errorf("%q: %d %q, want %q", body, w.Code, got, call)
		}
	}
}

// Up, down and stop of a host stack go to the host, and nothing else does.
func TestHostStackLifecycleGoesToTheHostAndNothingElseDoes(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("demo", "x"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHost("demo", "h1"); err != nil {
		t.Fatal(err)
	}
	fake := &fakeHostStacks{run: HostRun{Outcome: "success", RequestID: "abc"}}
	h := stackHandler{store: st, agent: agent.NewLocalAgent(nil, dill.New()), deployTimeout: time.Second, hosts: fake}
	do := func(action string, header map[string]string) *httptest.ResponseRecorder {
		route := chi.NewRouteContext()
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
	if got := strings.Join(fake.calls, ","); got != "up:demo,down:demo,stop:demo,start:demo,restart:demo" {
		t.Fatalf("calls: %s", got)
	}
	// Teardown goes to the host only with the stack's exact name, checked here
	// and passed on for hostdeploy to check again.
	if w := teardown(t, &h, "Demo"); w.Code != 409 || len(fake.calls) != 5 {
		t.Errorf("teardown with the wrong name: %d calls=%v", w.Code, fake.calls)
	}
	if w := teardown(t, &h, "demo"); w.Code != 200 || fake.calls[len(fake.calls)-1] != "teardown:demo:demo" {
		t.Errorf("teardown: %d %s calls=%v", w.Code, w.Body.String(), fake.calls)
	}
	fake.calls = fake.calls[:3]
	// What the host answers is reported as the local routes report theirs.
	fake.run = HostRun{Outcome: "failure", Reason: "execution_failed", RequestID: "abc"}
	if w := do("stop", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "[brine:error] stop failed") {
		t.Errorf("failure: %d %s", w.Code, w.Body.String())
	}
	fake.run = HostRun{Outcome: "unknown", Reason: "execution_unconfirmed"}
	if w := do("down", nil); !strings.Contains(w.Body.String(), "[brine:unknown] down outcome unknown") || strings.Contains(w.Body.String(), "[brine:done]") {
		t.Errorf("unknown: %s", w.Body.String())
	}
	// A refusal sends nothing and says why, with a status for each kind.
	for reason, status := range map[string]int{"stack_busy": 409, "unresolved_request": 409, "engine_mismatch": 409, "host_unavailable": 503, "admission_denied": 404} {
		fake.run = HostRun{Refused: reason}
		if w := do("stop", nil); w.Code != status || !strings.Contains(w.Body.String(), reason) || !strings.Contains(w.Body.String(), "No operation was started") {
			t.Errorf("%s: %d %s", reason, w.Code, w.Body.String())
		}
	}
}

// A host stack's plan is the host's, returned as it came and saving nothing; its
// refusals are the same words as an action's.
func TestHostStackPlanIsTheHostsPlan(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("demo", "x"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHost("demo", "h1"); err != nil {
		t.Fatal(err)
	}
	fake := &fakeHostStacks{}
	h := stackHandler{store: st, agent: agent.NewLocalAgent(nil, dill.New()), deployTimeout: time.Second, hosts: fake}
	route := chi.NewRouteContext()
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
	fake.run = HostRun{Refused: "engine_mismatch"}
	if w := do(); w.Code != 409 || !strings.Contains(w.Body.String(), "engine_mismatch") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	// A refusal carries the words the page shows beside its code.
	fake.run = HostRun{Refused: "plan_refused", Words: "Secret files the host cannot use: db-password (missing)."}
	if w := do(); w.Code != 409 || !strings.Contains(w.Body.String(), "plan was refused (plan_refused). Secret files the host cannot use: db-password (missing). No operation was started.") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

// A host stack's containers come from that host's engine, never this machine's,
// even when a local container carries the same stack label.
func TestHostStackContainersAreReadFromItsHost(t *testing.T) {
	rig := newHostsAPIRigWithStore(t)
	remoteWeb := engine.ContainerInfo{Name: "remote-web", Stack: "demo", Image: "nginx:1", State: "running", Labels: map[string]string{"dill.service": "web"}}
	id, _ := rig.pair("edge", agentapi.Access_ACCESS_READ_ONLY, hosttest.NewEngine("e1", remoteWeb, engine.ContainerInfo{Name: "remote-other", Stack: "other", State: "running"}))
	rig.local.Add(engine.ContainerInfo{Name: "local-demo", Stack: "demo", State: "running"})
	if _, err := rig.stacks.Create("demo", "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.stacks.Create("plain", "x"); err != nil {
		t.Fatal(err)
	}
	rig.local.Add(engine.ContainerInfo{Name: "local-plain", Stack: "plain", State: "running"})
	// A local stack still answers from this machine.
	if got := names(t, rig.do("GET", "/api/stacks/plain/containers", "", true)); strings.Join(got, ",") != "local-plain" {
		t.Fatalf("local stack: %v", got)
	}
	if err := rig.stacks.SetHost("demo", id); err != nil {
		t.Fatal(err)
	}
	if got := names(t, rig.do("GET", "/api/stacks/demo/containers", "", true)); strings.Join(got, ",") != "remote-web" {
		t.Fatalf("host stack: %v", got)
	}
	if w := rig.do("GET", "/api/stacks/demo/containers", "", true); !strings.Contains(w.Body.String(), `"service":"web"`) {
		t.Errorf("no service: %s", w.Body)
	}
	// Logs are of the stack's own containers, where it runs.
	for path, want := range map[string]int{"demo/containers/remote-web": 200, "plain/containers/local-plain": 200,
		"demo/containers/remote-other": 404, "demo/containers/local-demo": 404, "plain/containers/local-web": 404, "plain/containers/remote-web": 404} {
		w := rig.do("GET", "/api/stacks/"+path+"/logs", "", true)
		_, name, _ := strings.Cut(path, "containers/")
		if w.Code != want || (want == 200) != strings.Contains(w.Body.String(), "line 3 from "+name) {
			t.Errorf("logs of %s: %d %s", path, w.Code, w.Body)
		}
	}
}

type brokenStore struct{ store.StackStore }

func (brokenStore) Get(string) (*store.Stack, error) { return nil, errors.New("disk unreadable") }

// With unreadable stack metadata the containers route answers an error, never
// this machine's containers for what may be a host stack.
func TestContainersNeverFallBackToTheLocalEngineOnAStoreError(t *testing.T) {
	h := stackHandler{store: brokenStore{}, agent: agent.NewLocalAgent(hosttest.NewEngine("local", engine.ContainerInfo{Name: "local-demo", Stack: "demo"}), dill.New()), deployTimeout: time.Second}
	route := chi.NewRouteContext()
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
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("demo", "x"); err != nil {
		t.Fatal(err)
	}
	fake := &fakeHostStacks{run: HostRun{Outcome: "success", RequestID: "abc"}}
	h := stackHandler{store: st, agent: agent.NewLocalAgent(nil, dill.New()), deployTimeout: time.Second, hosts: fake, localDeploys: true}
	route := chi.NewRouteContext()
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
	if got := strings.Join(fake.calls, ","); got != "up:demo,down:demo,stop:demo,start:demo,restart:demo,teardown:demo:demo" {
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
	h.localDeploys, fake.calls = false, nil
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
	if len(fake.calls) != 0 {
		t.Fatalf("local deploys off: agent %v", fake.calls)
	}
}

func mustGet(t *testing.T, st store.StackStore, name string) *store.Stack {
	t.Helper()
	s, err := st.Get(name)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// teardown calls the teardown route of the stack demo with the typed name.
func teardown(t *testing.T, h *stackHandler, confirm string) *httptest.ResponseRecorder {
	t.Helper()
	route := chi.NewRouteContext()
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
	setup := func(run HostRun) (*stackHandler, *fakeHostStacks, store.StackStore) {
		st, err := store.NewFSStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Create("demo", "x"); err != nil {
			t.Fatal(err)
		}
		fake := &fakeHostStacks{run: run}
		return &stackHandler{store: st, agent: agent.NewLocalAgent(nil, dill.New()), deployTimeout: time.Second, hosts: fake, localDeploys: true}, fake, st
	}
	del := func(h *stackHandler, body string) *httptest.ResponseRecorder {
		route := chi.NewRouteContext()
		route.URLParams.Add("name", "demo")
		r := httptest.NewRequest("DELETE", "/", strings.NewReader(body)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		h.delete(&deadlineRecorder{w}, r)
		return w
	}
	exists := func(st store.StackStore) bool { _, err := st.Get("demo"); return err == nil }

	h, fake, st := setup(HostRun{Outcome: "success"})
	if w := del(h, `{"remove_containers":true,"confirm":"demo"}`); w.Code != 204 || exists(st) || strings.Join(fake.calls, ",") != "remove:demo:demo" {
		t.Fatalf("delete: %d %s calls=%v", w.Code, w.Body.String(), fake.calls)
	}

	h, _, st = setup(HostRun{Outcome: "success", ByLabels: true})
	w := del(h, `{"remove_containers":true,"confirm":"demo"}`)
	if w.Code != 200 || exists(st) || !strings.Contains(w.Body.String(), `"containers":"stopped by labels, recipe unreadable"`) {
		t.Fatalf("delete by labels: %d %s", w.Code, w.Body.String())
	}

	for _, run := range []HostRun{{Refused: "source_unavailable"}, {Outcome: "unknown"}, {Outcome: "failure"}} {
		h, _, st = setup(run)
		w := del(h, `{"remove_containers":true}`)
		if w.Code < 400 || !exists(st) || !strings.Contains(w.Body.String(), `"code":"not_deleted"`) {
			t.Fatalf("%+v: %d %s", run, w.Code, w.Body.String())
		}
	}

	// Without a typed name, a project that cannot be used points to the stack
	// page, where the name lets the down run by labels.
	h, _, _ = setup(HostRun{Refused: "project_does_not_evaluate"})
	if w := del(h, `{"remove_containers":true}`); !strings.Contains(w.Body.String(), "from the stack page") {
		t.Fatalf("no pointer to the stack page: %s", w.Body.String())
	}
	h, _, _ = setup(HostRun{Refused: "stack_busy"})
	if w := del(h, `{"remove_containers":true}`); strings.Contains(w.Body.String(), "from the stack page") {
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
		{name: "no engine", status: 503, says: "no engine"},
		{name: "a request with no answer", eng: stackInventoryEngine{}, unresolved: true, status: 409, says: "no final answer"},
		{name: "both", body: `{"remove_containers":true,"keep_containers":true}`, eng: stackInventoryEngine{}, status: 400},
	} {
		h, fake, st = setup(HostRun{Outcome: "success"})
		h.agent, fake.unresolved = agent.NewLocalAgent(tc.eng, dill.New()), tc.unresolved
		w := del(h, tc.body)
		if w.Code != tc.status || exists(st) != (tc.status != 204) || !strings.Contains(w.Body.String(), tc.says) {
			t.Errorf("%s: %d %s, kept %v", tc.name, w.Code, w.Body, exists(st))
		}
		if calls := strings.Join(fake.calls, ","); strings.Contains(calls, "remove:") || strings.Contains(calls, "hold:") != strings.Contains(calls, "release:") {
			t.Errorf("%s: calls %s", tc.name, calls)
		}
	}
}

// The job route takes a job name and the caller's explicit retry, and nothing
// else; per job it reports what Dill did.
func TestHostStackJobRoute(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("demo", "x"); err != nil {
		t.Fatal(err)
	}
	fake := &fakeHostStacks{run: HostRun{Outcome: "unknown", Reason: "execution_unconfirmed", RequestID: "abc", Jobs: []string{"seed: unknown"}}}
	h := stackHandler{store: st, agent: agent.NewLocalAgent(nil, dill.New()), deployTimeout: time.Second, hosts: fake, localDeploys: true}
	do := func(body string) *httptest.ResponseRecorder {
		route := chi.NewRouteContext()
		route.URLParams.Add("name", "demo")
		r := httptest.NewRequest("POST", "/", strings.NewReader(body)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		h.job(w, r)
		return w
	}
	for _, body := range []string{``, `{}`, `{"job":""}`, `{"job":"seed","prune":true}`, `{"job":"seed"}{}`, `{"job":"seed","retry_job":"yes"}`} {
		if w := do(body); w.Code != 400 || len(fake.calls) != 0 {
			t.Errorf("%q: %d calls=%v", body, w.Code, fake.calls)
		}
	}
	w := do(`{"job":"seed"}`)
	for _, want := range []string{"[brine] job seed: unknown", "[brine:unknown] job outcome unknown"} {
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) || strings.Contains(w.Body.String(), "[brine:done]") {
			t.Errorf("%d %s", w.Code, w.Body.String())
		}
	}
	do(`{"job":"seed","retry_job":true}`)
	if got := strings.Join(fake.calls, ","); got != "job seed:demo,job seed retry:demo" {
		t.Errorf("calls: %s", got)
	}
}

func (f *fakeHostStacks) RunRestore(r *http.Request, stack, actor, service, snapshot, confirm string, unrecorded, _ bool) HostRun {
	if unrecorded {
		service = "unrecorded " + service
	}
	return f.Run(r, stack, actor, "restore "+service+" "+snapshot, confirm)
}

func (f *fakeHostStacks) Snapshots(_ *http.Request, stack string) ([]HostSnapshot, string) {
	f.calls = append(f.calls, "snapshots:"+stack)
	return []HostSnapshot{}, ""
}

func (f *fakeHostStacks) GoBack(_ *http.Request, stack, _, earlier string, pause bool) HostRun {
	f.calls = append(f.calls, fmt.Sprintf("goback:%s:%s:%t", stack, earlier, pause))
	return f.run
}

// Going back takes the earlier request's ID, pauses auto-deploy unless told
// not to, and the checks a host declined it over are in the answer.
func TestAPIGoBack(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("demo", "x"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHost("demo", "h1"); err != nil {
		t.Fatal(err)
	}
	fake := &fakeHostStacks{run: HostRun{Outcome: "failure", Reason: "check_failed", RequestID: "abc", Checks: []HostCheck{
		{ID: "port.available", Status: "fail", Kind: "port", Name: "0.0.0.0:80/tcp", Service: "web", Detail: "in use", Remedy: "free it"},
	}}}
	h := stackHandler{store: st, agent: agent.NewLocalAgent(nil, dill.New()), deployTimeout: time.Second, hosts: fake}
	do := func(body string) *httptest.ResponseRecorder {
		route := chi.NewRouteContext()
		route.URLParams.Add("name", "demo")
		r := httptest.NewRequest("POST", "/", strings.NewReader(body)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		h.goBack(w, r)
		return w
	}
	w := do(`{"request":"r1"}`)
	want := `[brine] check {"id":"port.available","status":"fail","kind":"port","name":"0.0.0.0:80/tcp","service":"web","detail":"in use","remedy":"free it"}`
	if w.Code != 200 || !strings.Contains(w.Body.String(), want) || !strings.Contains(w.Body.String(), "[brine:error] goback failed: check_failed") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	fake.run = HostRun{Refused: "cannot_go_back: the host no longer has the files of that deploy"}
	if w := do(`{"request":"r2","pause_auto_deploy":false}`); w.Code != 409 || !strings.Contains(w.Body.String(), "cannot_go_back") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	for _, body := range []string{"", "{}", `{"request":"r1","more":1}`} {
		if w := do(body); w.Code != 400 {
			t.Errorf("%q: %d", body, w.Code)
		}
	}
	if got := strings.Join(fake.calls, ","); got != "goback:demo:r1:true,goback:demo:r2:false" {
		t.Fatal(got)
	}
}

// A restore carries the confirmation of an unrecorded snapshot only when the
// body says so in its own field.
func TestRestoreDataPassesTheUnrecordedConfirmation(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("demo", "x"); err != nil {
		t.Fatal(err)
	}
	fake := &fakeHostStacks{}
	h := stackHandler{store: st, agent: agent.NewLocalAgent(nil, dill.New()), deployTimeout: time.Second, hosts: fake, localDeploys: true}
	for _, extra := range []string{``, `,"restore_unrecorded":false`, `,"restore_unrecorded":true`} {
		route := chi.NewRouteContext()
		route.URLParams.Add("name", "demo")
		body := `{"service":"db","snapshot":"s1","confirm":"demo"` + extra + `}`
		r := httptest.NewRequest("POST", "/", strings.NewReader(body)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		h.restoreData(httptest.NewRecorder(), r)
	}
	if got := strings.Join(fake.calls, ","); got != "restore db s1:demo:demo,restore db s1:demo:demo,restore unrecorded db s1:demo:demo" {
		t.Errorf("calls: %s", got)
	}
}

func (f *fakeHostStacks) RunAcceptData(r *http.Request, stack, actor string, services []string, confirm string, mayBeWriting, fresh bool) HostRun {
	return f.Run(r, stack, actor, fmt.Sprintf("accept %s writing=%t fresh=%t", strings.Join(services, "+"), mayBeWriting, fresh), confirm)
}

// Accepting data takes the stack's name, the services and, to pass on, the
// caller's word that the restore command may still be writing.
func TestAcceptDataRoute(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("demo", "x"); err != nil {
		t.Fatal(err)
	}
	fake := &fakeHostStacks{}
	h := stackHandler{store: st, agent: agent.NewLocalAgent(nil, dill.New()), deployTimeout: time.Second, hosts: fake, localDeploys: true}
	do := func(body string) int {
		route := chi.NewRouteContext()
		route.URLParams.Add("name", "demo")
		r := httptest.NewRequest("POST", "/", strings.NewReader(body)).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		h.acceptData(w, r)
		return w.Code
	}
	for body, want := range map[string]int{
		`{}`: 400, `{"services":[],"confirm":"demo"}`: 400, `{"services":[""],"confirm":"demo"}`: 400,
		`{"services":["db"],"confirm":"demo","force":true}`: 400, `{"services":["db"]}`: 409, `{"services":["db"],"confirm":"Demo"}`: 409,
	} {
		if got := do(body); got != want || len(fake.calls) != 0 {
			t.Errorf("%s: %d calls=%v", body, got, fake.calls)
		}
	}
	do(`{"services":["db","web"],"confirm":"demo","may_be_writing":true}`)
	do(`{"services":["db"],"confirm":"demo","start_fresh":true}`)
	if got := strings.Join(fake.calls, ","); got != "accept db+web writing=true fresh=false:demo:demo,accept db writing=false fresh=true:demo:demo" {
		t.Errorf("calls: %s", got)
	}
}
