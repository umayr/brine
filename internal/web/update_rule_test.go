package web

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

const (
	laterImage = "registry.example.com/team/web:9.9"
	ruleActor  = ScheduleActor + "Updates of web"
)

// retagged is what a plan says of a service whose image has another tag.
func retagged(service string, more ...string) *agentapi.PlannedChange {
	c := &agentapi.PlannedChange{Verb: "recreate", Resource: &agentapi.DeployResource{Kind: "container", Name: service + "-app", Service: service},
		Fields: []*agentapi.PlannedField{{Name: "config_hash", Before: "a", After: "b"}, {Name: "image", Before: webImage, After: laterImage}}}
	for _, name := range more {
		c.Fields = append(c.Fields, &agentapi.PlannedField{Name: name})
	}
	return c
}

// ruleRig is a deployed stack whose web service has a later tag. The host plans
// it as base until the new image is pulled, and then as after.
func ruleRig(t *testing.T) (r *deployRig, read func() string, base, after *[]*agentapi.PlannedChange) {
	t.Helper()
	r, read = versionRig(t, nil)
	base, after = &[]*agentapi.PlannedChange{unchanged()}, &[]*agentapi.PlannedChange{unchanged(), retagged("web")}
	r.host.answer = func(req *agentapi.DeployRequest) []*agentapi.PlannedChange {
		if req.GetPull() == agentapi.PullPolicy_PULL_POLICY_NEVER {
			return *after
		}
		return *base
	}
	r.host.actions = []string{"up", "recover"}
	r.host.existing = []*agentapi.Container{{Id: "web", Name: "web-web", Stack: "web", State: "running", Status: "Up 1 hour"}}
	recipe := strings.Replace(read(), "\n", "\n"+oldImage+"\n", 1)
	if err := r.store.WriteFile("web", "compose.pkl", recipe); err != nil {
		t.Fatal(err)
	}
	r.post("/web/stacks/web/updates", nil)
	return r, read, base, after
}

func (r *deployRig) due(t *testing.T, steps ...string) []webhooks.UpdateChange {
	t.Helper()
	st, err := r.store.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	return r.handler.DueUpdates(st, webhooks.Trigger{Steps: steps})
}

func (r *deployRig) rule(t *testing.T, change webhooks.UpdateChange) (hostdeploy.AutomateResult, error) {
	t.Helper()
	return r.handler.AutomateRuleUpdate(t.Context(), "web", ruleActor, webhooks.Trigger{Steps: webhooks.UpdateSteps}, change, func() error { return nil })
}

func stopReason(err error) string {
	var stop *RuleStop
	if errors.As(err, &stop) {
		return stop.Reason
	}
	return ""
}

func TestDueUpdatesFollowTheRule(t *testing.T) {
	r, _, _, _ := ruleRig(t)
	r.host.newer = []*agentapi.NewerTag{{Step: "patch", Tag: "1.0.1"}, {Step: "minor", Tag: "9.9"}, {Step: "major", Tag: "10"}}
	r.post("/web/stacks/web/updates", nil)
	steps := func(given ...string) (out []string) {
		for _, c := range r.due(t, given...) {
			out = append(out, c.Step+" "+c.To)
		}
		return out
	}
	const repository = "registry.example.com/team/web:"
	if got := steps("patch", "minor"); !slices.Equal(got, []string{"minor " + repository + "9.9", "patch " + repository + "1.0.1"}) {
		t.Fatal(got)
	}
	if got := steps("patch"); !slices.Equal(got, []string{"patch " + repository + "1.0.1"}) {
		t.Fatal(got)
	}
	// The check cannot tell of db, so nothing pulls for the whole stack.
	if got := steps("same"); !slices.Equal(got, []string{"unclear "}) {
		t.Fatal(got)
	}
	r.host.updateState = agentapi.UpdateState_UPDATE_STATE_AVAILABLE
	r.post("/web/stacks/web/updates", nil)
	if got := r.due(t, "same"); len(got) != 1 || got[0].Step != "same" || len(got[0].Images) != 2 {
		t.Fatal(got)
	}
	if err := r.handler.imageUpdates.checker.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	if got := steps("same", "patch", "minor"); got != nil {
		t.Fatal("due while checks are off", got)
	}
}

