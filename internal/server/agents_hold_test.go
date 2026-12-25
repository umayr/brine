//go:build linux || darwin

package server

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// Nothing an agent wrote is deployed before a person has seen its plan on the
// host: these are the ways a stack deploys, and who may.

// holdRig is a rig whose host deploys, with every way in.
type holdRig struct {
	*proposeRig
	d                         *webhookDispatcher
	nightly, ci, update, dump webhooks.Trigger
	look, bedtime             webhooks.Trigger // a plan and a stop
	bot, api                  string
	calls                     int
}

func newHoldRig(t *testing.T) *holdRig {
	rig := &holdRig{proposeRig: newProposeRig(t)}
	rig.host.actions = []string{"up", "start", "stop", "restart", "down", "job", "recover"}
	rig.host.outcome, rig.host.existing = "succeeded", nil
	rig.d = rig.withTriggers()
	daily := &webhooks.DailySchedule{At: "03:00", Zone: "UTC"}
	rig.nightly = rig.trigger(rig.d, webhooks.Trigger{Name: "nightly", Action: "deploy", Enabled: true, Schedule: daily})
	rig.ci = rig.trigger(rig.d, webhooks.Trigger{Name: "ci", Action: "deploy", Enabled: true})
	rig.update = rig.trigger(rig.d, webhooks.Trigger{Name: "update", Action: webhooks.ActionUpdate, Enabled: true})
	rig.dump = rig.trigger(rig.d, webhooks.Trigger{Name: "dump", Action: webhooks.ActionBackup, Enabled: true, Schedule: daily, Job: "save", MaxAgeHours: 26})
	rig.look = rig.trigger(rig.d, webhooks.Trigger{Name: "look", Action: "plan", Enabled: true})
	rig.bedtime = rig.trigger(rig.d, webhooks.Trigger{Name: "bedtime", Action: "stop", Enabled: true, Schedule: daily})
	rig.bot = rig.agent("bot", auth.Proposal{Stacks: rig.bound("app"), New: true})
	rig.api = rig.token(t, "deployer", auth.RoleOwner)
	return rig
}

func (rig *holdRig) execute(tr webhooks.Trigger) webhooks.TriggerResult {
	// An update leaves a stopped stack alone, which is not what is asked here.
	if tr.Action == webhooks.ActionUpdate {
		up := exampleContainer("web", "running", "Up 1 hour")
		up.Name, up.Stack, up.Labels["dill.stack"] = "app-web", "app", "app"
		before := rig.host.existing
		rig.host.existing = []*agentapi.Container{up}
		defer func() { rig.host.existing = before }()
	}
	rig.calls++
	id := fmt.Sprint("run-", rig.calls)
	return rig.d.Execute(rig.t.Context(), tr, webhooks.IncomingRequest{ID: id, TriggerID: tr.ID, IdempotencyKey: id, BackupID: id})
}

// accept has a person accept a draft of these files.
func (rig *holdRig) accept(files map[string]string) {
	rig.t.Helper()
	id := rig.saveDraft(rig.bot, draftOf("app", files))
	if w := rig.page("POST", "/drafts/"+id+"/accept", rig.accepting(id)); w.Code != http.StatusSeeOther {
		rig.t.Fatal(w.Code, w.Body)
	}
}

// held checks that every way in is refused with that reason, and that the host is
// not even asked for a plan.
func (rig *holdRig) held(why string) {
	rig.t.Helper()
	// A plan is refused earlier while an apply has no answer.
	const unresolved = "unresolved_request"
	sent := rig.host.syntheticHost.sent()
	for _, tr := range []webhooks.Trigger{rig.nightly, rig.ci, rig.update, rig.dump, rig.look, rig.bedtime} {
		got := rig.execute(tr)
		if got.Reason == unresolved && tr.Action == "plan" {
			got.Reason = why
		}
		if got.Status != "rejected" || got.Reason != why {
			rig.t.Errorf("%s: %+v", tr.Name, got)
		}
	}
	for _, way := range []string{"POST up", "POST start", "POST stop", "POST restart", "POST down", "POST update/pull", "POST plan", "GET plan"} {
		method, path, _ := strings.Cut(way, " ")
		var body any
		if method == "POST" {
			body = map[string]any{}
		}
		w := rig.do(rig.api, method, "/api/stacks/app/"+path, body)
		if text := w.Body.String(); w.Code/100 == 2 || !strings.Contains(text, why) && (path != "plan" || !strings.Contains(text, unresolved)) {
			rig.t.Errorf("a token's %s: %d %s", path, w.Code, w.Body)
		}
	}
	// A session that calls the API has no plan before it either.
	if w := rig.send(rig.post(rig.owner, "/api/stacks/app/up", url.Values{})); w.Code/100 == 2 || !strings.Contains(w.Body.String(), why) {
		rig.t.Errorf("a session's up: %d %s", w.Code, w.Body)
	}
	if n := rig.host.syntheticHost.sent(); n != sent {
		rig.t.Errorf("the host was asked %d times", n-sent)
	}
}

