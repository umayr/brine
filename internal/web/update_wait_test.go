package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/webhooks"
)

// waitRig is ruleRig with webhooks, so that its stack can have a rule.
func waitRig(t *testing.T) (*deployRig, *webhooks.Service) {
	t.Helper()
	r, _, _, after := ruleRig(t)
	*after = []*agentapi.PlannedChange{newImage()}
	svc, err := webhooks.Open(webhooks.Config{Directory: t.TempDir() + "/hooks", EncryptionKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	r.handler.EnableWebhooks(svc, &backupFixtureDispatcher{})
	return r, svc
}

var waitForm = url.Values{"steps": {"same", "minor"}, "days": {"mon"}, "from": {"01:00"}, "until": {"02:00"}, "zone": {"UTC"}}

func (r *deployRig) waiting(t *testing.T) (out []waitingUpdate) {
	t.Helper()
	w := r.do("GET", "/api/stacks/web/update-rule", hostsBearer(), nil)
	var view struct{ Waiting []waitingUpdate }
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err, w.Body.String())
	}
	return view.Waiting
}

func offered(changes []webhooks.UpdateChange) (out []string) {
	for _, c := range changes {
		out = append(out, strings.TrimSpace(c.Step+" "+imageTag(c.To)))
	}
	return out
}

