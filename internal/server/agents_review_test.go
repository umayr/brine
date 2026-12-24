//go:build linux || darwin

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agents"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/auth/oidctest"
	"github.com/umayr/brine/internal/webhooks"
)

// unlimited forgets what each token did, where the limits are not the subject.
func (rig *proposeRig) unlimited() {
	old := rig.s.agents.Service
	rig.s.agents.Service = &agents.Service{Stacks: old.Stacks, Drafts: old.Drafts, Dill: old.Dill, Deploy: old.Deploy, Host: old.Host, Variables: old.Variables}
}

// findings is what the draft's page asks for once it is open.
func (rig *proposeRig) findings(id, digest string) string {
	rig.t.Helper()
	w := rig.page("POST", "/drafts/"+id+"/review", url.Values{"digest": {digest}})
	if w.Code != 200 {
		rig.t.Fatal(w.Code, w.Body)
	}
	return w.Body.String()
}

// accepting is the form of a page that showed the findings.
func (rig *proposeRig) accepting(id string) url.Values {
	digest := rig.digest(id)
	return url.Values{"digest": {digest}, "reviewed": {digest}}
}

// Every changed line is on the page, the removed ones too, whatever the number
// of files and their size.
func TestTheReviewShowsEveryChangedLine(t *testing.T) {
	many := func(n int, line string) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "// %s %d\n", line, i)
		}
		return b.String()
	}
	for name, c := range map[string]struct{ before, after map[string]string }{
		"nine files": func() (c struct{ before, after map[string]string }) {
			c.before, c.after = map[string]string{}, map[string]string{}
			for i := range 9 {
				c.before[fmt.Sprintf("f%d.pkl", i)] = fmt.Sprintf("// gone-%d\n", i)
				c.after[fmt.Sprintf("f%d.pkl", i)] = fmt.Sprintf("// came-%d\n", i)
			}
			return c
		}(),
		"300 lines":  {map[string]string{"a.pkl": many(300, "same") + "// gone-0\n"}, map[string]string{"a.pkl": many(300, "same") + "// came-0\n"}},
		"300 others": {map[string]string{"a.pkl": many(300, "gone")}, map[string]string{"a.pkl": many(300, "came")}},
		"5000 others": {map[string]string{"a.pkl": many(5000, "gone")},
			map[string]string{"a.pkl": many(5000, "came")}},
		"20 KiB": {map[string]string{"a.pkl": "// gone-" + strings.Repeat("x", 20<<10) + "-gone-end\n"}, map[string]string{"a.pkl": "// came-0\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newProposeRig(t)
			token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")})
			for file, text := range c.before {
				if err := rig.stacks.WriteFile("app", file, text); err != nil {
					t.Fatal(err)
				}
			}
			id := rig.saveDraft(token, draftOf("app", c.after))
			body := html.UnescapeString(rig.page("GET", "/drafts/"+id, nil).Body.String())
			for file := range c.before {
				for sign, text := range map[string]string{"-": c.before[file], "+": c.after[file]} {
					other := strings.Split(map[string]string{"-": c.after[file], "+": c.before[file]}[sign], "\n")
					for line := range strings.Lines(text) {
						line = strings.TrimSuffix(line, "\n")
						if !slices.Contains(other, line) && !strings.Contains(body, ">"+sign+" "+line+"<") {
							t.Fatalf("%s: the page lacks %s %.60s", file, sign, line)
						}
					}
				}
			}
			if !strings.Contains(body, `form="draft-accept"`) {
				t.Fatal("Accept is not offered")
			}
			if w := rig.page("POST", "/drafts/"+id+"/accept", rig.accepting(id)); w.Code != 303 {
				t.Fatal(w.Code)
			}
		})
	}
}