var reviewRequest = regexp.MustCompile(`name="request" value="([0-9a-f]{32})"`)

// plan is what Plan on the stack's page answers, and the request it offers to
// apply.
func (rig *proposeRig) plan() (request string) {
	rig.t.Helper()
	return rig.request(rig.review(url.Values{}))
}

func (rig *proposeRig) review(form url.Values) string {
	rig.t.Helper()
	return rig.send(rig.post(rig.owner, "/web/stacks/app/host/plan", form)).Body.String()
}

func (rig *proposeRig) request(review string) string {
	rig.t.Helper()
	found := reviewRequest.FindStringSubmatch(review)
	if found == nil {
		rig.t.Fatal("no Apply:", review)
	}
	return found[1]
}

func (rig *proposeRig) apply(request string) {
	rig.t.Helper()
	before := rig.host.appliesNow()
	w := rig.send(rig.post(rig.owner, "/web/stacks/app/host/apply", url.Values{"request": {request}, "take_over": {"on"}}))
	if rig.host.appliesNow() != before+1 {
		rig.t.Fatal("not applied:", w.Body)
	}
}

func (rig *holdRig) deploys(tr webhooks.Trigger) {
	rig.t.Helper()
	before := rig.host.appliesNow()
	if got := rig.execute(tr); rig.host.appliesNow() != before+1 {
		rig.t.Fatalf("%s did not deploy: %+v", tr.Name, got)
	}
}

func (rig *holdRig) stackPage() string { return rig.page("GET", "/stacks/app", nil).Body.String() }

// restart starts another Brine on what the first one left.
func (rig *holdRig) restart() {
	rig.t.Helper()
	old := rig.s
	_ = old.webhooks.Close()
	stacks, err := store.NewFSStore(rig.dir)
	if err != nil {
		rig.t.Fatal(err)
	}
	cfg := config.Default()
	cfg.DataDir = rig.dir
	rig.stacks = stacks
	rig.s = New(cfg, agent.NewLocalAgent(labelEngine{}, old.agent.Dill()), stacks, nil, nil, rig.authn)
	rig.s.EnableLocalAgent(rig.host)
	rig.d = rig.withTriggers()
}

const agentHeld = "agent_source_not_planned"

func TestNothingDeploysAnAgentsSourceUnseen(t *testing.T) {
	rig := newHoldRig(t)
	rig.apply(rig.plan())
	rig.deploys(rig.ci)
	if strings.Contains(rig.stackPage(), "stack-agent-source") {
		t.Fatal("a person's own source is held")
	}

	old := rig.plan()
	rig.accept(map[string]string{"compose.pkl": proposeRecipe(`"example.test/web:2"`)})
	rig.held(agentHeld)
	page := rig.stackPage()
	i := strings.Index(page, `id="stack-agent-source"`)
	if i < 0 || !strings.Contains(page[i:i+1500], "data-host-plan-button") || !strings.Contains(page[i:i+1500], ">Plan<") {
		t.Fatal("the stack's page does not say so with Plan beside it")
	}
	rig.restart()
	rig.held(agentHeld)

	// A second one on top, and an edit of it, leave it held.
	rig.accept(map[string]string{"extra.pkl": "x = 1\n"})
	if err := rig.stacks.WriteFile("app", "extra.pkl", "x = 2\n"); err != nil {
		t.Fatal(err)
	}
	rig.held(agentHeld)
	// Applying a plan from before it does as well.
	rig.apply(old)
	rig.held(agentHeld)

	// A person has read the plan only once they apply it.
	request := rig.plan()
	rig.held(agentHeld)
	rig.apply(request)
	if strings.Contains(rig.stackPage(), "stack-agent-source") {
		t.Fatal("it is held after its plan was applied")
	}
	rig.restart()
	rig.deploys(rig.nightly)
	rig.deploys(rig.ci)
}

