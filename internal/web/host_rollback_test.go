package web

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

var bothTargets = []string{"paired", "local"}

// rollbackRig is a stack on target whose agent reports rollback and recover.
func rollbackRig(t *testing.T, target string) *deployRig {
	t.Helper()
	var r *deployRig
	if target == "local" {
		r, _ = newLocalDeployRig(t)
	} else {
		r = newDeployRig(t)
		r.store.SetHost("web", "h1")
	}
	r.host.actions = []string{"up", "recover"}
	return r
}

func (r *deployRig) plan(form url.Values) string {
	return r.post("/web/stacks/web/host/plan", form).Body.String()
}

// apply applies the review and returns its record.
func (r *deployRig) apply(t *testing.T, review string) *hostdeploy.Record {
	t.Helper()
	id := requestID(t, review)
	if w := r.post("/web/stacks/web/host/apply", url.Values{"request": {id}, "take_over": {"on"}}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body.String())
	}
	rec, err := r.svc.Store.Load("web", id)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func (r *deployRig) history() string {
	return r.do("GET", "/web/stacks/web/host/history", r.session, nil).Body.String()
}

func (r *deployRig) lastPlanned() *agentapi.DeployRequest {
	return r.host.planReqs[len(r.host.planReqs)-1].GetRequest()
}

func result(kind, name, state string) *agentapi.ResourceResult {
	return &agentapi.ResourceResult{Resource: &agentapi.DeployResource{Kind: kind, Name: name, Service: "web"}, Verb: "recreate", State: state}
}

// Rollback is on by default, and a failed update whose containers are back says
// so, never as a success.
func TestFailedDeployWithRollbackSaysRestored(t *testing.T) {
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r := rollbackRig(t, target)
			review := r.plan(nil)
			if !strings.Contains(review, "Put the old containers back if this fails") || !strings.Contains(review, " checked aria-describedby") || !r.lastPlanned().GetRollback() {
				t.Fatalf("review: %s", review)
			}
			r.host.outcome, r.host.resources = "failed", []*agentapi.ResourceResult{result("container", "web-app", "restored")}
			rec := r.apply(t, review)
			if rec.RollbackState() != hostdeploy.RolledBack {
				t.Fatalf("record: %s %s", rec.State, rec.Outcome)
			}
			history := r.history()
			for _, want := range []string{"previous containers restored", "data-rolled-back", "not restored"} {
				if !strings.Contains(history, want) {
					t.Fatalf("history lacks %q: %s", want, history)
				}
			}
			if strings.Contains(history, "Succeeded") {
				t.Fatalf("history claims success: %s", history)
			}
		})
	}
}

func TestPartlyRestoredIsUnknown(t *testing.T) {
	for _, target := range bothTargets {
		for _, outcome := range []string{"failed", "unknown"} {
			t.Run(target+"/"+outcome, func(t *testing.T) {
				r := rollbackRig(t, target)
				r.host.rootless = true
				review := r.plan(nil)
				r.host.outcome, r.host.resources = outcome, []*agentapi.ResourceResult{result("container", "web-app", "restored"), result("container", "web-db", "unknown")}
				if got := r.apply(t, review).RollbackState(); got != hostdeploy.RollbackUncertain {
					t.Fatalf("state %q", got)
				}
				history := r.history()
				if !strings.Contains(history, "cannot tell whether the previous containers are all back") || !strings.Contains(history, "AppArmor") || strings.Contains(history, "Succeeded") {
					t.Fatalf("history: %s", history)
				}
			})
		}
	}
}

// Dill refuses some rollbacks. Brine shows why and offers a review without,
// which the operator has to ask for.
func TestUnsupportedRollbackIsOfferedWithoutNotDropped(t *testing.T) {
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r := rollbackRig(t, target)
			r.host.rollbackRefusal = "the project has a pre-deploy job"
			out := r.plan(nil)
			if !strings.Contains(out, "pre-deploy job") || !strings.Contains(out, "Review without rollback") || strings.Contains(out, "data-host-apply-button") || len(r.host.planReqs) != 1 {
				t.Fatalf("%d plans: %s", len(r.host.planReqs), out)
			}
			review := r.plan(url.Values{"rollback": {"off"}})
			if r.lastPlanned().GetRollback() || strings.Contains(review, " checked aria-describedby") {
				t.Fatalf("review: %s", review)
			}
			r.apply(t, review)
			if r.host.applied.GetRequest().GetRollback() {
				t.Fatal("applied with rollback")
			}
		})
	}
}

