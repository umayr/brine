//go:build linux || darwin

package server

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/runs"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

const ownID = store.StackID("_0123456789abcdef0123456789abcdef")

// crossNames gives the stacks of the rig each other's name, as renaming will:
// the stack app is then named other, and the stack other app.
func (rig *proposeRig) crossNames() {
	rig.t.Helper()
	for id, name := range map[string]string{"app": "other", "other": "app"} {
		path := filepath.Join(rig.dir, "stacks", id, "meta.json")
		data, err := os.ReadFile(path)
		testutil.OK(rig.t, err)
		meta := map[string]any{}
		testutil.OK(rig.t, json.Unmarshal(data, &meta))
		meta["name"] = name
		data, err = json.Marshal(meta)
		testutil.OK(rig.t, err)
		testutil.OK(rig.t, os.WriteFile(path, data, 0o600))
	}
}

func lastEntry(t *testing.T, s *Server, action string) audit.Entry {
	t.Helper()
	page, err := s.audit.Read(action, 0, 10)
	testutil.OK(t, err)
	if len(page.Entries) == 0 {
		t.Fatal("no entry of " + action)
	}
	return page.Entries[0]
}

// ---------------------------------------------------------------- secrets

// secretsAfterRemake deletes a stack whose secret file stays on the host, makes
// another of its name with the ID given, which has no source for the secret,
// and answers what the plan of the new one asks of the host.
func secretsAfterRemake(t *testing.T, id store.StackID) string {
	t.Helper()
	f := secretsServer(t)
	captureLog(t)
	f.bind(t)
	if result := f.webhook(t, "deploy", "req_before_delete"); result.Status != "completed" {
		t.Fatalf("deploy: %+v", result)
	}
	if w := request(f.s, http.MethodDelete, "/api/stacks/local/example", `{"remove_containers":true}`, bearer); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	f.st.SetNewID(func(string) store.StackID { return id })
	if w := request(f.s, http.MethodPost, "/api/stacks", `{"name":"example","pkl_content":"engine = \"docker\"\n"}`, bearer); w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	f.log(t)
	if w := request(f.s, http.MethodPost, "/api/stacks/local/example/plan", "", bearer); w.Code != http.StatusOK {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	return f.log(t)
}

// docs/secrets.md: a new stack of a deleted one's name removes the files left
// under it.
func TestANewStackDoesNotGetTheSecretFilesOfADeletedOne(t *testing.T) {
	t.Run("the name as ID", func(t *testing.T) {
		if calls := secretsAfterRemake(t, "example"); !strings.Contains(calls, "secrets remove db-password") {
			t.Fatalf("calls:\n%s", calls)
		}
	})
	t.Run("an ID of its own", func(t *testing.T) {
		if calls := secretsAfterRemake(t, ownID); !strings.Contains(calls, "secrets remove db-password") {
			t.Fatalf("the deleted stack's secret file is left for the new one; calls:\n%s", calls)
		}
	})
}

// The binding is by ID, and the host's folder by name.
func TestSecretsOfCrossedStacksGoToTheirOwnFolder(t *testing.T) {
	f := secretsServer(t)
	captureLog(t)
	made := time.Now().UTC()
	testutil.Stacks(t, f.s.Config.DataDir, &store.Stack{ID: "web", Name: "api", CreatedAt: made}, &store.Stack{ID: "api", Name: "web", CreatedAt: made})
	testutil.OK(t, f.s.secrets.Store.Set("web", "db-password", 0, "admin", &secretfiles.Binding{Connection: "vault", Kind: secrets.KindVault, Path: "app/db", Key: "password"}))
	for _, name := range []string{"web", "api"} {
		if w := request(f.s, http.MethodPost, "/api/stacks/local/"+name+"/plan", "", bearer); w.Code != http.StatusOK {
			t.Fatalf("plan %s: %d %s", name, w.Code, w.Body)
		}
		if got := strings.Join(f.host.stacks, " "); (name == "web" && got != "") || (name == "api" && got != "api") {
			t.Errorf("after the plan of %s, written for: %q", name, got)
		}
	}
}

// The setting is the stack's that is named.
func TestASecondPersonIsNeededForTheNamedStackOnly(t *testing.T) {
	t.Parallel()
	rig := newProposeRig(t)
	rig.crossNames()
	w := rig.page("POST", "/web/stacks/local/app/approval/on", url.Values{})
	a, err := rig.stacks.Get("app")
	testutil.OK(t, err)
	b, err := rig.stacks.Get("other")
	testutil.OK(t, err)
	if a.Approval != nil || b.Approval == nil || !b.Approval.Required {
		t.Errorf("%d %s: app %+v, other %+v", w.Code, w.Body, a.Approval, b.Approval)
	}
}

// ---------------------------------------------------------------- drafts

func TestAcceptingADraftLeadsToItsOwnStack(t *testing.T) {
	t.Parallel()
	rig := newProposeRig(t)
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")})
	id := rig.saveDraft(token, draftOf("app", map[string]string{"compose.pkl": proposeRecipe(`"example.test/web:2"`)}))
	rig.crossNames()
	if body := rig.page("GET", "/drafts/"+id, nil).Body.String(); !strings.Contains(body, "Draft for other") {
		t.Error("the page says the draft is for the other stack")
	}
	w := rig.page("POST", "/drafts/"+id+"/accept", rig.accepting(id))
	if !strings.Contains(rig.source("app", "compose.pkl"), "example.test/web:2") {
		t.Fatal("not accepted", w.Code, w.Body)
	}
	if next := w.Header().Get("Location"); next != "/stacks/local/other?accepted=1" {
		t.Errorf("the owner is led to plan %s", next)
	}
	if e := lastEntry(t, rig.s, "draft.accept"); e.StackID != "app" {
		t.Errorf("the audit log has stack %q with ID %q", e.Stack, e.StackID)
	}
}

func TestDiscardingADraftIsAuditedUnderItsOwnStack(t *testing.T) {
	t.Parallel()
	rig := newProposeRig(t)
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")})
	id := rig.saveDraft(token, draftOf("app", map[string]string{"compose.pkl": proposeRecipe(`"example.test/web:2"`)}))
	rig.crossNames()
	rig.page("POST", "/drafts/"+id+"/discard", url.Values{})
	if e := lastEntry(t, rig.s, "draft.discard"); e.StackID != "app" {
		t.Errorf("the audit log has stack %q with ID %q", e.Stack, e.StackID)
	}
}

// The host is asked with the variables of the draft's stack.
func TestADraftIsPlannedAsItsOwnStack(t *testing.T) {
	t.Parallel()
	rig := newProposeRig(t)
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")})
	id := rig.saveDraft(token, draftOf("app", map[string]string{"extra.pkl": "extra = 1\n"}))
	rig.crossNames()
	rig.findings(id, rig.digest(id))
	if len(rig.host.sent) == 0 {
		t.Fatal("no plan was asked for")
	}
	if sent := rig.host.sent[len(rig.host.sent)-1]; sent.GetStack() != "other" {
		t.Errorf("planned on the host as %q, the other stack's name, with the variables of its own: %v", sent.GetStack(), slicesOf(sent.GetVariables()))
	}
}

func slicesOf(m map[string]string) (out []string) {
	for k := range maps.Keys(m) {
		out = append(out, k)
	}
	return out
}

func TestAnAgentSeesAStacksOwnDrafts(t *testing.T) {
	t.Parallel()
	rig := newProposeRig(t)
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app", "other")})
	id := rig.saveDraft(token, draftOf("app", map[string]string{"extra.pkl": "extra = 1\n"}))
	rig.crossNames()
	for name, want := range map[string]bool{"other": true, "app": false} {
		if w := rig.do(token, "GET", "/api/agent/stacks/local/"+name, nil); w.Code != 200 || strings.Contains(w.Body.String(), id) != want {
			t.Errorf("stack %s: %d, its draft shown: %v", name, w.Code, !want)
		}
	}
}

// ---------------------------------------------------------------- reviews

// A plan made before a rename has the old name in it, which another stack has now.
func TestAPlanIsNotAppliedToTheStackThatTookTheName(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	rig.host.outcome, rig.host.images, rig.host.existing = "succeeded", &agentapi.PlanImages{}, nil
	token := rig.limited("d", auth.RightDeploy, "app")
	planned := rig.ok(token, "POST", "/api/stacks/local/app/plan", nil)["request_id"]
	rig.crossNames()
	w := rig.do(token, "POST", "/api/stacks/local/other/apply", map[string]any{"request": planned})
	if w.Code != http.StatusAccepted {
		return // refused
	}
	testutil.Eventually(t, "the host has the request", func() bool { return rig.host.appliesNow() > 0 })
	rig.host.syntheticHost.mu.Lock()
	defer rig.host.syntheticHost.mu.Unlock()
	if got := rig.host.last.GetStack(); got != "other" {
		t.Errorf("a token for one stack deployed its files as %q, which is the other stack", got)
	}
}

// ---------------------------------------------------------------- tokens

func TestTheTokenPageNamesTheTokensStack(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	rig.limited("ci", auth.RightDeploy, "app")
	page := func() string { return rig.page("GET", "/settings/tokens", nil).Body.String() }
	if !strings.Contains(page(), "deploy: app") {
		t.Fatal("the page does not say what the token is for")
	}
	rig.crossNames()
	if strings.Contains(page(), "deploy: app") {
		t.Error("the page says the token deploys the stack app, which it cannot reach; it deploys other")
	}
	testutil.OK(t, rig.stacks.Delete("app"))
	if !strings.Contains(page(), "deploy: app (deleted)") {
		t.Error("the page does not say that the token's stack was deleted")
	}
}

// What the token reaches is by ID.
func TestALimitedTokenStaysWithItsStack(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	token := rig.limited("ci", auth.RightDeploy, "app")
	rig.crossNames()
	if w := rig.do(token, "GET", "/api/stacks/local/other/containers", nil); w.Code != 200 || strings.Contains(w.Body.String(), "app-web") {
		t.Errorf("its own stack: %d %s", w.Code, w.Body)
	}
	for _, path := range []string{"GET containers", "POST plan", "POST apply", "POST stop"} {
		method, what, _ := strings.Cut(path, " ")
		if w := rig.do(token, method, "/api/stacks/local/app/"+what, nil); w.Code != http.StatusNotFound {
			t.Errorf("%s of the other stack: %d %s", path, w.Code, w.Body)
		}
	}
	if w := rig.do(token, "GET", "/api/stacks", nil); !strings.Contains(w.Body.String(), `"name":"other"`) || strings.Contains(w.Body.String(), `"name":"app"`) {
		t.Errorf("list: %s", w.Body)
	}
}

// ---------------------------------------------------------------- audit

// The entry for making a stack is what tells its ID later.
func TestMakingAStackFromAnAppIsAuditedWithItsID(t *testing.T) {
	t.Parallel()
	f := catalogServer(t)
	f.st.SetNewID(func(string) store.StackID { return ownID })
	if code, body := f.api(`{"source":"brine","app":"uptime-kuma","name":"kuma","values":{"port":"3999"}}`, bearer); code != http.StatusCreated {
		t.Fatal(code, body)
	}
	if e := lastEntry(t, f.s, "stack.create"); e.Stack != "kuma" || e.StackID != ownID {
		t.Errorf("entry: stack %q, ID %q", e.Stack, e.StackID)
	}
}

func TestDeletingAnUnreadableStackIsAuditedWithItsID(t *testing.T) {
	t.Parallel()
	f := newClassFixture(t)
	testutil.OK(t, os.MkdirAll(filepath.Join(f.s.Config.DataDir, "stacks", "half"), 0o700))
	answered(t, f, http.MethodDelete, "/api/stacks/local/half", asJSON, `{"confirm":"half"}`)
	if e := lastEntry(t, f.s, "stack.delete"); e.StackID != "half" {
		t.Errorf("entry: stack %q, ID %q", e.Stack, e.StackID)
	}
}

// ---------------------------------------------------------------- variables

func TestADeletedStacksVariablesDoNotStayForGood(t *testing.T) {
	const old = "synthetic-value-of-the-deleted-stack"
	for name, id := range map[string]store.StackID{"the name as ID": "web", "an ID of its own": ownID} {
		t.Run(name, func(t *testing.T) {
			f := newClassFixture(t)
			made := func() {
				answered(t, f, http.MethodPost, "/api/stacks", asJSON, `{"name":"web","pkl_content":"// web\n"}`)
			}
			set := func(value string) {
				answered(t, f, http.MethodPost, "/stacks/local/web/variables", asForm, url.Values{"name": {"KEY"}, "value": {value}, "action": {"save"}}.Encode())
			}
			made()
			set(old)
			answered(t, f, http.MethodDelete, "/api/stacks/local/web", asJSON, "")
			f.s.Stacks.SetNewID(func(string) store.StackID { return id })
			made()
			set("new")
			var kept []string
			testutil.OK(t, filepath.WalkDir(f.s.Config.DataDir, func(path string, d os.DirEntry, err error) error {
				if err == nil && d.Type().IsRegular() {
					if data, _ := os.ReadFile(path); strings.Contains(string(data), old) {
						kept = append(kept, filepath.Base(path))
					}
				}
				return err
			}))
			if len(kept) > 0 {
				t.Errorf("the deleted stack's value is still in %v", kept)
			}
		})
	}
}

// ---------------------------------------------------------------- the API

// What an incoming request's answer says of the deploy it sent.
func TestAWebhookRequestShowsNoID(t *testing.T) {
	t.Parallel()
	f := secretsServer(t)
	f.st.SetNewID(func(string) store.StackID { return ownID })
	st := testutil.Create(t, f.st, "web", "engine = \"docker\"\n")
	f.runner.ResolveStack = func(string) (store.StackID, string, error) { return st.ID, st.Name, nil }
	f.runner.CheckSource = func(string) error { return nil }
	d := f.s.webhookDispatcher.(*webhookDispatcher)
	go f.s.webhooks.RunTriggers(t.Context(), d)
	tr, key, err := f.s.webhooks.SaveTrigger(t.Context(), webhooks.Trigger{Name: "deploy", StackID: webhookStackID(st), TargetID: d.localTargetID(), Action: "deploy", Enabled: true})
	testutil.OK(t, err)
	body, ts := `{"id":"release-one"}`, strconv.FormatInt(time.Now().Unix(), 10)
	if w := request(f.s, "POST", "/hooks/"+tr.ID, body, map[string]string{"Content-Type": asJSON, "Brine-Timestamp": ts, "Brine-Signature": webhooks.Sign([]byte(key), ts, []byte(body))}); w.Code != http.StatusAccepted {
		t.Fatal(w.Code, w.Body)
	}
	var got string
	testutil.Eventually(t, "the deploy is noted", func() bool {
		got = request(f.s, "GET", "/api/webhooks/requests", "", bearer).Body.String()
		return strings.Contains(got, `"deploy":`)
	})
	if strings.Contains(got, string(ownID)) {
		t.Errorf("the ID stands where the stack's name was: %s", got)
	}
}

// TestNoAnswerShowsAStacksID with a run that was planned.
func TestARunsAnswerShowsNoID(t *testing.T) {
	t.Parallel()
	f := newClassFixture(t)
	f.s.Stacks.SetNewID(func(string) store.StackID { return ownID })
	answered(t, f, http.MethodPost, "/api/stacks", asJSON, `{"name":"web","pkl_content":"// web\n"}`)
	answered(t, f, http.MethodPost, "/api/runs", asJSON, `{"name":"r","action":"start","stacks":["local/web"]}`)
	list, err := f.s.runs.List()
	testutil.OK(t, err)
	answered(t, f, http.MethodPost, "/api/runs/"+list[0].ID+"/plan", asJSON, `{}`)
	testutil.Eventually(t, "the run is planned", func() bool {
		v, err := f.s.runs.Get(t.Context(), list[0].ID)
		return err == nil && len(v.Executions) > 0 && v.Executions[0].State != runs.Planning
	})
	if got := answered(t, f, http.MethodGet, "/api/runs/"+list[0].ID, asJSON, ""); strings.Contains(got, string(ownID)) {
		t.Errorf("the ID is in %s", got)
	}
}

// A new stack whose meta.json is lost, as of a delete that was cut short: no
// stack can be made until it is deleted.
func TestAHalfDeletedNewStackCanBeDeleted(t *testing.T) {
	t.Parallel()
	f := newClassFixture(t)
	f.s.Stacks.SetNewID(func(string) store.StackID { return ownID })
	answered(t, f, http.MethodPost, "/api/stacks", asJSON, `{"name":"web","pkl_content":"// web\n"}`)
	folder := filepath.Join(f.s.Config.DataDir, "stacks", string(ownID))
	testutil.OK(t, os.Remove(filepath.Join(folder, "meta.json")))
	send := func(method, path, body string) (int, string) {
		w := request(f.s, method, path, body, map[string]string{"Authorization": "Bearer " + f.ownerToken, "Content-Type": asJSON})
		return w.Code, w.Body.String()
	}
	code, body := send(http.MethodDelete, "/api/stacks/local/"+string(ownID), `{"confirm":"`+string(ownID)+`"}`)
	if code != http.StatusNoContent {
		t.Errorf("delete: %d %s", code, body)
	}
	f.s.Stacks.SetNewID(func(string) store.StackID { return "_fedcba9876543210fedcba9876543210" })
	if code, body := send(http.MethodPost, "/api/stacks", `{"name":"db","pkl_content":"// db\n"}`); code != http.StatusCreated {
		t.Errorf("no other stack can be made: %d %s", code, body)
	}
}

// While files left under a name cannot be removed, nothing of a new stack of it
// runs, and deleting that stack with its files takes them too.
func TestFilesLeftUnderANameStopTheNextStackOfIt(t *testing.T) {
	f := secretsServer(t)
	captureLog(t)
	f.bind(t)
	if result := f.webhook(t, "deploy", "req_before_delete"); result.Status != "completed" {
		t.Fatalf("deploy: %+v", result)
	}
	remake := func(w *httptest.ResponseRecorder, want int) {
		t.Helper()
		if w.Code != want {
			t.Fatalf("%d, want %d: %s", w.Code, want, w.Body)
		}
	}
	remake(request(f.s, http.MethodDelete, "/api/stacks/local/example", `{"remove_containers":true}`, bearer), http.StatusNoContent)
	f.st.SetNewID(func(string) store.StackID { return ownID })
	remake(request(f.s, http.MethodPost, "/api/stacks", `{"name":"example","pkl_content":"engine = \"docker\"\n"}`, bearer), http.StatusCreated)
	f.host.refuseRemove = true
	f.log(t)
	w := request(f.s, http.MethodPost, "/api/stacks/local/example/plan", "", bearer)
	if calls := f.log(t); w.Code == http.StatusOK || strings.Contains(calls, "plan") {
		t.Fatalf("planned with files left of a deleted stack: %d %s\n%s", w.Code, w.Body, calls)
	}
	f.host.refuseRemove = false
	remake(request(f.s, http.MethodDelete, "/api/stacks/local/example", `{"remove_containers":true,"remove_secret_files":true}`, bearer), http.StatusNoContent)
	if calls := f.log(t); !strings.Contains(calls, "secrets remove db-password") {
		t.Fatalf("the files are left:\n%s", calls)
	}
}

// Deleting a stack that cannot be read says so where its records are kept.
func TestDeletingAnUnreadableStackWithAnOpenRequestSaysWhatIsKept(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		state   hostdeploy.State
		outcome hostdeploy.Outcome
		code    int
	}{"answered": {hostdeploy.StateRecorded, hostdeploy.OutcomeSucceeded, http.StatusNoContent}, "open": {hostdeploy.StateSending, "", http.StatusOK}} {
		t.Run(name, func(t *testing.T) {
			f := newClassFixture(t)
			testutil.OK(t, os.MkdirAll(filepath.Join(f.s.Config.DataDir, "stacks", "half"), 0o700))
			records := hostdeploy.NewStore(filepath.Join(f.s.Config.DataDir, "host-deploys"))
			testutil.OK(t, records.Save(&hostdeploy.Record{Version: 1, RequestID: strings.Repeat("a", 32), Stack: "half", StackID: "half", Host: "local", Action: "up", State: tc.state, Outcome: tc.outcome, CreatedAt: time.Now()}))
			w := request(f.s, http.MethodDelete, "/api/stacks/local/half", `{"confirm":"half"}`, map[string]string{"Authorization": "Bearer " + f.ownerToken, "Content-Type": asJSON})
			if w.Code != tc.code || (tc.code == http.StatusOK) != strings.Contains(w.Body.String(), "host-deploys/half") {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
		})
	}
}

// findsStacks has the runner of dispatcherServer know more than "example".
func findsStacks(runner *dill.Runner, st *store.FSStore) {
	byPath := func(path string) (*store.Stack, error) {
		return st.Get(store.StackID(filepath.Base(filepath.Dir(path))))
	}
	runner.ResolveStack = func(path string) (store.StackID, string, error) {
		stack, err := byPath(path)
		if err != nil {
			return "", "", err
		}
		return stack.ID, stack.Name, nil
	}
	runner.CheckSource = func(path string) error {
		stack, err := byPath(path)
		if err == nil {
			_, err = st.ReadFile(stack.ID, filepath.Base(path))
		}
		return err
	}
}

// The next operation of a stack made again under a name removes the files left
// under it, also when its ID is another one.
func TestAStackMadeAgainRemovesTheSecretFilesLeftUnderItsName(t *testing.T) {
	for name, id := range map[string]store.StackID{"the name as ID": "example", "an ID of its own": ownID} {
		t.Run(name, func(t *testing.T) {
			f := secretsServer(t)
			findsStacks(f.runner, f.st)
			f.bind(t)
			f.webhook(t, "deploy", "first")
			if first := f.log(t); !strings.Contains(first, "secrets write db-password") {
				t.Fatal("the first deploy wrote no file:", first)
			}
			testutil.OK(t, f.st.Delete("example"))
			f.st.SetNewID(func(string) store.StackID { return id })
			testutil.Create(t, f.st, "example", "engine = \"docker\"\n")
			if code, body := operate(t, f.s, "up"); code != http.StatusOK {
				t.Fatal(code, body)
			}
			if again := f.log(t); !strings.Contains(again, "secrets remove db-password") {
				t.Errorf("the new stack's deploy left the old secret file: %q", again)
			}
		})
	}
}

// Stacks made, changed, deployed, listed, deleted and made again at once
// give no server error, no name twice and no stack with another's files.
func TestStacksMadeAndDeletedWhileTheyDeploy(t *testing.T) {
	s, st, runner, _ := dispatcherServer(t)
	findsStacks(runner, st)
	n := 0
	st.SetNewID(func(string) store.StackID { n++; return store.StackID(fmt.Sprintf("_%032x", n)) })
	server := httptest.NewServer(s.router)
	defer server.Close()
	do := func(method, path, body string) (int, string) {
		req, _ := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", bearer["Authorization"])
		req.Header.Set("Content-Type", "application/json")
		resp, err := server.Client().Do(req)
		if err != nil {
			return 0, err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	names := []string{"one", "two", "three"}
	var mu sync.Mutex
	codes := map[string]int{}
	var wg sync.WaitGroup
	for w := range 9 {
		wg.Go(func() {
			for i := range 10 {
				name := names[(w+i)%len(names)]
				source := `engine = \"docker\" // ` + name + `\n`
				step := [][3]string{
					{http.MethodPost, "/api/stacks", `{"name":"` + name + `","pkl_content":"` + source + `"}`},
					{http.MethodPost, "/api/stacks/local/" + name + "/up", ""},
					{http.MethodPut, "/api/stacks/local/" + name, `{"pkl_content":"` + source + `"}`},
					{http.MethodGet, "/api/stacks", ""},
					{http.MethodDelete, "/api/stacks/local/" + name, `{"keep_containers":true,"confirm":"` + name + `"}`},
				}[(w*2+i)%5]
				code, body := do(step[0], step[1], step[2])
				verb := step[0] + " " + strings.Replace(step[1], name, "N", 1)
				mu.Lock()
				codes[fmt.Sprint(verb, " ", code)]++
				mu.Unlock()
				if code == 0 || code >= 500 {
					t.Errorf("%s: %d %s", verb, code, body)
				}
			}
		})
	}
	wg.Wait()
	t.Log(codes)
	list, broken, err := st.ListAll()
	if err != nil || len(broken) != 0 {
		t.Fatal(broken, err)
	}
	seen := map[string]bool{}
	for _, one := range list {
		text, err := st.ReadPkl(one.ID)
		if err != nil || seen[one.Name] || one.Name != "example" && !strings.Contains(text, "// "+one.Name) {
			t.Errorf("%s (%s): %q %v", one.Name, one.ID, text, err)
		}
		seen[one.Name] = true
	}
}