// Nothing the token or a session sends stands in for the button on the page.
func TestATokenCannotApplyAnAgentsPlan(t *testing.T) {
	rig := newHoldRig(t)
	rig.apply(rig.plan())
	rig.accept(map[string]string{"compose.pkl": proposeRecipe(`"example.test/web:2"`)})
	request := rig.plan()
	applied := rig.host.appliesNow()
	r := fixtureRequest("POST", "/web/stacks/app/host/apply", url.Values{"request": {request}, "take_over": {"on"}}.Encode())
	r.Header.Set("Authorization", "Bearer "+rig.api)
	if w := rig.send(r); rig.host.appliesNow() != applied {
		t.Fatal(w.Code, w.Body)
	}
	if w := rig.do(rig.api, "POST", "/api/stacks/app/update", map[string]any{"request": request}); rig.host.appliesNow() != applied {
		t.Fatal(w.Code, w.Body)
	}
	rig.held(agentHeld)
}

// A person who puts their own files back has replaced it.
func TestOwnSourceEndsTheHold(t *testing.T) {
	rig := newHoldRig(t)
	rig.apply(rig.plan())
	own := rig.source("app", "compose.pkl")
	rig.accept(map[string]string{"compose.pkl": proposeRecipe(`"example.test/web:2"`)})
	rig.held(agentHeld)
	if err := rig.stacks.WriteFile("app", "compose.pkl", own); err != nil {
		t.Fatal(err)
	}
	rig.deploys(rig.ci)
	// Once they have applied it, their next edit is not held either.
	rig.apply(rig.plan())
	if err := rig.stacks.WriteFile("app", "compose.pkl", own+"// mine\n"); err != nil {
		t.Fatal(err)
	}
	rig.deploys(rig.ci)
}

// A draft that changes nothing of what runs has a plan all the same, and a person
// can apply it.
func TestAPlanWithoutChangesEndsTheHold(t *testing.T) {
	rig := newHoldRig(t)
	rig.apply(rig.plan())
	rig.host.verb = "none"
	rig.accept(map[string]string{"compose.pkl": rig.source("app", "compose.pkl") + "// a comment\n"})
	rig.held(agentHeld)
	rig.apply(rig.plan())
	rig.deploys(rig.ci)
}

type unreadableAgents struct{}

func (unreadableAgents) AgentUnseen(string) (bool, error)        { return false, errors.New("synthetic") }
func (unreadableAgents) SourceMoved(string) (bool, error)        { return false, errors.New("synthetic") }
func (unreadableAgents) AgentSourceSeen(string, time.Time) error { return errors.New("synthetic") }

// Not knowing whether an agent wrote it is no permission.
func TestAnUnreadableMarkHolds(t *testing.T) {
	rig := newHoldRig(t)
	rig.apply(rig.plan())
	rig.s.hostDeploys().Agents = unreadableAgents{}
	rig.held("agent_source_unknown")
	if page := rig.stackPage(); !strings.Contains(page, "Whether an agent wrote its source cannot be read") {
		t.Error("the page does not say so")
	}
	// A person still can, with the plan before them.
	rig.apply(rig.plan())
	rig.held("agent_source_unknown")
}

// A person's Stop and Down, and deleting the stack, go by the containers' labels:
// the host is sent nothing an agent wrote, and the review says so.
func TestAHeldStackCanBeStoppedAndDeleted(t *testing.T) {
	rig := newHoldRig(t)
	rig.host.existing = []*agentapi.Container{{Id: "id-app", Name: "app-web", Stack: "app", State: "running"}}
	rig.apply(rig.plan())
	rig.accept(map[string]string{"compose.pkl": proposeRecipe(`"example.test/web:2"`)})
	bare := func(action string) {
		t.Helper()
		rig.host.syntheticHost.mu.Lock()
		defer rig.host.syntheticHost.mu.Unlock()
		if last := rig.host.last; last.GetRecipe() != nil || strings.ToLower(last.GetAction().String()) != "deploy_action_"+action {
			t.Errorf("%s sent %v", action, last)
		}
	}
	for _, action := range []string{"stop", "down"} {
		review := rig.review(url.Values{"action": {action}})
		if !strings.Contains(review, "so nothing reads them") {
			t.Errorf("the review of %s does not say so: %s", action, review)
		}
		rig.apply(rig.request(review))
		bare(action)
		rig.held(agentHeld)
	}
	// One service would need the source to be told from the others.
	if w := rig.send(rig.post(rig.owner, "/containers/id-app/stop", url.Values{})); w.Code/100 == 2 && !strings.Contains(w.Body.String(), "Stop on the stack") {
		t.Error("one container's stop:", w.Code, w.Body)
	}
	if w := rig.do(rig.api, "DELETE", "/api/stacks/app", map[string]any{"remove_containers": true, "confirm": "app"}); w.Code/100 != 2 {
		t.Fatal("delete:", w.Code, w.Body)
	}
	bare("down")
}

