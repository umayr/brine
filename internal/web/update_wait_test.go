package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// ruleRig is a deployed stack whose web service has a later tag, which its recipe
// can take.
func ruleRig(t *testing.T) (r *deployRig, after *[]*agentapi.PlannedChange) {
	t.Helper()
	r, read := versionRig(t, nil)
	_, after = r.host.OffersLater()
	testutil.OK(t, r.store.WriteFile("web", "compose.pkl", strings.Replace(read(), "\n", "\n"+oldImage+"\n", 1)))
	r.post("/web/stacks/local/web/updates", nil)
	return r, after
}

func mustStack(t *testing.T, r *deployRig) *store.Stack {
	t.Helper()
	st, err := r.store.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func stopReason(err error) string {
	if stop, ok := errors.AsType[*deploys.RuleStop](err); ok {
		return stop.Reason
	}
	return ""
}

const ruleActor = ScheduleActor + "Updates of web"

// waitRig is ruleRig with webhooks, so that its stack can have a rule.
func waitRig(t *testing.T) (*deployRig, *webhooks.Service) {
	t.Helper()
	r, after := ruleRig(t)
	*after = []*agentapi.PlannedChange{hosttest.NewImage()}
	svc, err := webhooks.Open(webhooks.Config{Directory: t.TempDir() + "/hooks", EncryptionKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	r.handler.Webhooks, r.handler.Triggers = svc, &backupFixtureDispatcher{}
	return r, svc
}

var waitForm = url.Values{"steps": {"same", "minor"}, "days": {"mon"}, "from": {"01:00"}, "until": {"02:00"}, "zone": {"UTC"}}

func (r *deployRig) waiting(t *testing.T) (out []deploys.WaitingUpdate) {
	t.Helper()
	w := r.do("GET", "/api/stacks/local/web/update-rule", hostsBearer(), nil)
	var view struct{ Waiting []deploys.WaitingUpdate }
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err, w.Body.String())
	}
	return view.Waiting
}

// age has every digest first seen days earlier, as if that long had passed.
func (r *deployRig) age(t *testing.T, days int) {
	t.Helper()
	data, err := os.ReadFile(r.checksAt)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	testutil.OK(t, json.Unmarshal(data, &state))
	for _, seen := range state["seen"].(map[string]any) {
		entry := seen.(map[string]any)
		first, err := time.Parse(time.RFC3339Nano, entry["first"].(string))
		if err != nil {
			t.Fatal(err)
		}
		entry["first"] = first.AddDate(0, 0, -days)
	}
	data, err = json.Marshal(state)
	if err != nil || os.WriteFile(r.checksAt, data, 0o600) != nil {
		t.Fatal(err)
	}
	r.remake(t)
}

func offered(changes []webhooks.UpdateChange) (out []string) {
	for _, c := range changes {
		out = append(out, strings.TrimSpace(c.Step+" "+imageTag(c.To)))
	}
	return out
}

func TestARuleWaitsForAVersionToBeOut(t *testing.T) {
	t.Parallel()
	r, svc := waitRig(t)
	// Checked while no rule waits, which records when this was first seen.
	r.host.UpdateState = agentapi.UpdateState_UPDATE_STATE_AVAILABLE
	r.host.Newer = []*agentapi.NewerTag{{Step: "minor", Tag: "9.9", Digest: "sha256:v9"}}
	r.post("/web/stacks/local/web/updates", nil)
	setDefault := func(days int) {
		t.Helper()
		testutil.OK(t, r.handler.Deploys.Updates().SetDefaultWait(days))
	}
	setDefault(3)
	if w := r.post("/web/stacks/local/web/update-rule", waitForm); !strings.Contains(w.Body.String(), "waits 3 days, as in Settings") {
		t.Fatal(w.Body.String())
	}
	rows, _ := svc.Triggers(t.Context())
	rule := rows[0]
	if rule.WaitDays != nil {
		t.Fatal("a rule with no wait of its own has one")
	}
	due := func() []string {
		t.Helper()
		return offered(r.handler.Deploys.Offers(mustStack(t, r), rule).Due)
	}
	if got := due(); got != nil {
		t.Fatal("taken at once", got)
	}
	waiting := r.waiting(t)
	if len(waiting) != 3 || waiting[0].Until.Sub(waiting[0].Since) != 72*time.Hour {
		t.Fatalf("%+v", waiting)
	}
	page := r.do("GET", "/stacks/local/web", r.session, nil).Body.String()
	for _, want := range []string{"first seen", "waits until", "Update web to 9.9 now", `data-press="host-update-button"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("missing %q", want)
		}
	}
	r.age(t, 4)
	if got := due(); !slices.Equal(got, []string{"minor 9.9", "same"}) || len(r.waiting(t)) != 0 {
		t.Fatal("four days on", got)
	}
	// A tag that changed in place starts again.
	r.host.Newer = []*agentapi.NewerTag{{Step: "minor", Tag: "9.9", Digest: "sha256:v9-rebuilt"}}
	r.post("/web/stacks/local/web/updates", nil)
	if got := due(); !slices.Equal(got, []string{"same"}) {
		t.Fatal("a rebuilt tag is taken at once", got)
	}
	setDefault(0)
	if got := due(); !slices.Equal(got, []string{"minor 9.9", "same"}) {
		t.Fatal("no wait", got)
	}

	// A rule's own days win over the default.
	form := url.Values{"wait": {"20"}}
	maps.Copy(form, waitForm)
	if w := r.post("/web/stacks/local/web/update-rule", form); !strings.Contains(w.Body.String(), "waits 20 days<") {
		t.Fatal(w.Body.String())
	}
	rows, _ = svc.Triggers(t.Context())
	rule = rows[0]
	if rule.WaitDays == nil || *rule.WaitDays != 20 || due() != nil {
		t.Fatal(rule.WaitDays, due())
	}
	for _, bad := range []string{"-1", "31", "soon"} {
		form.Set("wait", bad)
		if w := r.post("/web/stacks/local/web/update-rule", form); !strings.Contains(w.Body.String(), "Nothing was changed") {
			t.Fatal(bad, w.Body.String())
		}
	}
}

// The newest version that has waited is taken: an earlier offer, asked about
// again, while the newest is too new.
func TestARuleTakesTheNewestThatHasWaited(t *testing.T) {
	t.Parallel()
	r, _ := waitRig(t)
	testutil.OK(t, r.handler.Deploys.Updates().SetDefaultWait(3))
	r.post("/web/stacks/local/web/update-rule", waitForm)
	rule := webhooks.Trigger{Steps: []string{"minor"}}
	tag := func(tag string) *agentapi.NewerTag {
		return &agentapi.NewerTag{Step: "minor", Tag: tag, Digest: "sha256:" + tag}
	}
	r.host.UpdateState = agentapi.UpdateState_UPDATE_STATE_CURRENT
	r.host.Newer = []*agentapi.NewerTag{tag("9.9")}
	r.post("/web/stacks/local/web/updates", nil)
	r.age(t, 10)
	if got := offered(r.handler.Deploys.Offers(mustStack(t, r), rule).Due); !slices.Equal(got, []string{"minor 9.9"}) {
		t.Fatal(got)
	}
	r.host.Newer, r.host.Also = []*agentapi.NewerTag{tag("9.10")}, []*agentapi.NewerTag{{Tag: "9.9", Digest: "sha256:9.9"}}
	r.post("/web/stacks/local/web/updates", nil)
	if last := r.host.Asked[len(r.host.Asked)-1]; !slices.Equal(last.GetAlsoTags(), []string{"9.9"}) {
		t.Fatal(last.GetAlsoTags())
	}
	if got := offered(r.handler.Deploys.Offers(mustStack(t, r), rule).Due); !slices.Equal(got, []string{"minor 9.9"}) {
		t.Fatal(got)
	}
	if w := r.waiting(t); len(w) != 1 || imageTag(w[0].Image) != "9.10" {
		t.Fatalf("%+v", w)
	}
	// Withdrawn, it is offered no more.
	r.host.Also = nil
	r.post("/web/stacks/local/web/updates", nil)
	if got := r.handler.Deploys.Offers(mustStack(t, r), rule).Due; got != nil {
		t.Fatal("a withdrawn version is taken", got)
	}
}

// Of the same tags only what has waited is pulled, and a tag that moved since
// the check is left.
func TestAWaitedUpdateOfTheSameTag(t *testing.T) {
	t.Parallel()
	r, _ := waitRig(t)
	testutil.OK(t, r.handler.Deploys.Updates().SetDefaultWait(3))
	r.post("/web/stacks/local/web/update-rule", waitForm)
	r.host.UpdateState = agentapi.UpdateState_UPDATE_STATE_AVAILABLE
	r.host.Moved = map[string]bool{}
	r.post("/web/stacks/local/web/updates", nil)
	r.age(t, 4)
	rule := webhooks.Trigger{Steps: []string{"same"}}
	due := r.handler.Deploys.Offers(mustStack(t, r), rule).Due
	if len(due) != 1 || due[0].Step != webhooks.StepSame || len(due[0].Images) != 2 {
		t.Fatal(due)
	}
	run := func() (hostdeploy.AutomateResult, error) {
		return r.handler.Deploys.RuleUpdate(t.Context(), "web", ruleActor, rule, due[0], func() error { return nil })
	}
	r.host.CheckErr = errors.New("gone")
	if out, err := run(); stopReason(err) != "host_unavailable" || out.Sent {
		t.Fatal(out, err)
	}
	r.host.CheckErr = nil
	// A registry that does not answer is not a tag with nothing newer.
	r.host.Moved[webImage] = true // so the fake answers with updateState
	r.host.UpdateState = agentapi.UpdateState_UPDATE_STATE_CANNOT_TELL
	if out, err := run(); stopReason(err) != "registry_unavailable" || out.Sent {
		t.Fatal(out, err)
	}
	r.host.UpdateState = agentapi.UpdateState_UPDATE_STATE_AVAILABLE
	applies := r.host.Applies
	if out, err := run(); !errors.Is(err, hostdeploy.ErrNothingToUpdate) || out.Sent || r.host.Applies != applies {
		t.Fatal(out, err)
	}
	delete(r.host.Moved, webImage)
	r.host.Pulled = nil
	if out, err := run(); err != nil || !out.Sent {
		t.Fatal(out, err)
	}
	for _, p := range r.host.Pulled {
		if !strings.Contains(strings.Join(due[0].Images, " "), p.GetReference()+"@") {
			t.Fatal("pulled what was not checked", p.GetReference())
		}
	}
}

func TestTheDefaultWaitIsTheOwnersToSet(t *testing.T) {
	t.Parallel()
	r, _ := waitRig(t)
	checker := r.handler.Deploys.Updates()
	const at = "/settings/updates"
	form := url.Values{"enabled": {"on"}, "days": {"3"}}
	for who, headers := range map[string]map[string]string{"nobody": nil, "no CSRF": {"Cookie": r.session["Cookie"]}, "token": hostsBearer()} {
		if w := r.do("POST", at, headers, form); w.Code < 300 {
			t.Errorf("%s: %d", who, w.Code)
		}
	}
	for _, bad := range []string{"", "-1", "31"} {
		if w := r.post(at, url.Values{"days": {bad}}); !strings.Contains(w.Body.String(), "Nothing was changed") {
			t.Errorf("%q: %d", bad, w.Code)
		}
	}
	if checker.DefaultWait() != 0 || !checker.Enabled() {
		t.Fatal("a refused request changed it")
	}
	if w := r.post(at, form); !strings.Contains(w.Body.String(), "Saved.") || checker.DefaultWait() != 3 {
		t.Fatal(w.Code, w.Body.String())
	}
	if body := r.do("GET", "/settings/updates", r.session, nil).Body.String(); !strings.Contains(body, `name="days" min="0" max="30" required inputmode="numeric" value="3"`) {
		t.Fatal(body)
	}
}