// What cannot be shown cannot be accepted, from the page or without it.
func TestAnUnshownChangeIsNotAccepted(t *testing.T) {
	for name, c := range map[string]struct {
		before []byte
		after  string
	}{
		"not text":       {[]byte("\x00\xff\x01"), "x = 1\n"},
		"too many lines": {[]byte("x\n"), strings.Repeat("\n", 200_000)},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newProposeRig(t)
			token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")})
			if err := rig.stacks.WriteFileBytes("app", "data.txt", c.before); err != nil {
				t.Fatal(err)
			}
			id := rig.saveDraft(token, draftOf("app", map[string]string{"data.txt": c.after}))
			body := rig.page("GET", "/drafts/"+id, nil).Body.String()
			if !strings.Contains(body, "Not all of data.txt can be shown") || strings.Contains(body, "/accept") {
				t.Fatal("Accept is offered, or why not is not said")
			}
			if w := rig.page("POST", "/drafts/"+id+"/accept", rig.accepting(id)); w.Code != 409 {
				t.Fatal(w.Code)
			}
			if rig.source("app", "data.txt") != string(c.before) {
				t.Fatal("the file changed")
			}
		})
	}
}

// Findings are of the draft on the page or not at all, and Accept needs them.
func TestFindingsAreOfTheDraftOnThePage(t *testing.T) {
	rig := newProposeRig(t)
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")})
	id := rig.saveDraft(token, draftOf("app", map[string]string{"compose.pkl": proposeRecipe(`"example.test/harmless:1"`)}))
	seen := rig.digest(id)
	if got := rig.findings(id, seen); !strings.Contains(got, `data-reviewed="`+seen+`"`) {
		t.Fatal(got)
	}
	body := rig.page("GET", "/drafts/"+id, nil).Body.String()
	if button := body[:strings.Index(body, ">Accept<")]; !strings.Contains(button[strings.LastIndex(button, "<button"):], " disabled") {
		t.Error("Accept is offered before there are findings")
	}
	if w := rig.page("POST", "/drafts/"+id+"/accept", url.Values{"digest": {seen}}); w.Code != 409 {
		t.Fatal("accepted without findings", w.Code)
	}
	// Another text takes its place while the page is open.
	rig.ok(token, "PUT", "/api/agent/drafts/"+id, draftOf("app", map[string]string{"compose.pkl": proposeRecipe(`"example.test/other:1"`)}))
	for _, digest := range []string{seen, ""} {
		if got := rig.findings(id, digest); !strings.Contains(got, "changed since") || strings.Contains(got, "data-reviewed") || strings.Contains(got, "example.test") {
			t.Errorf("findings of another draft: %s", got)
		}
	}
	// A check that fails is said, and leaves the choice to the person.
	rig.s.agents.Dill.InProcess.PklPath = filepath.Join(t.TempDir(), "gone")
	if got := rig.findings(id, rig.digest(id)); !strings.Contains(got, "data-reviewed") || !strings.Contains(got, "Not checked") || strings.Contains(got, `data-unchecked=""`) {
		t.Error(got)
	}
	if rig.host.syntheticHost.sent() != 0 {
		t.Fatal("something was deployed")
	}
}