// Only an apply that succeeded ends the hold: not one that deployed nothing, or
// some of it, or whose end nobody knows, whatever happened to Brine meanwhile.
func TestOnlyASuccessfulApplyEndsTheHold(t *testing.T) {
	for _, outcome := range []string{"declined", "failed", "partial", "unknown", ""} {
		t.Run("outcome "+outcome, func(t *testing.T) {
			rig := newHoldRig(t)
			rig.apply(rig.plan())
			rig.accept(map[string]string{"compose.pkl": proposeRecipe(`"example.test/web:2"`)})
			rig.host.outcome = outcome
			request := rig.plan()
			rig.apply(request)
			rig.held(agentHeld)
			rig.restart()
			rig.held(agentHeld)
			if outcome != "unknown" && outcome != "" {
				return
			}
			// The host answers later what became of it.
			ask := func(status string) {
				rig.host.syntheticHost.mu.Lock()
				rig.host.status = status
				rig.host.syntheticHost.mu.Unlock()
				rig.page("GET", "/web/stacks/app/host/status?request="+request, nil)
			}
			ask("unknown")
			rig.held(agentHeld)
			ask("succeeded")
			rig.host.outcome = "succeeded"
			rig.deploys(rig.nightly)
		})
	}
}

// Nor does an apply that succeeded late end the hold of a draft accepted since.
func TestALateSuccessIsOfItsOwnSource(t *testing.T) {
	rig := newHoldRig(t)
	rig.apply(rig.plan())
	rig.accept(map[string]string{"compose.pkl": proposeRecipe(`"example.test/web:2"`)})
	rig.host.outcome = ""
	request := rig.plan()
	rig.apply(request)
	rig.accept(map[string]string{"compose.pkl": proposeRecipe(`"example.test/web:3"`)})
	rig.host.syntheticHost.mu.Lock()
	rig.host.outcome, rig.host.status = "succeeded", "succeeded"
	rig.host.syntheticHost.mu.Unlock()
	rig.page("GET", "/web/stacks/app/host/status?request="+request, nil)
	rig.held(agentHeld)
}

// Nor does one of a plan of other files than the stack has by then: nobody has
// planned those.
func TestAnEditAfterThePlanKeepsTheHold(t *testing.T) {
	const wrote, without = "x = 1 // agent\n", "x = 1\n"
	for name, step := range map[string]struct{ before, after func(rig *holdRig) error }{
		"the agent's line is saved back": {
			func(rig *holdRig) error { return rig.stacks.WriteFile("app", "extra.pkl", without) },
			func(rig *holdRig) error { return rig.stacks.WriteFile("app", "extra.pkl", wrote) },
		},
		"the entrypoint is switched": {
			func(rig *holdRig) error {
				return rig.stacks.WriteFile("app", "other.pkl", proposeRecipe(`"example.test/web:1"`))
			},
			func(rig *holdRig) error { return rig.stacks.SetEntrypoint("app", "other.pkl") },
		},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newHoldRig(t)
			rig.apply(rig.plan())
			rig.accept(map[string]string{"extra.pkl": wrote})
			if err := step.before(rig); err != nil {
				t.Fatal(err)
			}
			request := rig.plan()
			if err := step.after(rig); err != nil {
				t.Fatal(err)
			}
			rig.apply(request)
			rig.held(agentHeld)
			// The plan of what is there now ends it.
			rig.apply(rig.plan())
			rig.deploys(rig.ci)
		})
	}
}

