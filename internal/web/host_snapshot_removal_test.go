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
	"github.com/umayr/brine/internal/hosttest"
)

const expiredID, retriedID = "snap-expired", "snap-retried"

// removalRig is a stack on a host that can delete two expired snapshots of web,
// keeps two more for later, and leaves db's alone.
func removalRig(t *testing.T, target string) *deployRig {
	t.Helper()
	r := rollbackRig(t, target)
	withRemovals(r)
	return r
}

func withRemovals(r *deployRig) {
	r.host.Removal, r.host.Saves = true, true
	r.host.Removals = []*agentapi.PlannedRemoval{
		{Service: "web", Waiting: 2, Why: "1 was saved with other mounts", Snapshots: []*agentapi.RemovableSnapshot{
			{Id: expiredID, Kind: "update", ImageId: "sha256:old", Created: timestamppb.New(time.Date(2026, 3, 4, 5, 6, 0, 0, time.UTC))},
			{Id: retriedID, Kind: "safety", ImageId: "sha256:older", Retry: true},
		}},
		{Service: "db", Why: "the backup storage is not mounted"},
	}
}

func removalResult(id, state string) *agentapi.ResourceResult {
	return &agentapi.ResourceResult{Resource: &agentapi.DeployResource{Kind: "snapshot", Name: id, Service: "web"}, Verb: "remove", State: state, Detail: "exit 1"}
}

func hasAll(t *testing.T, what, page string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(page, want) {
			t.Fatalf("%s lacks %q: %s", what, want, page)
		}
	}
}

func hasNone(t *testing.T, what, page string, unwanted ...string) {
	t.Helper()
	for _, no := range unwanted {
		if strings.Contains(page, no) {
			t.Fatalf("%s has %q: %s", what, no, page)
		}
	}
}

// The review names each snapshot the deploy deletes, those that wait and why
// others are left, and what was reviewed is what is sent.
func TestReviewListsExactlyWhatIsDeleted(t *testing.T) {
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r := removalRig(t, target)
			review := r.plan(nil)
			hasAll(t, "review", review, `data-removal="`+expiredID+`"`, `data-removal="`+retriedID+`"`, "2026-03-04 05:06 UTC", "sha256:old",
				"a safety copy", "Tried before without success", "2 more of web wait for a later deploy", "1 was saved with other mounts",
				"the backup storage is not mounted", "This cannot be undone", `data-remove="off"`)
			if !r.lastPlanned().GetRemoveSnapshots() {
				t.Fatal("not planned")
			}
			r.apply(t, review)
			if got := r.host.Applied; !got.GetRequest().GetRemoveSnapshots() || got.GetDigest() != "d" {
				t.Fatalf("applied %v", got)
			}
		})
	}
}

// Turned off, a review deletes nothing and says so, and the other choices on it
// keep it off.
func TestRemovalTurnedOffDeletesNothing(t *testing.T) {
	r := removalRig(t, "paired")
	for _, form := range []url.Values{{"remove": {"off"}}, {"remove": {"yes"}}} {
		review := r.plan(form)
		hasAll(t, "review", review, "4 of web could be deleted. This deletes none.", `data-remove="on"`, `data-remove="off"`, "data-host-remove-choice")
		hasNone(t, "review", review, "data-host-removal-warning", "data-removal=\"")
		r.apply(t, review)
		if r.host.Applied.GetRequest().GetRemoveSnapshots() {
			t.Fatal("asked for removal")
		}
	}
}

// An older agent is sent nothing about removal. Its refusal of a recipe with a
// remove command says to update it.
func TestOlderAgentIsNeverAskedToRemove(t *testing.T) {
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r := removalRig(t, target)
			r.host.Removal, r.host.Removals = false, nil
			review := r.plan(nil)
			hasNone(t, "review", review, "data-host-removals", "data-host-remove-choice")
			if r.lastPlanned().GetRemoveSnapshots() {
				t.Fatal("asked an older agent")
			}
			plans := len(r.host.PlanReqs)
			if out := r.plan(url.Values{"remove": {"on"}}); strings.Contains(out, "data-host-apply-button") || len(r.host.PlanReqs) != plans {
				t.Fatalf("asked for: %s", out)
			}
			ctx := context.Background()
			if _, err := r.handler.deploys.Up(ctx, "web", "api: k", false, true); !errors.Is(err, hostdeploy.ErrRemovalUnsupported) || r.host.Applies != 0 {
				t.Fatalf("API up: %v", err)
			}
			if _, err := r.handler.deploys.UpdatePull(ctx, "web", "api: k", nil, false, true); !errors.Is(err, hostdeploy.ErrRemovalUnsupported) || len(r.host.Pulled) != 0 {
				t.Fatalf("API update: %v", err)
			}
			for detail, what := range map[string]string{
				`snapshot: unknown property "remove"`:    "a remove command",
				`service "web": unknown property "gpus"`: "a service with GPUs",
			} {
				r.host.Refusal = &agentapi.Refusal{Reason: "invalid_config", Detail: detail}
				hasAll(t, "refusal", r.plan(nil), "Update this host", "The stack file has "+what)
			}
		})
	}
}