// The warnings are on the page before anything is checked, so nothing a recipe
// does to its check takes them away. Each names its file and line.
func TestTheWarningsNeedNoCheck(t *testing.T) {
	rig := newProposeRig(t)
	rig.s.agents.Dill.InProcess.PklPath = filepath.Join(t.TempDir(), "gone")
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")})
	if err := rig.stacks.WriteFile("app", "old.pkl", "import \"pkl:reflect\"\nx = read(\"old\" + \".txt\")\n"); err != nil {
		t.Fatal(err)
	}
	const (
		reads   = "Reads something, or has the word"
		imports = "Imports by an address it does not write out"
		place   = "Can learn the folder it runs in"
		script  = "Begins with a line that Pkl skips"
		hidden  = "Holds characters that do not show"
	)
	for name, c := range map[string]struct {
		file, text, want string
		line             int
	}{
		"reflects":  {"extra.pkl", "\nimport \"pkl:reflect\"\n", place, 2},
		"worked":    {"extra.pkl", "a = 1\n\nx = read(\"a\" + \"b\")\n", reads, 3},
		"dressed":   {"extra.pkl", "x = read?;(\"env:BRINE_VAR_\" + \"UNREAD\")\n", reads, 1},
		"uri":       {"extra.pkl", "x = read(\"schema.pkl\").uri\n", place, 1},
		"resource":  {"extra.pkl", "x = \"\\(read(\"schema.pkl\"))\"\n", reads, 1},
		"comment":   {"extra.pkl", "// read this\n", reads, 1},
		"text":      {"x.txt", "x = read(it)\n", reads, 1},
		"imports":   {"extra.pkl", "x = import(\"schema.pkl\")\n", imports, 1},
		"script":    {"extra.pkl", "#!/usr/bin/env pkl \"\"\"\nx = 1\n", script, 1},
		"invisible": {"extra.pkl", "x = \"a\u200bb\"\n", hidden, 0},
	} {
		id := rig.saveDraft(token, draftOf("app", map[string]string{c.file: c.text}))
		page := html.UnescapeString(rig.page("GET", "/drafts/"+id, nil).Body.String())
		place := c.file
		if c.line > 0 {
			place = fmt.Sprintf("%s:%d", c.file, c.line)
		}
		warnings, _, _ := strings.Cut(page, `id="draft-findings"`)
		if !strings.Contains(warnings, `id="draft-marks"`) || !strings.Contains(warnings, c.want) || !strings.Contains(warnings, ">"+place+"<") || strings.Contains(warnings, "old.pkl") {
			t.Errorf("%s: %s", name, warnings[strings.Index(warnings, "Draft actions"):])
		}
		if got := rig.findings(id, rig.digest(id)); !strings.Contains(got, "Not checked") {
			t.Error("the check did not fail", got)
		}
		if w := rig.page("POST", "/drafts/"+id+"/discard", url.Values{}); w.Code != 303 {
			t.Fatal(w.Code)
		}
	}
	// One of its own files is said, and no warning; so is a variable it is not
	// given.
	id := rig.saveDraft(token, draftOf("app", map[string]string{"extra.pkl": "x = read(\"schema.pkl\").text\ny = read?(\"env:BRINE_VAR_UNREAD\")\n"}))
	page := rig.page("GET", "/drafts/"+id, nil).Body.String()
	if strings.Contains(page, "draft-marks") || !strings.Contains(page, `id="draft-own-files"`) || !strings.Contains(page, `id="draft-not-given"`) || !strings.Contains(page, "<code>UNREAD</code>") {
		t.Error(page)
	}
}

// After Accept the stack's page leads on to Plan.
func TestAcceptLeadsToPlan(t *testing.T) {
	rig := newProposeRig(t)
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")})
	id := rig.saveDraft(token, draftOf("app", map[string]string{"compose.pkl": proposeRecipe(`"example.test/web:2"`)}))
	w := rig.page("POST", "/drafts/"+id+"/accept", rig.accepting(id))
	next := w.Header().Get("Location")
	if body := rig.page("GET", next, nil).Body.String(); next != "/stacks/app?accepted=1" || !strings.Contains(body, `id="stack-agent-source"`) || !strings.Contains(body, "until a person has applied its plan") {
		t.Fatal(next, "does not lead to Plan")
	}
}

// ---------------------------------------------------------------- values