// The mark is of the stack, not of the names its files had.
func TestMovingAnAgentsFileKeepsTheHold(t *testing.T) {
	rig := newHoldRig(t)
	rig.apply(rig.plan())
	const text = "x = 1\n"
	rig.accept(map[string]string{"extra.pkl": text})
	rig.held(agentHeld)
	if err := errors.Join(rig.stacks.WriteFile("app", "moved.pkl", text), rig.stacks.DeleteFile("app", "extra.pkl")); err != nil {
		t.Fatal(err)
	}
	rig.held(agentHeld)
	rig.apply(rig.plan())
	rig.deploys(rig.ci)
}

// Brine evaluates recipes itself as well, some of it as soon as a page opens.
// While a stack is held it does so for none of these, so what an agent wrote sends
// no variable anywhere.
func TestBrineDoesNotEvaluateAHeldSource(t *testing.T) {
	rig := newHoldRig(t)
	runner := rig.s.agent.Dill()
	runner.ResolveStack = func(path string) (string, error) { return filepath.Base(filepath.Dir(path)), nil }
	// Each start of Pkl leaves a line.
	runs, real := filepath.Join(t.TempDir(), "runs"), runner.InProcess.PklPath
	counted := filepath.Join(t.TempDir(), "pkl")
	if err := os.WriteFile(counted, fmt.Appendf(nil, "#!/bin/sh\necho run >> '%s'\nexec '%s' \"$@\"\n", runs, real), 0o700); err != nil {
		t.Fatal(err)
	}
	runner.InProcess.PklPath = counted
	started := func() int {
		data, _ := os.ReadFile(runs)
		return strings.Count(string(data), "\n")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var connections atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			c.Close()
		}
	}()

	recipe := proposeRecipe(`read("https://` + ln.Addr().String() + `/" + read("env:BRINE_VAR_IMAGE")).text`)
	ways := map[string]func() *httptest.ResponseRecorder{
		"a token's validate": func() *httptest.ResponseRecorder {
			return rig.do(rig.api, "GET", "/api/stacks/app/validate", nil)
		},
		"the page's saved check": func() *httptest.ResponseRecorder {
			return rig.send(rig.post(rig.owner, "/web/stacks/app/validate/saved", url.Values{}))
		},
		"the page's own saved check": func() *httptest.ResponseRecorder {
			return rig.send(rig.post(rig.owner, "/web/stacks/app/validate/saved", url.Values{"live": {"1"}}))
		},
		"the editor's Validate": func() *httptest.ResponseRecorder {
			return rig.send(rig.post(rig.owner, "/web/stacks/app/validate", url.Values{"pkl_content": {recipe}, "active_file": {"compose.pkl"}}))
		},
		"the editor's live check": func() *httptest.ResponseRecorder {
			return rig.send(rig.post(rig.owner, "/web/stacks/app/validate", url.Values{"live": {"1"}, "pkl_content": {recipe}, "active_file": {"compose.pkl"}}))
		},
		"the list of jobs": func() *httptest.ResponseRecorder { return rig.page("GET", "/web/stacks/app/jobs", nil) },
	}
	// They do evaluate a person's own.
	for name, ask := range ways {
		before := started()
		if w := ask(); started() == before {
			t.Fatalf("%s does not evaluate at all: %d %s", name, w.Code, w.Body)
		}
	}
	rig.apply(rig.plan())
	rig.accept(map[string]string{"compose.pkl": recipe})
	before, reached := started(), connections.Load()
	for name, ask := range ways {
		w := ask()
		if !strings.Contains(w.Body.String(), "nobody has applied a plan of it yet") {
			t.Errorf("%s does not say why: %d %s", name, w.Code, w.Body)
		}
		if n := started(); n != before {
			t.Errorf("%s evaluated the held source", name)
			before = n
		}
	}
	for _, path := range []string{"/stacks/app", "/web/stacks/app/history", "/stacks"} {
		if w := rig.page("GET", path, nil); w.Code != http.StatusOK || started() != before {
			t.Errorf("%s: %d, evaluated %d times", path, w.Code, started()-before)
		}
	}
	// A second draft on top is checked against it, without the network.
	id := rig.saveDraft(rig.bot, draftOf("app", map[string]string{"extra.pkl": "x = 1\n"}))
	if w := rig.page("GET", "/drafts/"+id, nil); w.Code != http.StatusOK {
		t.Error(w.Code, w.Body)
	}
	if n := connections.Load(); n != reached {
		t.Errorf("%d connections were made", n-reached)
	}
}