func TestRuleChangesTheRecipeOnlyWithItsDeploy(t *testing.T) {
	r, read, _, _ := ruleRig(t)
	old, applies := read(), r.host.applies
	r.host.pulled = nil
	r.host.onPlan = func() {
		if read() != old {
			t.Error("written before it was planned")
		}
	}
	r.host.onApply = func() {
		if !strings.Contains(read(), laterImage) {
			t.Error("sent before it was written")
		}
	}
	out, err := r.rule(t, r.due(t, "minor")[0])
	if err != nil || !out.Sent || r.host.applies != applies+1 {
		t.Fatal(out, err)
	}
	if want := strings.Replace(old, webImage, laterImage, 1); read() != want {
		t.Fatal(read())
	}
	if rec := out.Record; !rec.Succeeded() || rec.Actor != ruleActor || rec.ActionName() != hostdeploy.ActionUpdate || !rec.Rollback() {
		t.Fatalf("%+v", rec)
	}
	if len(r.host.pulled) != 1 || r.host.pulled[0].GetReference() != laterImage {
		t.Fatal("pulled", r.host.pulled)
	}
	// What was sent is the recipe as it now is.
	src, _ := r.handler.hostSource(t.Context(), mustStack(t, r))
	if digest, err := hostdeploy.ArchiveDigest(src); err != nil || digest != out.Record.ArchiveDigest {
		t.Fatal("the files are not those that were sent", err)
	}
	r.handler.SettleRuleUpdate(t.Context(), ruleActor, out.Record, webhooks.UpdateChange{From: webImage, To: laterImage})
	if !strings.Contains(read(), laterImage) {
		t.Fatal("a success was put back")
	}
}

func TestRuleStopsForAPerson(t *testing.T) {
	other := func(verb, kind string) *agentapi.PlannedChange {
		return &agentapi.PlannedChange{Verb: verb, Resource: &agentapi.DeployResource{Kind: kind, Name: "other", Service: "db"}}
	}
	for _, c := range []struct {
		name, want string
		set        func(r *deployRig, base, after *[]*agentapi.PlannedChange)
	}{
		{"an edit waits", "undeployed_changes", func(_ *deployRig, base, _ *[]*agentapi.PlannedChange) { *base = append(*base, retagged("db")) }},
		{"a service was removed", "undeployed_changes", func(_ *deployRig, base, _ *[]*agentapi.PlannedChange) {
			*base = append(*base, other("remove", "container"))
		}},
		{"another container", "plan_has_more", func(_ *deployRig, _, after *[]*agentapi.PlannedChange) { *after = append(*after, retagged("db")) }},
		{"a volume", "plan_has_more", func(_ *deployRig, _, after *[]*agentapi.PlannedChange) {
			*after = append(*after, other("create", "volume"))
		}},
		{"another field", "plan_has_more", func(_ *deployRig, _, after *[]*agentapi.PlannedChange) {
			*after = []*agentapi.PlannedChange{retagged("web", "env.MODE")}
		}},
		{"a dependent", "plan_has_more", func(_ *deployRig, _, after *[]*agentapi.PlannedChange) {
			c := other("restart", "container")
			c.Fields = []*agentapi.PlannedField{{Name: "reason", After: "dependency web replacement"}}
			*after = append(*after, c)
		}},
		{"a second person", "approval_needed", func(r *deployRig, _, _ *[]*agentapi.PlannedChange) {
			_ = r.store.SetApproval("web", true, "sam")
		}},
		{"written twice", "image_not_plain", func(r *deployRig, _, _ *[]*agentapi.PlannedChange) {
			text, _ := r.store.ReadFile("web", "compose.pkl")
			_ = r.store.WriteFile("web", "compose.pkl", text+oldImage+"\n")
		}},
		{"a job runs it too", "image_not_plain", func(r *deployRig, _, _ *[]*agentapi.PlannedChange) {
			r.host.images[0].Jobs = []string{"migrate"}
		}},
		{"a platform the agent cannot pull", "image_not_pulled", func(r *deployRig, _, _ *[]*agentapi.PlannedChange) {
			r.host.images[0].Platform = "linux/arm64"
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, read, base, after := ruleRig(t)
			change := r.due(t, "minor")[0]
			c.set(r, base, after)
			old, applies := read(), r.host.applies
			out, err := r.rule(t, change)
			if got := stopReason(err); got != c.want || out.Sent || r.host.applies != applies {
				t.Fatalf("%q %v", got, err)
			}
			if _, said := ruleReasons[c.want]; !said {
				t.Fatal("no words for it")
			}
			if read() != old || reviewed(t, r) != 1 {
				t.Fatal("something was left behind")
			}
		})
	}
}