// An older agent ignores the fields it does not know, so it is never offered or
// sent rollback or recover.
func TestOlderAgentIsNeverSentRollbackOrRecover(t *testing.T) {
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r := rollbackRig(t, target)
			r.host.actions = []string{"up"}
			review := r.plan(nil)
			if !strings.Contains(review, "data-host-no-rollback") || strings.Contains(review, "data-replan") || r.lastPlanned().GetRollback() {
				t.Fatalf("review: %s", review)
			}
			plans := len(r.host.planReqs)
			if out := r.plan(url.Values{"rollback": {"on"}}); strings.Count(out, "Nothing was sent.") != 1 {
				t.Fatalf("notice: %s", out)
			}
			for _, form := range []url.Values{{"rollback": {"on"}}, {"action": {"recover"}, "recover": {"previous"}}} {
				if out := r.plan(form); strings.Contains(out, "data-host-apply-button") || len(r.host.planReqs) != plans {
					t.Fatalf("%v: %d plans: %s", form, len(r.host.planReqs)-plans, out)
				}
			}
			ctx := context.Background()
			if _, err := r.handler.AutomateHostUp(ctx, "web", "api: k", true, false); !errors.Is(err, hostdeploy.ErrRollbackUnsupported) {
				t.Fatalf("rollback: %v", err)
			}
			if _, err := r.handler.AutomateHostRecover(ctx, "web", "api: k", "previous"); err == nil {
				t.Fatal("recover was accepted")
			}
			if len(r.host.planReqs) != plans || r.host.applies != 0 {
				t.Fatalf("sent %d plans, %d applies", len(r.host.planReqs)-plans, r.host.applies)
			}
		})
	}
}

// An agent that stops reporting rollback after the review is not sent it.
func TestRollbackIsNotAppliedToAnAgentThatLostIt(t *testing.T) {
	r := rollbackRig(t, "paired")
	review := r.plan(nil)
	r.host.actions = []string{"up"}
	r.post("/web/stacks/web/host/apply", url.Values{"request": {requestID(t, review)}, "take_over": {"on"}})
	if r.host.applies != 0 {
		t.Fatal("sent rollback to an agent that would ignore it")
	}
}

func aside(service, image, id, verb string) *agentapi.PlannedChange {
	return &agentapi.PlannedChange{Verb: verb, Resource: &agentapi.DeployResource{Kind: "container", Name: "web-" + service, Service: service},
		Container: &agentapi.PlannedContainer{Id: id, Image: image, Created: timestamppb.New(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))}}
}

func TestInterruptedUpdateIsRecoveredEitherWay(t *testing.T) {
	for _, target := range bothTargets {
		for choice, sent := range map[string]agentapi.RecoverChoice{
			"previous": agentapi.RecoverChoice_RECOVER_CHOICE_PREVIOUS,
			"current":  agentapi.RecoverChoice_RECOVER_CHOICE_CURRENT,
		} {
			t.Run(target+"/"+choice, func(t *testing.T) {
				r := rollbackRig(t, target)
				r.host.refusal = &agentapi.Refusal{Reason: "update_interrupted"}
				out := r.plan(nil)
				for _, want := range []string{"Review recovering previous containers", "Review recovering current containers"} {
					if !strings.Contains(out, want) {
						t.Fatalf("notice lacks %q: %s", want, out)
					}
				}
				r.host.refusal = nil
				r.host.answer = func(*agentapi.DeployRequest) []*agentapi.PlannedChange {
					return []*agentapi.PlannedChange{aside("app", "web:1", "0123456789abcdef0000", "restore"), aside("app", "web:2", "fedcba98765432100000", "remove")}
				}
				uploads := r.host.uploads
				review := r.plan(url.Values{"action": {"recover"}, "recover": {choice}})
				for _, want := range []string{"web:1", "web:2", "0123456789ab<", "2026-03-04 05:06:07 UTC", "Recover " + choice + " on"} {
					if !strings.Contains(review, want) {
						t.Fatalf("review lacks %q: %s", want, review)
					}
				}
				got := r.lastPlanned()
				if got.GetRecover() != sent || got.GetRecipe() != nil || got.GetRollback() || r.host.uploads != uploads {
					t.Fatalf("planned %v, %d uploads", got, r.host.uploads-uploads)
				}
				rec := r.apply(t, review)
				if rec.Recover() != choice || r.host.applied.GetRequest().GetRecover() != sent || rec.RequestID == "" {
					t.Fatalf("applied %v", r.host.applied)
				}
				if history := r.history(); !strings.Contains(history, "Recover") {
					t.Fatalf("history: %s", history)
				}
			})
		}
	}
}