// The agent lost the ability after the review: nothing is sent.
func TestRemovalIsNotAppliedToAnAgentThatLostIt(t *testing.T) {
	r := removalRig(t, "paired")
	id := requestID(t, r.plan(nil))
	r.host.Removal = false
	r.post("/web/stacks/web/host/apply", url.Values{"request": {id}, "take_over": {"on"}})
	if r.host.Applies != 0 {
		t.Fatal("sent")
	}
}

func TestRemovalChoiceNeedsACSRFTokenAndASession(t *testing.T) {
	r := removalRig(t, "paired")
	form := url.Values{"action": {"up"}, "remove": {"on"}}
	if w := r.do("POST", "/web/stacks/web/host/plan", map[string]string{"Cookie": r.session["Cookie"]}, form); w.Code != 403 {
		t.Fatalf("without a CSRF token: %d", w.Code)
	}
	if w := r.do("POST", "/web/stacks/web/host/plan", nil, form); w.Code == 200 {
		t.Fatalf("without a session: %d", w.Code)
	}
	if len(r.host.PlanReqs) != 0 {
		t.Fatal("planned")
	}
}

// A restore, a go back and an action that is not a deploy delete nothing.
func TestOnlyDeploysAndUpdatesDelete(t *testing.T) {
	r := dataRig(t, "paired")
	withRemovals(r)
	review := r.plan(restorePlan())
	if hasNone(t, "restore", review, "data-host-remove-choice", "data-host-removal-warning"); r.lastPlanned().GetRemoveSnapshots() {
		t.Fatal("a restore asked for removal")
	}
	ask := restorePlan()
	ask.Set("remove", "on")
	plans := len(r.host.PlanReqs)
	if out := r.plan(ask); strings.Contains(out, "data-host-apply-button") || len(r.host.PlanReqs) != plans {
		t.Fatalf("restore with removal: %s", out)
	}
	if r.plan(url.Values{"action": {"start"}}); r.lastPlanned().GetRemoveSnapshots() {
		t.Fatal("a start asked for removal")
	}
}

// An update deletes them too, and planning again to turn it off pulls nothing.
func TestUpdateRemovalChoice(t *testing.T) {
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r, _ := updateRig(t, target, hosttest.NewImage())
			withRemovals(r)
			_, review, _ := pullAnswer(r.post("/web/stacks/web/host/update-pull", url.Values{}))
			if hasAll(t, "review", review, `data-removal="`+expiredID+`"`); !r.lastPlanned().GetRemoveSnapshots() {
				t.Fatal("not planned")
			}
			pulled := len(r.host.Pulled)
			again := r.plan(url.Values{"action": {"update"}, "remove": {"off"}, "request": {requestID(t, review)}})
			if hasAll(t, "again", again, "This deletes none."); r.lastPlanned().GetRemoveSnapshots() || len(r.host.Pulled) != pulled {
				t.Fatal("still asked, or pulled again")
			}
			hasAll(t, "pull step", r.plan(url.Values{"action": {"update"}, "remove": {"off"}}), `name="remove" value="off"`)
			r.post("/web/stacks/web/host/update-pull", url.Values{"remove": {"off"}})
			if r.lastPlanned().GetRemoveSnapshots() {
				t.Fatal("the pull dropped the choice")
			}
		})
	}
}