// The recipe says how many snapshots to keep, so a rule deletes the older ones as
// every unattended deploy does, for each kind of update.
func TestRuleDeletesExpiredSnapshots(t *testing.T) {
	for _, step := range []string{"minor", "same"} {
		t.Run(step, func(t *testing.T) {
			r, _, _, after := ruleRig(t)
			r.host.saves, r.host.restoring, r.host.removal = true, true, true
			r.host.removals = []*agentapi.PlannedRemoval{{Service: "web", Snapshots: []*agentapi.RemovableSnapshot{{Id: "s1"}}}}
			if step == "same" {
				*after = []*agentapi.PlannedChange{newImage()}
				r.host.updateState = agentapi.UpdateState_UPDATE_STATE_AVAILABLE
				r.post("/web/stacks/web/updates", nil)
			}
			out, err := r.rule(t, r.due(t, step)[0])
			if err != nil || !out.Sent || !out.Record.RemovesSnapshots() {
				t.Fatal(out, err)
			}
		})
	}
}

func TestRuleStopsAfterAFailureOrAGoBack(t *testing.T) {
	r, _, _, _ := ruleRig(t)
	change := r.due(t, "minor")[0]
	records, err := r.svc.Store.List("web")
	if err != nil || len(records) != 1 {
		t.Fatal(records, err)
	}
	probe := *records[0]
	for want, alter := range map[string]func(*hostdeploy.Record){
		"went_back":          func(rec *hostdeploy.Record) { rec.GoBack = "earlier" },
		"last_deploy_failed": func(rec *hostdeploy.Record) { rec.Outcome = hostdeploy.OutcomeFailed },
	} {
		rec := probe
		alter(&rec)
		if err := r.svc.Store.Save(&rec); err != nil {
			t.Fatal(err)
		}
		if got := stopReason(r.handler.ruleMayStart(mustStack(t, r), "h1", &probe)); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	// An outcome nobody knows holds the stack for everyone.
	rec := probe
	rec.Outcome = hostdeploy.OutcomeUnknown
	if err := r.svc.Store.Save(&rec); err != nil {
		t.Fatal(err)
	}
	if out, err := r.rule(t, change); err == nil && out.Record != nil {
		t.Fatal("went on after an unknown outcome")
	}
}

func TestRuleRefusesAnEditMadeMeanwhile(t *testing.T) {
	r, read, _, _ := ruleRig(t)
	change, applies := r.due(t, "minor")[0], r.host.applies
	var edited string
	plans := 0
	r.host.onPlan = func() {
		if plans++; plans == 2 {
			edited = read() + "// by a person\n"
			_ = r.store.WriteFile("web", "compose.pkl", edited)
		}
	}
	out, err := r.rule(t, change)
	if stopReason(err) != "undeployed_changes" || out.Sent || r.host.applies != applies || edited == "" || read() != edited {
		t.Fatal(err, read())
	}
}

// What an agent wrote is a person's to plan first, also when it is accepted while
// the rule is at work.
func TestRuleLeavesAnAgentsSourceAlone(t *testing.T) {
	for name, at := range map[string]int{"before": 0, "during the first plan": 1, "during the second": 2} {
		t.Run(name, func(t *testing.T) {
			r, read, _, _ := ruleRig(t)
			change, applies, was := r.due(t, "minor")[0], r.host.applies, read()
			mark := func() {
				if err := r.store.MarkAgentSource("web", ""); err != nil {
					t.Error(err)
				}
			}
			plans := 0
			r.host.onPlan = func() {
				if plans++; plans == at {
					mark()
				}
			}
			if at == 0 {
				mark()
			}
			out, err := r.rule(t, change)
			if !errors.Is(err, hostdeploy.ErrAgentSource) || out.Sent || r.host.applies != applies || read() != was {
				t.Fatal(err, out.Sent, read())
			}
			if at == 0 && plans != 0 {
				t.Fatal("a held source was planned")
			}
		})
	}
}

func TestRulePutsTheRecipeBack(t *testing.T) {
	restored := []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app", Service: "web"}, State: "restored"}}
	broken := []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app", Service: "web"}, State: "failed"}}
	for _, c := range []struct {
		name, outcome string
		resources     []*agentapi.ResourceResult
		noResult      bool
		back          bool
	}{
		{"rolled back", "failed", restored, false, true},
		{"declined", "declined", nil, false, true},
		{"failed as it is", "failed", broken, false, false},
		{"unknown", "unknown", nil, false, false},
		{"no answer", "", nil, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, read, _, _ := ruleRig(t)
			old, change := read(), r.due(t, "minor")[0]
			r.host.outcome, r.host.resources, r.host.noResult = c.outcome, c.resources, c.noResult
			out, err := r.rule(t, change)
			if err != nil || !out.Sent {
				t.Fatal(out, err)
			}
			for range 2 { // a restart may settle it again
				r.handler.SettleRuleUpdate(context.Background(), ruleActor, out.Record, change)
				if back := read() == old; back != c.back {
					t.Fatalf("back %t: %s", back, read())
				}
			}
		})
	}
	t.Run("changed since", func(t *testing.T) {
		r, read, _, _ := ruleRig(t)
		change := r.due(t, "minor")[0]
		by := strings.Replace(read(), webImage, "registry.example.com/team/web:2", 1)
		if err := r.store.WriteFile("web", "compose.pkl", by); err != nil {
			t.Fatal(err)
		}
		r.handler.PutBackUpdate(t.Context(), "web", ruleActor, change)
		if read() != by {
			t.Fatal("a person's change was undone")
		}
	})
}