func TestRecoverWithNothingSetAsideSaysSo(t *testing.T) {
	r := rollbackRig(t, "local")
	r.host.answer = func(*agentapi.DeployRequest) []*agentapi.PlannedChange { return []*agentapi.PlannedChange{} }
	out := r.plan(url.Values{"action": {"recover"}, "recover": {"previous"}})
	if !strings.Contains(out, "Nothing to settle") || strings.Contains(out, "data-host-apply-button") {
		t.Fatalf("%s", out)
	}
	if _, err := r.handler.AutomateHostRecover(context.Background(), "web", "api: k", "previous"); !errors.Is(err, hostdeploy.ErrNothingToRecover) {
		t.Fatalf("api: %v", err)
	}
}

func TestRecoverNeedsAChoiceAndACSRFToken(t *testing.T) {
	r := rollbackRig(t, "paired")
	for _, choice := range []string{"", "both"} {
		if out := r.plan(url.Values{"action": {"recover"}, "recover": {choice}}); strings.Contains(out, "data-host-apply-button") || len(r.host.planReqs) != 0 {
			t.Fatalf("%q: %s", choice, out)
		}
	}
	noToken := map[string]string{"Cookie": r.session["Cookie"]}
	w := r.do("POST", "/web/stacks/web/host/plan", noToken, url.Values{"action": {"recover"}, "recover": {"previous"}})
	if w.Code != 403 || len(r.host.planReqs) != 0 {
		t.Fatalf("without a CSRF token: %d", w.Code)
	}
}

// The containers changed between the review and the apply: the host refuses,
// and nothing is shown as recovered.
func TestContainersChangedSinceTheReview(t *testing.T) {
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r := rollbackRig(t, target)
			r.host.answer = func(*agentapi.DeployRequest) []*agentapi.PlannedChange {
				return []*agentapi.PlannedChange{aside("app", "web:1", "0123456789abcdef", "restore")}
			}
			review := r.plan(url.Values{"action": {"recover"}, "recover": {"previous"}})
			r.host.applyRefusal = &agentapi.Refusal{Reason: "review_changed"}
			w := r.post("/web/stacks/web/host/apply", url.Values{"request": {requestID(t, review)}, "take_over": {"on"}})
			body := w.Body.String() + r.history()
			if strings.Contains(body, "Succeeded") || strings.Contains(body, "outcome=succeeded") || !strings.Contains(body, "review_changed") {
				t.Fatalf("%d %s", w.Code, body)
			}
		})
	}
}

// Containers an update set aside are offered for recovery on the stack page,
// with no default.
func TestStackPageOffersRecoveryOfSetAsideContainers(t *testing.T) {
	r := rollbackRig(t, "paired")
	r.host.existing = []*agentapi.Container{{Id: "c1", Name: "web-app.dill-previous", Image: "web:1", State: "exited", Stack: "web", Labels: map[string]string{"dill.stack": "web"}}}
	body := r.do("GET", "/stacks/web", r.session, nil).Body.String()
	for _, want := range []string{`id="update-interrupted"`, "web-app.dill-previous", "Recover previous containers", "Recover current containers"} {
		if !strings.Contains(body, want) {
			t.Fatalf("page lacks %q", want)
		}
	}
	r.host.actions = []string{"up"}
	body = r.do("GET", "/stacks/web", r.session, nil).Body.String()
	if !strings.Contains(body, `id="update-interrupted"`) || strings.Contains(body, "Recover previous containers") {
		t.Fatal("an older agent was offered recovery")
	}
}

