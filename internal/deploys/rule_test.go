package deploys

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

const ruleActor = "schedule: Updates of web"

// ruleRig is a deployed stack whose web service has a later tag. The host plans
// it as base until the new image is pulled, and then as after.
func ruleRig(t *testing.T) (r *rig, base, after *[]*agentapi.PlannedChange) {
	t.Helper()
	r = newRig(t)
	base, after = r.host.OffersLater()
	r.deploy(t)
	recipe := strings.Replace(r.recipe(t), "\n", "\n"+oldImage+"\n", 1)
	testutil.OK(t, r.stacks.WriteFile("web", "compose.pkl", recipe))
	r.check(t)
	return r, base, after
}

const oldImage = `image = "` + hosttest.WebImage + `"`

// saves are what made the versions of the stack's files, oldest first.
func (r *rig) saves(t *testing.T) (all []string) {
	t.Helper()
	versions, err := r.versions.List(t.Context(), r.stack(t), 0, -1)
	testutil.OK(t, err)
	for _, v := range slices.Backward(versions) {
		all = append(all, strings.TrimSpace(string(v.How)+" "+v.By))
	}
	return all
}

func (r *rig) due(t *testing.T, steps ...string) []webhooks.UpdateChange {
	t.Helper()
	return r.Offers(r.stack(t), webhooks.Trigger{Steps: steps}).Due
}

func (r *rig) rule(t *testing.T, change webhooks.UpdateChange) (hostdeploy.AutomateResult, error) {
	t.Helper()
	return r.RuleUpdate(t.Context(), "web", ruleActor, webhooks.Trigger{Steps: webhooks.UpdateSteps}, change, func() error { return nil })
}

func stopReason(err error) string {
	var stop *RuleStop
	if errors.As(err, &stop) {
		return stop.Reason
	}
	return ""
}

func TestDueUpdatesFollowTheRule(t *testing.T) {
	r, _, _ := ruleRig(t)
	r.host.Newer = []*agentapi.NewerTag{{Step: "patch", Tag: "1.0.1"}, {Step: "minor", Tag: "9.9"}, {Step: "major", Tag: "10"}}
	r.check(t)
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
	r.host.UpdateState = agentapi.UpdateState_UPDATE_STATE_AVAILABLE
	r.check(t)
	if got := r.due(t, "same"); len(got) != 1 || got[0].Step != "same" || len(got[0].Images) != 2 {
		t.Fatal(got)
	}
	testutil.OK(t, r.Updates().SetEnabled(false))
	if got := steps("same", "patch", "minor"); got != nil {
		t.Fatal("due while checks are off", got)
	}
}

func TestRuleChangesTheRecipeOnlyWithItsDeploy(t *testing.T) {
	r, _, _ := ruleRig(t)
	old, applies := r.recipe(t), r.host.Applies
	r.host.Pulled = nil
	r.host.OnPlan = func() {
		if r.recipe(t) != old {
			t.Error("written before it was planned")
		}
	}
	r.host.OnApply = func() {
		if !strings.Contains(r.recipe(t), hosttest.LaterImage) {
			t.Error("sent before it was written")
		}
	}
	out, err := r.rule(t, r.due(t, "minor")[0])
	if err != nil || !out.Sent || r.host.Applies != applies+1 {
		t.Fatal(out, err)
	}
	if want := strings.Replace(old, hosttest.WebImage, hosttest.LaterImage, 1); r.recipe(t) != want {
		t.Fatal(r.recipe(t))
	}
	if rec := out.Record; !rec.Succeeded() || rec.Actor != ruleActor || rec.ActionName() != hostdeploy.ActionUpdate || !rec.Rollback() {
		t.Fatalf("%+v", rec)
	}
	if got := r.saves(t); !slices.Equal(got, []string{"outside", "outside", "update-rule"}) {
		t.Fatal(got)
	}
	if len(r.host.Pulled) != 1 || r.host.Pulled[0].GetReference() != hosttest.LaterImage {
		t.Fatal("pulled", r.host.Pulled)
	}
	// What was sent is the recipe as it now is.
	src, _ := r.Source(t.Context(), r.stack(t), nil)
	if digest, err := hostdeploy.ArchiveDigest(src); err != nil || digest != out.Record.ArchiveDigest {
		t.Fatal("the files are not those that were sent", err)
	}
	r.SettleRuleUpdate(t.Context(), out.Record, webhooks.UpdateChange{From: hosttest.WebImage, To: hosttest.LaterImage})
	if !strings.Contains(r.recipe(t), hosttest.LaterImage) {
		t.Fatal("a success was put back")
	}
}