func TestRulePutsBackWhatWasNotSent(t *testing.T) {
	r, read, _, _ := ruleRig(t)
	old, change := read(), r.due(t, "minor")[0]
	edit := recipeEdit{h: r.handler, stack: mustStack(t, r), actor: ruleActor, change: change, file: "compose.pkl", old: old, new: strings.Replace(old, webImage, laterImage, 1)}
	if _, err := edit.write(); err != nil || !edit.written || read() == old {
		t.Fatal(err)
	}
	r.handler.PutBackUpdate(t.Context(), "web", ruleActor, change)
	if read() != old {
		t.Fatal(read())
	}
}

func TestRuleUpdatesTheSameTag(t *testing.T) {
	r, read, _, after := ruleRig(t)
	r.host.updateState = agentapi.UpdateState_UPDATE_STATE_AVAILABLE
	r.post("/web/stacks/web/updates", nil)
	dependent := &agentapi.PlannedChange{Verb: "restart", Resource: &agentapi.DeployResource{Kind: "container", Name: "db-app", Service: "db"}, Fields: []*agentapi.PlannedField{{Name: "reason"}}}
	*after = []*agentapi.PlannedChange{newImage(), dependent}
	old := read()
	out, err := r.rule(t, r.due(t, "same")[0])
	if err != nil || !out.Sent || read() != old {
		t.Fatal(out, err)
	}
	// Found since, it is no longer offered.
	if out, err = r.rule(t, webhooks.UpdateChange{Step: "same", Images: []string{"web " + webImage + "@sha256:gone"}}); !errors.Is(err, hostdeploy.ErrNothingToUpdate) || out.Sent {
		t.Fatal(out, err)
	}
}

func mustStack(t *testing.T, r *deployRig) *store.Stack {
	t.Helper()
	st, err := r.store.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// A rule leaves a stopped stack stopped, whatever the last check found.
func TestRuleLeavesAStoppedStack(t *testing.T) {
	r, read, _, _ := ruleRig(t)
	due := r.due(t, "minor")
	if len(due) != 1 {
		t.Fatal(due)
	}
	old, applies := read(), r.host.applies
	for _, status := range []string{"Exited (0) 1 hour ago", ""} {
		r.host.existing = nil
		if status != "" {
			r.host.existing = []*agentapi.Container{{Id: "web", Name: "web-web", Stack: "web", State: "exited", Status: status}}
		}
		out, err := r.rule(t, due[0])
		if stopReason(err) != webhooks.ReasonStackStopped || out.Sent || r.host.applies != applies || read() != old {
			t.Errorf("status %q: %v %+v", status, err, out)
		}
	}
}