// Whatever a recipe does with a variable, an agent without the right is never
// told its value: not by a check, by an error or by a plan.
func TestAnAgentLearnsNoValueOfAVariable(t *testing.T) {
	rig := newProposeRig(t)
	for name, value := range map[string]string{"PORT": "84437", "FLAG": "false", "RATE": "2.75"} {
		if err := rig.s.agent.Dill().Variables.Set("app", name, value, false); err != nil {
			t.Fatal(err)
		}
	}
	all := `read("env:BRINE_VAR_IMAGE") + ":" + read("env:BRINE_VAR_PORT") + ":" + read("env:BRINE_VAR_FLAG") + ":" + read("env:BRINE_VAR_RATE")`
	if err := rig.stacks.WriteFile("app", "compose.pkl", proposeRecipe(all)); err != nil {
		t.Fatal(err)
	}
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app"), Logs: true, New: true})
	may := rig.agent("may", auth.Proposal{Stacks: rig.bound("app"), Values: true})
	reversed := func(s string) string { r := []rune(s); slices.Reverse(r); return string(r) }
	hidden := []string{givenValue, reversed(givenValue), "84437", "73448", "2.75", "5.2", "false:", givenValue[:5] + "|"}
	for name, image := range map[string]string{
		"as it is":  `(` + all + `)`,
		"reversed":  `(` + all + `).reverse()`,
		"cut":       `read("env:BRINE_VAR_IMAGE").take(5) + "|"`,
		"in error":  `throw((` + all + `).reverse())`,
		"as number": `read("env:BRINE_VAR_PORT").toInt().toString()`,
	} {
		draft := draftOf("app", map[string]string{"compose.pkl": proposeRecipe(image)})
		w := rig.do(token, "POST", "/api/agent/check", draft)
		if w.Code != 200 && w.Code != 422 {
			t.Fatal(name, w.Code, w.Body)
		}
		id := rig.saveDraft(token, draft)
		sent := len(rig.host.sent)
		plan := rig.do(token, "POST", "/api/agent/drafts/"+id+"/plan", nil)
		for _, value := range hidden {
			if strings.Contains(w.Body.String(), value) {
				t.Errorf("%s: the check shows %s: %s", name, value, w.Body)
			}
			if strings.Contains(plan.Body.String(), value) {
				t.Errorf("%s: the plan shows %s: %s", name, value, plan.Body)
			}
		}
		if len(rig.host.sent) != sent || name != "in error" && !strings.Contains(plan.Body.String(), "may not read variables") {
			t.Errorf("%s: planned: %s", name, plan.Body)
		}
		if w := rig.page("POST", "/drafts/"+id+"/discard", url.Values{}); w.Code != 303 {
			t.Fatal(w.Code)
		}
		rig.unlimited()
	}
	check := func(token string) map[string]any {
		return rig.ok(token, "POST", "/api/agent/check", draftOf("app", map[string]string{"extra.pkl": "x = 1\n"}))
	}
	got := check(token)
	if !strings.Contains(fmt.Sprint(got["asks_for"]), "<IMAGE>:11111:true:1.11") || !strings.Contains(fmt.Sprint(got["note"]), "stand-ins") {
		t.Errorf("got %v", got)
	}
	// With the right, everything is real and nothing says otherwise.
	got = check(may)
	if !strings.Contains(fmt.Sprint(got["asks_for"]), givenValue+":84437:false:2.75") || strings.Contains(fmt.Sprint(got["note"]), "stand-ins") {
		t.Errorf("got %v", got)
	}
	id := rig.saveDraft(may, draftOf("app", map[string]string{"extra.pkl": "x = 1\n"}))
	if plan := rig.ok(may, "POST", "/api/agent/drafts/"+id+"/plan", nil); plan["planned"] != true {
		t.Error(plan)
	}
	if n := len(rig.host.sent); n == 0 || rig.host.sent[n-1].Variables["BRINE_VAR_PORT"] != "84437" {
		t.Error("the plan was not made with the real values")
	}
	// So does the owner's page, whoever wrote the draft.
	id = rig.saveDraft(token, draftOf("app", map[string]string{"compose.pkl": proposeRecipe(`"now-" + ` + all)}))
	if page := rig.findings(id, rig.digest(id)); !strings.Contains(page, "now-"+givenValue) {
		t.Error("the owner's page does not use the real values:", page)
	}
	if n := len(rig.host.sent); rig.host.sent[n-1].Variables["BRINE_VAR_PORT"] != "84437" {
		t.Error("the owner's plan was not made with the real values")
	}
}

// A draft that reads no variable is planned, and the host is given none.
func TestAPlanWithoutValuesIsGivenNone(t *testing.T) {
	rig := newProposeRig(t)
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")})
	plan := func(image string) map[string]any {
		id := rig.saveDraft(token, draftOf("app", map[string]string{"compose.pkl": proposeRecipe(image)}))
		return rig.ok(token, "POST", "/api/agent/drafts/"+id+"/plan", nil)
	}
	if got := plan(`"example.test/web:2"`); got["planned"] != true || len(rig.host.sent) != 1 || len(rig.host.sent[0].Variables) != 0 {
		t.Fatal(got, rig.host.sent)
	}
	// One that could read them unseen is not.
	for _, image := range []string{`read?("env:BRINE_VAR_" + "IMAGE") ?? "x"`, `"x\(read*("env:*").length)"`, `read("env:%42RINE_VAR_IMAGE")`} {
		if got := plan(image); got["planned"] != false {
			t.Errorf("%s: %v", image, got)
		}
	}
	if len(rig.host.sent) != 1 {
		t.Error("the host was asked")
	}
}