func TestRuleStopsForAPerson(t *testing.T) {
	other := func(verb, kind string) *agentapi.PlannedChange {
		return &agentapi.PlannedChange{Verb: verb, Resource: &agentapi.DeployResource{Kind: kind, Name: "other", Service: "db"}}
	}
	for _, c := range []struct {
		name, want string
		set        func(r *rig, base, after *[]*agentapi.PlannedChange)
	}{
		{"an edit waits", "undeployed_changes", func(_ *rig, base, _ *[]*agentapi.PlannedChange) { *base = append(*base, hosttest.Retagged("db")) }},
		{"a service was removed", "undeployed_changes", func(_ *rig, base, _ *[]*agentapi.PlannedChange) {
			*base = append(*base, other("remove", "container"))
		}},
		{"another container", "plan_has_more", func(_ *rig, _, after *[]*agentapi.PlannedChange) { *after = append(*after, hosttest.Retagged("db")) }},
		{"a volume", "plan_has_more", func(_ *rig, _, after *[]*agentapi.PlannedChange) {
			*after = append(*after, other("create", "volume"))
		}},
		{"another field", "plan_has_more", func(_ *rig, _, after *[]*agentapi.PlannedChange) {
			*after = []*agentapi.PlannedChange{hosttest.Retagged("web", "env.MODE")}
		}},
		{"a dependent", "plan_has_more", func(_ *rig, _, after *[]*agentapi.PlannedChange) {
			c := other("restart", "container")
			c.Fields = []*agentapi.PlannedField{{Name: "reason", After: "dependency web replacement"}}
			*after = append(*after, c)
		}},
		{"a second person", "approval_needed", func(r *rig, _, _ *[]*agentapi.PlannedChange) {
			_ = r.stacks.SetApproval("web", true, "sam")
		}},
		{"written twice", "image_not_plain", func(r *rig, _, _ *[]*agentapi.PlannedChange) {
			text, _ := r.stacks.ReadFile("web", "compose.pkl")
			_ = r.stacks.WriteFile("web", "compose.pkl", text+oldImage+"\n")
		}},
		{"a job runs it too", "image_not_plain", func(r *rig, _, _ *[]*agentapi.PlannedChange) {
			r.host.Images[0].Jobs = []string{"migrate"}
		}},
		{"a platform the agent cannot pull", "image_not_pulled", func(r *rig, _, _ *[]*agentapi.PlannedChange) {
			r.host.Images[0].Platform = "linux/arm64"
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, base, after := ruleRig(t)
			change := r.due(t, "minor")[0]
			c.set(r, base, after)
			old, applies := r.recipe(t), r.host.Applies
			out, err := r.rule(t, change)
			if got := stopReason(err); got != c.want || out.Sent || r.host.Applies != applies {
				t.Fatalf("%q %v", got, err)
			}
			if r.recipe(t) != old || r.saved(t) != 1 {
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
			r, _, after := ruleRig(t)
			r.host.Saves, r.host.Restoring, r.host.Removal = true, true, true
			r.host.Removals = []*agentapi.PlannedRemoval{{Service: "web", Snapshots: []*agentapi.RemovableSnapshot{{Id: "s1"}}}}
			if step == "same" {
				*after = []*agentapi.PlannedChange{hosttest.NewImage()}
				r.host.UpdateState = agentapi.UpdateState_UPDATE_STATE_AVAILABLE
				r.check(t)
			}
			out, err := r.rule(t, r.due(t, step)[0])
			if err != nil || !out.Sent || !out.Record.RemovesSnapshots() {
				t.Fatal(out, err)
			}
		})
	}
}

func TestRuleStopsAfterAFailureOrAGoBack(t *testing.T) {
	r, _, _ := ruleRig(t)
	change := r.due(t, "minor")[0]
	records, err := r.Requests.Store.List("web")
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
		testutil.OK(t, r.Requests.Store.Save(&rec))
		if got := stopReason(r.ruleMayStart(r.stack(t), hostdeploy.LocalHost, &probe)); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	// An outcome nobody knows holds the stack for everyone.
	rec := probe
	rec.Outcome = hostdeploy.OutcomeUnknown
	testutil.OK(t, r.Requests.Store.Save(&rec))
	if out, err := r.rule(t, change); err == nil && out.Record != nil {
		t.Fatal("went on after an unknown outcome")
	}
}

func TestRuleRefusesAnEditMadeMeanwhile(t *testing.T) {
	r, _, _ := ruleRig(t)
	change, applies := r.due(t, "minor")[0], r.host.Applies
	var edited string
	plans := 0
	r.host.OnPlan = func() {
		if plans++; plans == 2 {
			edited = r.recipe(t) + "// by a person\n"
			_ = r.stacks.WriteFile("web", "compose.pkl", edited)
		}
	}
	out, err := r.rule(t, change)
	if stopReason(err) != "undeployed_changes" || out.Sent || r.host.Applies != applies || edited == "" || r.recipe(t) != edited {
		t.Fatal(err, r.recipe(t))
	}
}

// What an agent wrote is a person's to plan first, also when it is accepted while
// the rule is at work.
func TestRuleLeavesAnAgentsSourceAlone(t *testing.T) {
	for name, at := range map[string]int{"before": 0, "during the first plan": 1, "during the second": 2} {
		t.Run(name, func(t *testing.T) {
			r, _, _ := ruleRig(t)
			change, applies, was := r.due(t, "minor")[0], r.host.Applies, r.recipe(t)
			mark := func() {
				if err := r.stacks.MarkAgentSource("web", ""); err != nil {
					t.Error(err)
				}
			}
			plans := 0
			r.host.OnPlan = func() {
				if plans++; plans == at {
					mark()
				}
			}
			if at == 0 {
				mark()
			}
			out, err := r.rule(t, change)
			if !errors.Is(err, hostdeploy.ErrAgentSource) || out.Sent || r.host.Applies != applies || r.recipe(t) != was {
				t.Fatal(err, out.Sent, r.recipe(t))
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
		name      string
		outcome   hostdeploy.Outcome
		resources []*agentapi.ResourceResult
		noResult  bool
		back      bool
	}{
		{"rolled back", "failed", restored, false, true},
		{"declined", "declined", nil, false, true},
		{"failed as it is", "failed", broken, false, false},
		{"unknown", "unknown", nil, false, false},
		{"no answer", "", nil, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, _, _ := ruleRig(t)
			old, change := r.recipe(t), r.due(t, "minor")[0]
			r.host.Outcome, r.host.Resources, r.host.NoResult = c.outcome, c.resources, c.noResult
			out, err := r.rule(t, change)
			if err != nil || !out.Sent {
				t.Fatal(out, err)
			}
			saves := len(r.saves(t))
			for range 2 { // a restart may settle it again
				r.SettleRuleUpdate(context.Background(), out.Record, change)
				if back := r.recipe(t) == old; back != c.back {
					t.Fatalf("back %t: %s", back, r.recipe(t))
				}
			}
			if back := len(r.saves(t)) == saves+1; back != c.back {
				t.Fatal(r.saves(t))
			}
		})
	}
	t.Run("changed since", func(t *testing.T) {
		r, _, _ := ruleRig(t)
		change := r.due(t, "minor")[0]
		by := strings.Replace(r.recipe(t), hosttest.WebImage, "registry.example.com/team/web:2", 1)
		testutil.OK(t, r.stacks.WriteFile("web", "compose.pkl", by))
		r.putBackUpdate(t.Context(), "web", change)
		if r.recipe(t) != by {
			t.Fatal("a person's change was undone")
		}
	})
}

func TestRulePutsBackWhatWasNotSent(t *testing.T) {
	r, _, _ := ruleRig(t)
	old, change := r.recipe(t), r.due(t, "minor")[0]
	edit := recipeEdit{s: r.Service, stack: r.stack(t), change: change, file: "compose.pkl", old: old, new: strings.Replace(old, hosttest.WebImage, hosttest.LaterImage, 1)}
	if err := edit.write(); err != nil || !edit.written || r.recipe(t) == old {
		t.Fatal(err)
	}
	r.putBackUpdate(t.Context(), "web", change)
	if r.recipe(t) != old {
		t.Fatal(r.recipe(t))
	}
}

func TestRuleUpdatesTheSameTag(t *testing.T) {
	r, _, after := ruleRig(t)
	r.host.UpdateState = agentapi.UpdateState_UPDATE_STATE_AVAILABLE
	r.check(t)
	dependent := &agentapi.PlannedChange{Verb: "restart", Resource: &agentapi.DeployResource{Kind: "container", Name: "db-app", Service: "db"}, Fields: []*agentapi.PlannedField{{Name: "reason"}}}
	*after = []*agentapi.PlannedChange{hosttest.NewImage(), dependent}
	old := r.recipe(t)
	out, err := r.rule(t, r.due(t, "same")[0])
	if err != nil || !out.Sent || r.recipe(t) != old {
		t.Fatal(out, err)
	}
	// Found since, it is no longer offered.
	if out, err = r.rule(t, webhooks.UpdateChange{Step: "same", Images: []string{"web " + hosttest.WebImage + "@sha256:gone"}}); !errors.Is(err, hostdeploy.ErrNothingToUpdate) || out.Sent {
		t.Fatal(out, err)
	}
}

// A rule leaves a stopped stack stopped, whatever the last check found.
func TestRuleLeavesAStoppedStack(t *testing.T) {
	r, _, _ := ruleRig(t)
	due := r.due(t, "minor")
	if len(due) != 1 {
		t.Fatal(due)
	}
	old, applies := r.recipe(t), r.host.Applies
	for _, status := range []string{"Exited (0) 1 hour ago", ""} {
		r.host.Existing = nil
		if status != "" {
			r.host.Existing = []*agentapi.Container{{Id: "web", Name: "web-web", Stack: "web", State: "exited", Status: status}}
		}
		out, err := r.rule(t, due[0])
		if stopReason(err) != webhooks.ReasonStackStopped || out.Sent || r.host.Applies != applies || r.recipe(t) != old {
			t.Errorf("status %q: %v %+v", status, err, out)
		}
	}
}