// A person's API call deletes only when it says so.
func TestAPIDeletesOnlyWhenAsked(t *testing.T) {
	r := removalRig(t, "local")
	ctx := context.Background()
	for _, remove := range []bool{false, true} {
		if _, err := r.handler.deploys.Up(ctx, "web", "api: k", false, remove); err != nil || r.host.Applied.GetRequest().GetRemoveSnapshots() != remove {
			t.Fatalf("up %v: %v", remove, err)
		}
		if _, err := r.handler.deploys.UpdatePull(ctx, "web", "api: k", nil, false, remove); err != nil || r.lastPlanned().GetRemoveSnapshots() != remove {
			t.Fatalf("update %v: %v", remove, err)
		}
	}
	if _, err := r.handler.deploys.Run(ctx, "web", "api: k", "up", "", nil); err != nil || r.host.Applied.GetRequest().GetRemoveSnapshots() {
		t.Fatalf("plain up: %v", err)
	}
}

// An automatic deploy asks where the agent can. What that deletes is what the
// plan lists, which is nothing for a recipe without a remove command.
func TestUnattendedDeployAsksWhereItCan(t *testing.T) {
	for _, target := range bothTargets {
		for name, can := range map[string]bool{"supported": true, "older agent": false} {
			t.Run(target+"/"+name, func(t *testing.T) {
				r := removalRig(t, target)
				r.host.Removal, r.host.Removals = can, nil
				out, err := r.handler.deploys.Unattended(context.Background(), "web", "webhook: nightly", nil)
				if err != nil || !out.Sent || r.host.Applied.GetRequest().GetRemoveSnapshots() != can {
					t.Fatalf("%+v %v", out, err)
				}
				if plan, err := hostdeploy.PlanOf(out.Record); err != nil || len(plan.GetRemovals()) != 0 {
					t.Fatalf("removals without a remove command: %v %v", plan.GetRemovals(), err)
				}
			})
		}
	}
}

func TestAutomaticDeploySettingSaysItDeletes(t *testing.T) {
	r := removalRig(t, "paired")
	hasAll(t, "stack page", r.page("/stacks/web"), "deletes expired snapshots, for good, where the stack file has a remove command")
}

// A removal that failed or has no known end leaves the deploy succeeded, is
// never shown as removed, offers no acknowledgement and stays in Attention
// until a later deploy removes the snapshot.
func TestFailedAndUnknownRemovalsStayVisible(t *testing.T) {
	for _, target := range bothTargets {
		for state, want := range map[string]struct{ label, note, attention string }{
			"failed":  {"Deploy succeeded · expired snapshot not deleted", "Deleting the expired snapshot " + expiredID + " of web failed", "Expired snapshot of web not deleted"},
			"unknown": {"Deploy succeeded · snapshot removal unknown", "first stops what is left of the command", "Snapshot removal of web unknown"},
		} {
			t.Run(target+"/"+state, func(t *testing.T) {
				r := removalRig(t, target)
				review := r.plan(nil)
				r.host.Resources = []*agentapi.ResourceResult{removalResult(expiredID, state), removalResult(retriedID, "done")}
				if rec := r.apply(t, review); rec.Outcome != hostdeploy.OutcomeSucceeded {
					t.Fatalf("outcome %q", rec.Outcome)
				}
				history := r.history()
				hasAll(t, "history", history, want.label, want.note, `data-snapshot-result="remove_`+state+`"`, `data-snapshot-result="removed"`, expiredID, retriedID)
				hasNone(t, "history", history, "/host/acknowledge")
				hasAll(t, "attention", r.page("/attention"), want.attention, expiredID)
				hasNone(t, "attention", r.page("/attention"), retriedID)

				review = r.plan(nil)
				r.host.Resources = []*agentapi.ResourceResult{removalResult(expiredID, "done")}
				r.apply(t, review)
				hasNone(t, "attention after", r.page("/attention"), want.attention)
			})
		}
	}
}

// Once a removal was started the snapshot cannot be restored, whatever came of
// it, and the list says what did. Dill's fingerprint of where it is never shows.
func TestSnapshotListShowsRemovals(t *testing.T) {
	for state, want := range map[string]string{
		"removing": "is being deleted", "removed": "was deleted by the remove command", "remove_failed": "may be partly deleted", "remove_unknown": "is unknown",
	} {
		t.Run(state, func(t *testing.T) {
			r := dataRig(t, "paired")
			r.host.Saved[0].State = state
			page := r.savedPage()
			hasAll(t, "list", page, savedID, ">"+state+"<", want)
			hasNone(t, "list", page, "data-snapshot-restore")
		})
	}
}

