//go:build linux || darwin

package server

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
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
	rig.bot = rig.agent("bot", auth.Proposal{Stacks: rig.bound("app"), New: true})
	rig.api = rig.token(t, "deployer", auth.RoleOwner)
	return rig
}

func (rig *holdRig) execute(tr webhooks.Trigger) webhooks.TriggerResult {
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
	sent := rig.host.syntheticHost.sent()
	for _, tr := range []webhooks.Trigger{rig.nightly, rig.ci, rig.update, rig.dump} {
		if got := rig.execute(tr); got.Status != "rejected" || got.Reason != why {
			rig.t.Errorf("%s: %+v", tr.Name, got)
		}
	}
	for _, path := range []string{"up", "start", "restart", "update/pull"} {
		if w := rig.do(rig.api, "POST", "/api/stacks/app/"+path, map[string]any{}); w.Code/100 == 2 || !strings.Contains(w.Body.String(), why) {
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
	body := rig.send(rig.post(rig.owner, "/web/stacks/app/host/plan", url.Values{})).Body.String()
	found := reviewRequest.FindStringSubmatch(body)
	if found == nil {
		rig.t.Fatal("no Apply:", body)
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

// Stopping deploys nothing, and deleting the stack takes nothing from its source.
func TestAHeldStackCanBeStoppedAndDeleted(t *testing.T) {
	rig := newHoldRig(t)
	rig.apply(rig.plan())
	rig.accept(map[string]string{"compose.pkl": proposeRecipe(`"example.test/web:2"`)})
	if w := rig.do(rig.api, "POST", "/api/stacks/app/stop", map[string]any{}); w.Code/100 != 2 {
		t.Error("stop:", w.Code, w.Body)
	}
	if w := rig.do(rig.api, "DELETE", "/api/stacks/app", map[string]any{"remove_containers": true, "confirm": "app"}); w.Code/100 != 2 {
		t.Fatal("delete:", w.Code, w.Body)
	}
	rig.host.syntheticHost.mu.Lock()
	defer rig.host.syntheticHost.mu.Unlock()
	if rig.host.last.GetRecipe() != nil {
		t.Error("the down was sent the agent's recipe")
	}
}