func TestARuleWaitsForAVersionToBeOut(t *testing.T) {
	r, svc := waitRig(t)
	checker := r.handler.imageUpdates.checker
	if err := checker.SetDefaultWait(3); err != nil {
		t.Fatal(err)
	}
	if w := r.post("/web/stacks/web/update-rule", waitForm); !strings.Contains(w.Body.String(), "waits 3 days, as in Settings") {
		t.Fatal(w.Body.String())
	}
	rows, _ := svc.Triggers(t.Context())
	rule := rows[0]
	if rule.WaitDays != nil {
		t.Fatal("a rule with no wait of its own has one")
	}
	due := func() []string {
		t.Helper()
		return offered(r.handler.DueUpdates(mustStack(t, r), rule))
	}
	r.host.updateState = agentapi.UpdateState_UPDATE_STATE_AVAILABLE
	r.host.newer = []*agentapi.NewerTag{{Step: "minor", Tag: "9.9", Digest: "sha256:v9"}}
	r.post("/web/stacks/web/updates", nil)

	// Nothing says when they were made, so they count from now.
	if got := due(); got != nil {
		t.Fatal("taken at once", got)
	}
	waiting := r.waiting(t)
	if len(waiting) != 3 || waiting[0].Published || waiting[0].Until.Sub(waiting[0].Since) != 72*time.Hour {
		t.Fatalf("%+v", waiting)
	}
	page := r.do("GET", "/stacks/web", r.session, nil).Body.String()
	for _, want := range []string{"first seen", "waits until", "Update web to 9.9 now", `data-press="host-update-button"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("missing %q", want)
		}
	}

	// The registry's date counts, for the tag offered before the newest too.
	old := time.Now().AddDate(0, 0, -10).Unix()
	r.host.newer = []*agentapi.NewerTag{{Step: "minor", Tag: "9.9", Digest: "sha256:v9", MadeAsked: true, Made: old}}
	r.host.made = old
	r.post("/web/stacks/web/updates", nil)
	if got := due(); !slices.Equal(got, []string{"minor 9.9", "same"}) || len(r.waiting(t)) != 0 {
		t.Fatal("made ten days ago", got)
	}
	r.host.newer = []*agentapi.NewerTag{{Step: "minor", Tag: "9.10", Digest: "sha256:v910"}}
	if err := checker.SetDefaultWait(0); err != nil {
		t.Fatal(err)
	}
	if got := due(); !slices.Equal(got, []string{"minor 9.9", "same"}) {
		t.Fatal("no wait", got)
	}

	// A rule's own days win over the default.
	form := url.Values{"wait": {"20"}}
	for k, v := range waitForm {
		form[k] = v
	}
	if w := r.post("/web/stacks/web/update-rule", form); !strings.Contains(w.Body.String(), "waits 20 days<") {
		t.Fatal(w.Body.String())
	}
	rows, _ = svc.Triggers(t.Context())
	rule = rows[0]
	if rule.WaitDays == nil || *rule.WaitDays != 20 || due() != nil {
		t.Fatal(rule.WaitDays, due())
	}
	for _, bad := range []string{"-1", "31", "soon"} {
		form.Set("wait", bad)
		if w := r.post("/web/stacks/web/update-rule", form); !strings.Contains(w.Body.String(), "Nothing was changed") {
			t.Fatal(bad, w.Body.String())
		}
	}
}

// The newest version that has waited is taken: an earlier offer, asked about
// again, while the newest is too new.
func TestARuleTakesTheNewestThatHasWaited(t *testing.T) {
	r, _ := waitRig(t)
	checker := r.handler.imageUpdates.checker
	if err := checker.SetDefaultWait(3); err != nil {
		t.Fatal(err)
	}
	r.post("/web/stacks/web/update-rule", waitForm)
	rule := webhooks.Trigger{Steps: []string{"minor"}}
	long := func(tag string) *agentapi.NewerTag {
		return &agentapi.NewerTag{Step: "minor", Tag: tag, Digest: "sha256:" + tag}
	}
	r.host.updateState = agentapi.UpdateState_UPDATE_STATE_CURRENT
	// 9.9 was seen when its image already said it was ten days old.
	first := long("9.9")
	first.MadeAsked, first.Made = true, time.Now().AddDate(0, 0, -10).Unix()
	r.host.newer = []*agentapi.NewerTag{first}
	r.post("/web/stacks/web/updates", nil)
	if got := offered(r.handler.DueUpdates(mustStack(t, r), rule)); !slices.Equal(got, []string{"minor 9.9"}) {
		t.Fatal(got)
	}
	r.host.newer, r.host.also = []*agentapi.NewerTag{long("9.10")}, []*agentapi.NewerTag{{Tag: "9.9", Digest: "sha256:9.9"}}
	r.post("/web/stacks/web/updates", nil)
	if last := r.host.asked[len(r.host.asked)-1]; !slices.Equal(last.GetAlsoTags(), []string{"9.9"}) {
		t.Fatal(last.GetAlsoTags())
	}
	if got := offered(r.handler.DueUpdates(mustStack(t, r), rule)); !slices.Equal(got, []string{"minor 9.9"}) {
		t.Fatal(got)
	}
	if w := r.waiting(t); len(w) != 1 || imageTag(w[0].Image) != "9.10" {
		t.Fatalf("%+v", w)
	}
	// Withdrawn, it is offered no more.
	r.host.also = nil
	r.post("/web/stacks/web/updates", nil)
	if got := r.handler.DueUpdates(mustStack(t, r), rule); got != nil {
		t.Fatal("a withdrawn version is taken", got)
	}
}

// Of the same tags only what has waited is pulled, and a tag that moved since
// the check is left.
func TestAWaitedUpdateOfTheSameTag(t *testing.T) {
	r, _ := waitRig(t)
	if err := r.handler.imageUpdates.checker.SetDefaultWait(3); err != nil {
		t.Fatal(err)
	}
	r.post("/web/stacks/web/update-rule", waitForm)
	r.host.updateState = agentapi.UpdateState_UPDATE_STATE_AVAILABLE
	r.host.made = time.Now().AddDate(0, 0, -10).Unix()
	r.host.moved = map[string]bool{}
	// Each was made ten days ago, so it has waited.
	r.post("/web/stacks/web/updates", nil)
	rule := webhooks.Trigger{Steps: []string{"same"}}
	due := r.handler.DueUpdates(mustStack(t, r), rule)
	if len(due) != 1 || due[0].Step != webhooks.StepSame || len(due[0].Images) != 2 {
		t.Fatal(due)
	}
	run := func() (hostdeploy.AutomateResult, error) {
		return r.handler.AutomateRuleUpdate(t.Context(), "web", ruleActor, rule, due[0], func() error { return nil })
	}
	r.host.checkErr = errors.New("gone")
	if out, err := run(); stopReason(err) != "host_unavailable" || out.Sent {
		t.Fatal(out, err)
	}
	r.host.checkErr = nil
	r.host.moved[webImage] = true
	applies := r.host.applies
	if out, err := run(); !errors.Is(err, hostdeploy.ErrNothingToUpdate) || out.Sent || r.host.applies != applies {
		t.Fatal(out, err)
	}
	delete(r.host.moved, webImage)
	r.host.pulled = nil
	if out, err := run(); err != nil || !out.Sent {
		t.Fatal(out, err)
	}
	for _, p := range r.host.pulled {
		if !strings.Contains(strings.Join(due[0].Images, " "), p.GetReference()+"@") {
			t.Fatal("pulled what was not checked", p.GetReference())
		}
	}
}

func TestTheDefaultWaitIsTheOwnersToSet(t *testing.T) {
	r, _ := waitRig(t)
	checker := r.handler.imageUpdates.checker
	const at = "/settings/updates/wait"
	form := url.Values{"days": {"3"}}
	for who, headers := range map[string]map[string]string{"nobody": nil, "no CSRF": {"Cookie": r.session["Cookie"]}, "token": hostsBearer()} {
		if w := r.do("POST", at, headers, form); w.Code < 300 {
			t.Errorf("%s: %d", who, w.Code)
		}
	}
	for _, bad := range []string{"", "-1", "31"} {
		if w := r.post(at, url.Values{"days": {bad}}); w.Code != 400 {
			t.Errorf("%q: %d", bad, w.Code)
		}
	}
	if checker.DefaultWait() != 0 {
		t.Fatal("a refused request changed it")
	}
	if w := r.post(at, form); w.Code != 204 || checker.DefaultWait() != 3 {
		t.Fatal(w.Code, w.Body.String())
	}
	if body := r.do("GET", "/settings/updates", r.session, nil).Body.String(); !strings.Contains(body, `name="days" min="0" max="30" required inputmode="numeric" value="3"`) {
		t.Fatal(body)
	}
}