// A storage marker is read by the deploy itself: before it, neither a warning
// nor a pass, and nothing to confirm.
func TestDeferredStorageCheckIsNeutral(t *testing.T) {
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r := rollbackRig(t, target)
			r.host.Checks = &agentapi.PlanChecks{Items: []*agentapi.PlanCheck{storageCheck("deferred", "read when deploying")}}
			review := r.plan(nil)
			hasAll(t, "review", review, `ui-word-waiting">checked when deploying<`, "data-host-apply-button")
			hasNone(t, "review", review, "data-host-checks-passed", "A preflight check failed", "data-host-apply-button disabled")
		})
	}
}

func storageCheck(status, detail string) *agentapi.PlanCheck {
	return &agentapi.PlanCheck{Id: "storage.marker", Status: status, Detail: detail, Remedy: "mount the storage", Resource: &agentapi.DeployResource{Kind: "bind", Name: "/mnt/nas/photos", Service: "web"}}
}

// A plan that cannot tell whether an earlier removal has ended says what to do,
// for a save and for a restore, and can still be applied: the host settles it
// first or declines.
func TestPlanSaysAnEarlierRemovalIsUnsettled(t *testing.T) {
	for _, target := range bothTargets {
		for name, form := range map[string]url.Values{"save": nil, "restore": restorePlan()} {
			t.Run(target+"/"+name, func(t *testing.T) {
				r := dataRig(t, target)
				check := &agentapi.PlanCheck{Id: "snapshot.ready", Status: "unknown", Resource: &agentapi.DeployResource{Kind: "snapshot", Name: "web", Service: "web"},
					Detail: "an earlier removal of a stored snapshot of service web has to be proven ended before its data is saved or restored"}
				r.host.Checks = &agentapi.PlanChecks{Items: []*agentapi.PlanCheck{check}}
				review := r.plan(form)
				hasAll(t, "review", review, "has to be proven ended", "To fix: deploy: the host stops what is left", "see on the host that the remove command has ended", "data-host-apply-button")
				hasNone(t, "review", review, "A preflight check failed", "data-host-checks-passed")
			})
		}
	}
}

// A save or restore declined over an earlier removal changed nothing, and says
// what holds it back and what to do. A save that itself failed says none of it.
func TestDeclinedByAnEarlierRemovalSaysWhatToDo(t *testing.T) {
	const todo = "the remove command of an earlier deploy may still be running"
	for _, target := range bothTargets {
		for what, form := range map[string]url.Values{"replaced": nil, "restored": restorePlan()} {
			t.Run(target+"/"+what, func(t *testing.T) {
				r := dataRig(t, target)
				review := r.plan(form)
				r.host.Outcome, r.host.Reason = hostdeploy.OutcomeDeclined, "snapshot_failed"
				r.host.Detail = `service "web" was not ` + what + `: an earlier removal of its stored snapshots is not settled: container dill-snapshot-1 is still running`
				id := requestID(t, review)
				r.post("/web/stacks/web/host/apply", url.Values{"request": {id}, "take_over": {"on"}, "confirm": {"web"}})
				history := r.history()
				hasAll(t, "history", history, "Deploy declined", "Nothing was changed", todo, "then try again", "without saving it is not held back", "dill-snapshot-1 is still running")
				hasNone(t, "history", history, "/host/acknowledge")
			})
		}
	}
	r := rollbackRig(t, "paired")
	review := r.plan(nil)
	r.host.Outcome, r.host.Reason, r.host.Detail = hostdeploy.OutcomeDeclined, "snapshot_failed", "saving its data failed"
	r.apply(t, review)
	hasNone(t, "another decline", r.history(), todo)
}

// An automatic deploy with automatic rollback asks for both. When it fails, is
// rolled back or is declined, no snapshot is shown as deleted or as one whose
// deletion went wrong.
func TestAutomaticRollbackDeletesNothing(t *testing.T) {
	for _, target := range bothTargets {
		for name, tc := range map[string]struct {
			outcome          hostdeploy.Outcome
			container, label string
		}{
			"rolled back": {hostdeploy.OutcomeFailed, "restored", "previous containers restored"},
			"failed":      {hostdeploy.OutcomeFailed, "failed", "Deploy failed"},
			"declined":    {hostdeploy.OutcomeDeclined, "not_attempted", "Deploy declined"},
		} {
			t.Run(target+"/"+name, func(t *testing.T) {
				r := removalRig(t, target)
				r.handler.EnableMetrics(r.svc.Store)
				r.host.Outcome, r.host.Resources = tc.outcome, []*agentapi.ResourceResult{result("container", "web-app", tc.container)}
				out, err := r.handler.deploys.Unattended(context.Background(), "web", "webhook: nightly", nil)
				if in := r.host.Applied.GetRequest(); err != nil || !out.Sent || !in.GetRollback() || !in.GetRemoveSnapshots() {
					t.Fatalf("%+v %v %v", out, err, in)
				}
				history := r.history()
				hasAll(t, "history", history, tc.label)
				hasNone(t, "history", history, "data-snapshot-result", expiredID, "Succeeded")
				hasNone(t, "attention", r.page("/attention"), expiredID, "Expired snapshot", "Snapshot removal")
				host := map[string]string{"local": "local", "paired": "edge"}[target]
				hasSamples(t, r.scrape(), `brine_stack_snapshot_removals_unfinished{host="`+host+`",stack="web",result="failed"} 0`,
					`brine_stack_snapshot_removals_unfinished{host="`+host+`",stack="web",result="unknown"} 0`)
			})
		}
	}
}