// What runs now can hold what an agent may not know, so its plan leaves the old
// values out, but for images and ports.
func TestAnAgentsPlanLeavesOldValuesOut(t *testing.T) {
	rig := newProposeRig(t)
	rig.host.answer.GetPlan().Changes[0].Fields = []*agentapi.PlannedField{
		{Name: "image", Before: "old-image", After: "new-image"},
		{Name: "port.80/tcp", Before: "old-port", After: "new-port"},
		{Name: "command", Before: `["serve" "--password=old-secret"]`, After: "new-command"},
		{Name: "label.auth", After: "new-label"},
		{Name: "volume./data", Before: "/srv/old-folder", After: ""},
	}
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app"), Values: true})
	id := rig.saveDraft(token, draftOf("app", map[string]string{"compose.pkl": proposeRecipe(`"x"`)}))
	text := rig.do(token, "POST", "/api/agent/drafts/"+id+"/plan", nil).Body.String()
	for _, want := range []string{"old-image", "new-image", "old-port", "new-port", "new-command", "new-label", "volume./data"} {
		if !strings.Contains(text, want) {
			t.Errorf("the plan lacks %s: %s", want, text)
		}
	}
	for _, hidden := range []string{"old-secret", "old-folder"} {
		if strings.Contains(text, hidden) {
			t.Errorf("the plan shows %s", hidden)
		}
	}
	if n := strings.Count(text, "changes; old value not shown"); n != 2 {
		t.Errorf("%d fields say so: %s", n, text)
	}
	// A person sees them.
	if page := rig.findings(id, rig.digest(id)); !strings.Contains(page, "old-secret") {
		t.Error("the owner does not see the old value")
	}
}

// ---------------------------------------------------------------- who and when

