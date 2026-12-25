//go:build linux || darwin

package server

import (
	"bytes"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/registrylogin"
	"github.com/umayr/brine/internal/testutil"
)

// Where saved registry logins meet what agents propose.

const agentRegistry = "example.test"

// savesLogin gives Brine a login for the registry of the drafts here, which the
// host's agent takes.
func (rig *proposeRig) savesLogin(hosts ...string) {
	rig.t.Helper()
	rig.host.features = []agentapi.Feature{agentapi.Feature_FEATURE_SAVED_LOGINS, agentapi.Feature_FEATURE_SAVED_HUB_LOGIN}
	login, err := registrylogin.New(agentRegistry, loginUser, loginPassword, len(hosts) == 0, hosts)
	if err != nil || rig.s.registryLogins.Save(login) != nil {
		rig.t.Fatal(err)
	}
}

// spoilLogins makes the saved logins unreadable.
func (rig *proposeRig) spoilLogins() {
	rig.t.Helper()
	if err := os.WriteFile(filepath.Join(rig.dir, registrylogin.File), []byte("{"), 0o600); err != nil {
		rig.t.Fatal(err)
	}
}

// An agent is told the same whether there is a login for a registry its draft
// names, none, or none that can be read; and checking and planning the draft,
// for the agent or for a person, sends the host no login.
func TestAnAgentLearnsOfNoSavedLogin(t *testing.T) {
	rig := newProposeRig(t)
	rig.host.features = []agentapi.Feature{agentapi.Feature_FEATURE_SAVED_LOGINS, agentapi.Feature_FEATURE_SAVED_HUB_LOGIN}
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app"), Logs: true, New: true})
	draft := draftOf("app", map[string]string{"compose.pkl": proposeRecipe(`"` + agentRegistry + `/web:2"`)})
	id := rig.saveDraft(token, draft)
	rig.mcpOn(allTools()...)
	answers := func() map[string]string {
		rig.unlimited()
		out := map[string]string{}
		for _, c := range []struct {
			method, path string
			body         any
		}{
			{"GET", "/api/agent/stacks", nil},
			{"GET", "/api/agent/stacks/app", nil},
			{"GET", "/api/agent/stacks/app/logs?container=app-web", nil},
			{"POST", "/api/agent/check", draft},
			{"GET", "/api/agent/drafts", nil},
			{"GET", "/api/agent/drafts/" + id, nil},
			{"POST", "/api/agent/drafts/" + id + "/plan", nil},
		} {
			w := rig.do(token, c.method, c.path, c.body)
			if w.Code != 200 {
				t.Fatal(c.path, w.Code, w.Body)
			}
			out[c.path] = w.Body.String()
		}
		out["plan_draft"], _ = rig.tool(token, "plan_draft", map[string]any{"draft": id})
		return out
	}
	none := answers()
	if !strings.Contains(none["plan_draft"], `"planned":true`) {
		t.Fatal("not planned:", none["plan_draft"])
	}
	for name, change := range map[string]func(){"saved": func() { rig.savesLogin() }, "unreadable": rig.spoilLogins} {
		change()
		for path, got := range answers() {
			if got != none[path] {
				t.Errorf("%s, %s: %s\nwithout a login: %s", name, path, got, none[path])
			}
		}
		rig.findings(id, rig.digest(id))
		testutil.OK(t, os.Remove(filepath.Join(rig.dir, registrylogin.File)))
	}
	for _, path := range []string{"/settings/registries", "/drafts/" + id} {
		if w := rig.do(token, "GET", path, nil); w.Code/100 == 2 {
			t.Error(path, w.Code)
		}
	}
	if len(rig.host.wire) == 0 {
		t.Fatal("no draft was sent")
	}
	for _, sent := range rig.host.wire {
		if bytes.Contains(sent, []byte(loginUser)) || bytes.Contains(sent, []byte(loginPassword)) {
			t.Error("a login was sent with a draft")
		}
	}
	if rig.host.logins != nil || rig.host.appliesNow() != 0 {
		t.Error("something was applied")
	}
}

// The person who reviews a draft is told which images it would pull with a login.
func TestTheReviewNamesTheSavedLogin(t *testing.T) {
	rig := newProposeRig(t)
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")})
	id := rig.saveDraft(token, draftOf("app", map[string]string{"compose.pkl": proposeRecipe(`"` + agentRegistry + `/web:2"`)}))
	const says, unknown = "would pull with your saved login for " + agentRegistry, "whether you saved a login for its registry cannot be read"
	for _, c := range []struct {
		name          string
		change        func()
		says, unknown bool
	}{
		{"none", func() {}, false, false},
		{"for another host", func() { rig.savesLogin("h2") }, false, false},
		{"saved", func() { rig.savesLogin() }, true, false},
		{"an agent that takes none", func() { rig.host.features = nil }, false, false},
		{"unreadable", func() { rig.savesLogin(); rig.spoilLogins() }, false, true},
	} {
		c.change()
		page := rig.findings(id, rig.digest(id))
		if strings.Contains(page, says) != c.says || strings.Contains(page, unknown) != c.unknown {
			t.Errorf("%s: %s", c.name, page)
		}
		if strings.Contains(page, loginUser) || strings.Contains(page, loginPassword) {
			t.Errorf("%s: the page has the login", c.name)
		}
	}
}

// Until a person has applied its plan, nothing is pulled for what an agent wrote,
// with a login or without: an update pulls first, so the page refuses it too.
func TestAHeldStackPullsNothingWithALogin(t *testing.T) {
	rig := newHoldRig(t)
	rig.savesLogin()
	rig.host.pull = agentRegistry + "/web:2"
	rig.apply(rig.plan())
	update := func() (body string, asked int) {
		before := rig.host.syntheticHost.sent()
		w := rig.send(rig.post(rig.owner, "/web/stacks/app/host/plan", url.Values{"action": {"update"}}))
		return w.Body.String(), rig.host.syntheticHost.sent() - before
	}
	if body, asked := update(); asked == 0 {
		t.Fatal("the update asked the host nothing:", body)
	}
	rig.accept(map[string]string{"compose.pkl": proposeRecipe(`"` + agentRegistry + `/web:2"`)})
	rig.host.logins = nil
	rig.held(agentHeld)
	if body, asked := update(); asked != 0 || !strings.Contains(body, "press Plan") {
		t.Errorf("the page's update asked %d times: %s", asked, body)
	}
	// The host here has no PullImage: a pull would panic.
	before := rig.host.syntheticHost.sent()
	w := rig.send(rig.post(rig.owner, "/web/stacks/app/host/update-pull", url.Values{}))
	if w.Code >= http.StatusInternalServerError || rig.host.syntheticHost.sent() != before || !strings.Contains(w.Body.String(), "press Plan") {
		t.Errorf("the page's pull: %d %s", w.Code, w.Body)
	}
	if rig.host.logins != nil {
		t.Error("a login was sent")
	}
	// With its plan before them, a person's deploy takes the login.
	rig.apply(rig.plan())
	if sent := rig.host.logins; len(sent) != 1 || sent[0].GetRegistry() != agentRegistry {
		t.Errorf("%d logins were sent with the deploy", len(sent))
	}
	rig.deploys(rig.ci)
}