// A manual job refused for its storage has failed, and says why on its step.
func TestRefusedJobShowsItsStorageCheck(t *testing.T) {
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r := rollbackRig(t, target)
			r.host.Actions = []string{"up", "job"}
			review := r.plan(url.Values{"action": {"job"}, "job": {"seed"}})
			r.host.Outcome = hostdeploy.OutcomeFailed
			r.host.Resources = []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "job", Name: "seed"}, Verb: "run", State: "failed", Detail: "the storage marker of /mnt/nas/photos is missing"}}
			r.apply(t, review)
			history := r.history()
			hasAll(t, "history", history, "the storage marker of /mnt/nas/photos is missing", "Job seed failed")
			hasNone(t, "history", history, "Succeeded")
		})
	}
}

// A deploy declined for its storage says which check failed and that nothing
// was changed.
func TestDeclinedStorageCheckIsShown(t *testing.T) {
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r := rollbackRig(t, target)
			review := r.plan(nil)
			r.host.Outcome, r.host.Reason = hostdeploy.OutcomeDeclined, "check_failed"
			r.host.ResultChecks = []*agentapi.PlanCheck{storageCheck("fail", "the marker is missing")}
			r.apply(t, review)
			history := r.history()
			hasAll(t, "history", history, "the marker is missing", "/mnt/nas/photos", "mount the storage", "nothing was changed", "Images may have been pulled")
			hasNone(t, "history", history, "Succeeded")
		})
	}
}

// An unknown removal that a later deploy settles on the host without deleting
// anything itself, as an API deploy does before its save, does not stay unknown
// in Attention or in the metrics.
func TestSettledRemovalIsNoLongerUnknown(t *testing.T) {
	const unknown = "Snapshot removal of web unknown"
	for _, target := range bothTargets {
		for settled, want := range map[string]struct{ failed, attention string }{
			"removed": {"0", ""}, "remove_failed": {"1", "Expired snapshot of web not deleted"},
		} {
			t.Run(target+"/"+settled, func(t *testing.T) {
				r := removalRig(t, target)
				r.handler.EnableMetrics(r.svc.Store)
				review := r.plan(nil)
				r.host.Resources = []*agentapi.ResourceResult{removalResult(expiredID, "unknown")}
				r.host.Saved = []*agentapi.DataSnapshot{{Id: expiredID, Service: "web", State: "remove_unknown"}}
				r.apply(t, review)
				hasAll(t, "attention", r.page("/attention"), unknown)
				r.host.Resources, r.host.Saved[0].State = nil, settled
				if _, err := r.handler.deploys.Run(context.Background(), "web", "api: k", "up", "", nil); err != nil || r.host.Applied.GetRequest().GetRemoveSnapshots() {
					t.Fatal(err)
				}
				page := r.page("/attention")
				hasNone(t, "attention after", page, unknown)
				hasAll(t, "attention after", page, want.attention)
				host := map[string]string{"local": "local", "paired": "edge"}[target]
				hasSamples(t, r.scrape(), `brine_stack_snapshot_removals_unfinished{host="`+host+`",stack="web",result="failed"} `+want.failed,
					`brine_stack_snapshot_removals_unfinished{host="`+host+`",stack="web",result="unknown"} 0`)
			})
		}
	}
}

// With nothing expired there is nothing to choose.
func TestReviewWithNothingExpiredOffersNoRemoval(t *testing.T) {
	r := removalRig(t, "paired")
	r.host.Removals = []*agentapi.PlannedRemoval{{Service: "web"}}
	hasNone(t, "review", r.plan(nil), "data-host-removals", "data-host-remove-choice", "Expired snapshots")
}