// withTriggers gives the rig real webhooks, whose dispatcher deploys to its host.
func (rig *proposeRig) withTriggers() *webhookDispatcher {
	rig.t.Helper()
	svc, err := webhooks.Open(webhooks.Config{Directory: filepath.Join(rig.dir, "webhooks"), EncryptionKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		rig.t.Fatal(err)
	}
	rig.t.Cleanup(func() { _ = svc.Close() })
	runner := rig.s.agent.Dill()
	runner.Engine, runner.Socket = "docker", filepath.Join(rig.dir, "no.sock")
	d := &webhookDispatcher{s: rig.s}
	rig.s.webhooks, rig.s.webhookDispatcher = svc, d
	rig.s.web.EnableWebhooks(svc, d)
	return d
}

func (rig *proposeRig) trigger(d *webhookDispatcher, t webhooks.Trigger) webhooks.Trigger {
	rig.t.Helper()
	st, err := rig.stacks.Get("app")
	if err != nil {
		rig.t.Fatal(err)
	}
	t.StackID, t.TargetID = webhookStackID(st), d.localTargetID()
	saved, _, err := rig.s.webhooks.SaveTrigger(rig.t.Context(), t)
	if err != nil {
		rig.t.Fatal(err)
	}
	return saved
}

// Whoever made the token and whoever accepted the draft are both its authors:
// neither is the second person for what a trigger then plans.
func TestAnAgentIsNoSecondPerson(t *testing.T) {
	provider := oidctest.New(t)
	rig := newProposeRigWith(t, func(f *classFixture) {
		secret := filepath.Join(t.TempDir(), "client-secret")
		if err := os.WriteFile(secret, []byte(oidctest.ClientSecret), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := f.authn.EnableOIDC(auth.OIDCConfig{PublicURL: "http://127.0.0.1:8080", Issuer: provider.URL, ClientID: oidctest.ClientID, ClientSecretFile: secret, OwnerGroup: "owners"}); err != nil {
			t.Fatal(err)
		}
	})
	rig.host.actions = []string{"up", "recover"}
	d := rig.withTriggers()
	trigger := rig.trigger(d, webhooks.Trigger{Name: "ci", Action: "deploy", Enabled: true})
	people := &ssoServer{rig.classFixture, provider}
	ada, _ := people.sso(t, "u-a", "ada", "owners")
	carol, _ := people.sso(t, "u-c", "carol", "owners")
	// Ada makes the token and the local owner accepts.
	made := rig.send(rig.submit(ada, "/settings/tokens", url.Values{"name": {"bot"}, "role": {"propose"}, "days": {"30"}, "stack": {"app"}}))
	found := regexp.MustCompile(`<code>([^<]{20,})</code>`).FindStringSubmatch(made.Body.String())
	if found == nil {
		t.Fatal(made.Code, made.Body)
	}
	token := found[1]
	id := rig.saveDraft(token, draftOf("app", map[string]string{"compose.pkl": proposeRecipe(`"example.test/web:2"`)}))
	if w := rig.page("POST", "/drafts/"+id+"/accept", rig.accepting(id)); w.Code != 303 {
		t.Fatal(w.Code, w.Body)
	}
	// A person applies its plan, so that triggers may plan it again. Nobody
	// approved that.
	rig.host.existing, rig.host.outcome = nil, "succeeded"
	rig.apply(rig.plan())
	applied := rig.host.appliesNow()
	if err := rig.stacks.SetApproval("app", true, "carol"); err != nil {
		t.Fatal(err)
	}
	if by, err := rig.stacks.Changers("app"); err != nil || !slices.Equal(by, []string{auth.LocalOwner, "sso:ada"}) {
		t.Fatal("authors:", by, err)
	}
	d.Execute(t.Context(), trigger, webhooks.IncomingRequest{ID: "one", TriggerID: trigger.ID, IdempotencyKey: "one"})
	waiting, err := rig.s.hostDeploys().Waiting("app")
	if err != nil || waiting == nil || rig.host.appliesNow() != applied {
		t.Fatal("the trigger's plan does not wait", waiting, err)
	}
	apply := func(p principal) string {
		return rig.send(rig.submit(p, "/web/stacks/app/host/apply", url.Values{"request": {waiting.RequestID}})).Body.String()
	}
	for who, p := range map[string]principal{"the token's maker": ada, "who accepted": rig.owner} {
		if got := apply(p); !strings.Contains(got, "another person has to approve it") || rig.host.appliesNow() != applied {
			t.Errorf("%s approves it: %s", who, got)
		}
	}
	// Carol is one. The synthetic host then stops at the next check, since it
	// gives every upload the same digest.
	if got := apply(carol); strings.Contains(got, "another person") || !strings.Contains(got, "plan again") {
		t.Errorf("nobody can approve it: %s", got)
	}
}

// ---------------------------------------------------------------- load

// All tokens together have 20 plans of a stack in an hour, unless they may read
// the values that a plan can confirm.
func TestPlansThatCanConfirmAGuessAreFew(t *testing.T) {
	rig := newProposeRig(t)
	// Each token makes only so many calls at once, and plans one draft of a stack.
	planner := func(token, stack string) func() (int, string) {
		id := rig.saveDraft(token, draftOf(stack, map[string]string{"compose.pkl": proposeRecipe(`"example.test/web:4711"`)}))
		return func() (int, string) {
			w := rig.do(token, "POST", "/api/agent/drafts/"+id+"/plan", nil)
			return w.Code, w.Body.String()
		}
	}
	for i, n := range []int{8, 8, 4} {
		plan := planner(rig.agent(fmt.Sprint("bot-", i), auth.Proposal{Stacks: rig.bound("app")}), "app")
		for range n {
			if code, body := plan(); code != 200 || !strings.Contains(body, `"planned":true`) {
				t.Fatal(i, code, body)
			}
		}
	}
	last := rig.agent("last", auth.Proposal{Stacks: rig.bound("app", "other")})
	asked := len(rig.host.sent)
	if code, body := planner(last, "app")(); code != http.StatusTooManyRequests || !strings.Contains(body, "20 times in the last hour") || len(rig.host.sent) != asked {
		t.Fatal("a 21st plan:", code, body)
	}
	if code, body := planner(last, "other")(); code != 200 {
		t.Error("another stack:", code, body)
	}
	if code, body := planner(rig.agent("may", auth.Proposal{Stacks: rig.bound("app"), Values: true}), "app")(); code != 200 {
		t.Error("a token that may read values:", code, body)
	}
	if form := rig.page("GET", "/settings/tokens", nil).Body.String(); !strings.Contains(form, "A plan can still confirm a guess of a value, at most 20 an hour for each stack") {
		t.Error("the token's form does not say so")
	}
}

// Two drafts are never evaluated at the same time, whoever asks.
func TestOneDraftIsEvaluatedAtATime(t *testing.T) {
	rig := newProposeRig(t)
	real := rig.s.agents.Dill.InProcess.PklPath
	dir := t.TempDir()
	script := "#!/bin/sh\nfor last; do :; done\nif grep -q 'slow-one' \"$last\"; then touch " + dir + "/started; while [ ! -e " + dir + "/go ]; do sleep 0.05; done; fi\nexec " + real + " \"$@\"\n"
	slow := filepath.Join(dir, "pkl")
	if err := os.WriteFile(slow, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	rig.s.agents.Dill.InProcess.PklPath = slow
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")})
	second := rig.agent("second", auth.Proposal{Stacks: rig.bound("app")})
	quick := draftOf("app", map[string]string{"compose.pkl": proposeRecipe(`"x"`)})
	id := rig.saveDraft(token, quick)
	digest := rig.digest(id)

	body, err := json.Marshal(draftOf("app", map[string]string{"compose.pkl": proposeRecipe(`"slow-one"`)}))
	if err != nil {
		t.Fatal(err)
	}
	request := func(ctx context.Context, token string, body []byte) *http.Request {
		r := fixtureRequest("POST", "/api/agent/check", string(body)).WithContext(ctx)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		return r
	}
	long, done := httptest.NewRecorder(), make(chan struct{})
	first := request(t.Context(), token, body)
	go func() { defer close(done); rig.s.router.ServeHTTP(long, first) }()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the check did not start")
		}
	}
	review := func(ctx context.Context) string {
		return rig.send(rig.submit(rig.owner, "/drafts/"+id+"/review", url.Values{"digest": {digest}}).WithContext(ctx)).Body.String()
	}
	soon, end := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer end()
	if got := review(soon); !strings.Contains(got, "Another draft is being checked") {
		t.Errorf("a person's check runs beside an agent's: %s", got)
	}
	quickBody, _ := json.Marshal(quick)
	short, stop := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer stop()
	if w := rig.send(request(short, second, quickBody)); w.Code != http.StatusTooManyRequests {
		t.Errorf("two checks of agents run at once: %d %s", w.Code, w.Body)
	}
	if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	<-done
	if long.Code != 200 {
		t.Error(long.Code, long.Body)
	}
	if got := review(t.Context()); !strings.Contains(got, "draft-now") {
		t.Error("nobody is let in after it:", got)
	}
}

// An agent that reads the same thing over and over leaves one entry, and what
// it changes or is refused stays in the log.
func TestAnAgentsReadsDoNotFillTheLog(t *testing.T) {
	rig := newProposeRig(t)
	rig.mcpOn(allTools()...)
	token := rig.agent("bot", auth.Proposal{Stacks: rig.bound("app", "other")})
	id := rig.saveDraft(token, draftOf("app", map[string]string{"extra.pkl": "x = 1\n"}))
	for range 30 {
		rig.ok(token, "GET", "/api/agent/stacks/app", nil)
		rig.tool(token, "read_stack", map[string]any{"stack": "app"})
		rig.unlimited()
	}
	rig.ok(token, "GET", "/api/agent/stacks/other", nil)
	rig.ok(token, "PUT", "/api/agent/drafts/"+id, draftOf("app", map[string]string{"extra.pkl": "x = 2\n"}))
	rig.ok(token, "DELETE", "/api/agent/drafts/"+id, nil)
	count := func() map[string]int {
		page, err := rig.s.audit.Read("agent.call", 0, 200)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]int{}
		for _, e := range page.Entries {
			out[e.Object+" "+e.Stack]++
			if e.Count > 0 {
				out[e.Object+" "+e.Stack+" counted"] += e.Count
			}
		}
		return out
	}
	if got := count(); got["read_stack app"] != 1 || got["read_stack other"] != 1 || got["save_draft app"] != 2 || got["discard_draft app"] != 1 {
		t.Error(got)
	}
	// The rest is not lost when Brine stops.
	rig.s.audit.Flush()
	if got := count(); got["read_stack app"] != 2 || got["read_stack app counted"] != 59 || got["read_stack other"] != 1 {
		t.Error(got)
	}
}