// Update rolls back too, and planning again to turn it off pulls nothing more.
func TestUpdateRollbackChoice(t *testing.T) {
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r, _ := updateRig(t, target, newImage())
			r.host.actions = []string{"up", "recover"}
			out := r.post("/web/stacks/web/host/update-pull", url.Values{}).Body.String()
			_, review, _ := strings.Cut(out, htmlMarker+"\n")
			if !strings.Contains(review, "Put the old containers back if this fails") || !r.lastPlanned().GetRollback() {
				t.Fatalf("review: %s", out)
			}
			pulled := len(r.host.pulled)
			again := r.plan(url.Values{"action": {"update"}, "rollback": {"off"}, "request": {requestID(t, review)}})
			got := r.lastPlanned()
			if !strings.Contains(again, "data-host-apply-button") || got.GetRollback() || got.GetPull() != agentapi.PullPolicy_PULL_POLICY_NEVER || len(r.host.pulled) != pulled {
				t.Fatalf("planned %v, %d more pulls: %s", got, len(r.host.pulled)-pulled, again)
			}
			// Without a review to plan again, the choice goes on to the pull.
			if step := r.plan(url.Values{"action": {"update"}, "rollback": {"off"}}); !strings.Contains(step, `name="rollback" value="off"`) {
				t.Fatalf("pull step: %s", step)
			}
		})
	}
}

func TestUpdateUnsupportedRollback(t *testing.T) {
	r, _ := updateRig(t, "local", newImage())
	r.host.actions = []string{"up", "recover"}
	r.host.rollbackRefusal = "the project shares a network"
	out := r.post("/web/stacks/web/host/update-pull", url.Values{}).Body.String()
	if !strings.Contains(out, "shares a network") || !strings.Contains(out, "Review without rollback") || strings.Contains(out, "data-host-apply-button") || reviewed(t, r) != 0 {
		t.Fatalf("%s", out)
	}
}

func TestAPIUpdateRollbackNeedsSupport(t *testing.T) {
	r, _ := updateRig(t, "local", newImage())
	r.host.actions = []string{"up"}
	if _, err := r.handler.UpdatePull(context.Background(), "web", "api: k", nil, true, false); !errors.Is(err, hostdeploy.ErrRollbackUnsupported) || len(r.host.pulled) != 0 {
		t.Fatalf("%v, %d pulls", err, len(r.host.pulled))
	}
	r.host.actions = []string{"up", "recover"}
	update, err := r.handler.UpdatePull(context.Background(), "web", "api: k", nil, true, false)
	if err != nil || !update.Record.Rollback() {
		t.Fatalf("%v", err)
	}
}

// A first deploy had no previous containers, and a rootful engine is not
// rootless Podman: the note speaks of neither.
func TestUnknownRollbackSpeaksOnlyOfWhatApplies(t *testing.T) {
	for name, c := range map[string]struct {
		verb           string
		rootless       bool
		previous, note bool
	}{
		"first deploy":    {"create", false, false, false},
		"first, rootless": {"create", true, false, false},
		"rootful":         {"recreate", false, true, false},
		"rootless":        {"recreate", true, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := rollbackRig(t, "paired")
			r.host.verb, r.host.rootless = c.verb, c.rootless
			review := r.plan(nil)
			r.host.outcome = "unknown"
			if got := r.apply(t, review).RollbackState(); got != hostdeploy.RollbackUncertain {
				t.Fatalf("state %q", got)
			}
			history := r.history()
			if strings.Contains(history, "previous containers") != c.previous || strings.Contains(history, "rootless Podman") != c.note {
				t.Fatalf("history: %s", history)
			}
		})
	}
}
