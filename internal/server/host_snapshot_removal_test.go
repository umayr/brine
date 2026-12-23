package server

import (
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/webhooks"
)

func removalStep(id, state string) *agentapi.ResourceResult {
	return &agentapi.ResourceResult{Resource: &agentapi.DeployResource{Kind: "snapshot", Name: id, Service: "db"}, Verb: "remove", State: state}
}

// A person's API up deletes expired snapshots only when it says so, and answers
// with each one's ID and state. A failed or unknown one never reads as removed.
func TestAPIUpAnswersEachRemoval(t *testing.T) {
	s, _, host, _ := hostAutomationRig(t)
	hs, r := hostStacks{s}, httptest.NewRequest("POST", "/", nil)
	if out := hs.RunUp(r, "example", "owner", false, true); out.Refused != "snapshot_removal_unsupported" || host.applies != 0 {
		t.Fatalf("older agent: %+v", out)
	}
	host.removal = true
	host.resources = []*agentapi.ResourceResult{removalStep("s1", "done"), removalStep("s2", "failed"), removalStep("s3", "unknown")}
	if out := hs.Run(r, "example", "owner", "up", ""); out.Outcome != "success" || host.last.GetRemoveSnapshots() {
		t.Fatalf("plain up asked for removal: %+v", out)
	}
	out := hs.RunUp(r, "example", "owner", false, true)
	want := []string{"remove db s1: removed", "remove db s2: remove_failed", "remove db s3: remove_unknown"}
	if out.Outcome != "success" || !host.last.GetRemoveSnapshots() || !slices.Equal(out.Snapshots, want) {
		t.Fatalf("%+v", out)
	}
	if !strings.Contains(out.Note, "s2 of db failed") || !strings.Contains(out.Note, "s3 of db was deleted is unknown") || strings.Contains(out.Note, "s1") {
		t.Fatalf("note: %s", out.Note)
	}
}

// A deploy held back by an earlier removal changed nothing. The answer says so,
// what to do, and the host's own words.
func TestAPIUpHeldBackByARemovalSaysWhatToDo(t *testing.T) {
	s, _, host, _ := hostAutomationRig(t)
	host.outcome, host.reason = "declined", "snapshot_failed"
	host.detail = `service "db" was not replaced: an earlier removal of its stored snapshots is not settled: container dill-snapshot-1 is still running`
	out := hostStacks{s}.Run(httptest.NewRequest("POST", "/", nil), "example", "owner", "up", "")
	if out.Outcome != "failure" || out.Reason != "target_declined" {
		t.Fatalf("%+v", out)
	}
	for _, want := range []string{"Nothing was changed", "See on the host that its dill-snapshot- container has ended", "then try again", "dill-snapshot-1 is still running"} {
		if !strings.Contains(out.Note, want) {
			t.Fatalf("note lacks %q: %s", want, out.Note)
		}
	}
}

// A decline for any other reason says which, in the host's words: "declined"
// alone does not tell an engine that failed a call from a stale review.
func TestAPIUpDeclinedSaysWhatTheHostSaid(t *testing.T) {
	s, _, host, _ := hostAutomationRig(t)
	host.outcome, host.reason = "declined", "engine_unavailable"
	host.detail = "volume with name dill-state-1 already\nexists"
	out := hostStacks{s}.Run(httptest.NewRequest("POST", "/", nil), "example", "owner", "up", "")
	if out.Outcome != "failure" || out.Reason != "target_declined" {
		t.Fatalf("%+v", out)
	}
	if want := "Nothing was changed. The host said: engine_unavailable: volume with name dill-state-1 already exists"; out.Note != want {
		t.Fatalf("note: %q", out.Note)
	}
}

// With automatic rollback on, a trigger's deploy asks for both. One that failed,
// was rolled back or was declined says nothing of a snapshot being deleted.
func TestTriggerDeployThatDidNotSucceedDeletesNothing(t *testing.T) {
	for name, tc := range map[string]struct{ outcome, container string }{
		"rolled back": {"failed", "restored"}, "failed": {"failed", "failed"}, "declined": {"declined", "not_attempted"},
	} {
		t.Run(name, func(t *testing.T) {
			s, d, host, tr := hostAutomationRig(t)
			host.removal, host.outcome = true, tc.outcome
			host.resources = []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app"}, Verb: "recreate", State: tc.container}}
			if got := run(d, tr, "one"); got.Outcome == "success" || !host.last.GetRemoveSnapshots() || !host.last.GetRollback() {
				t.Fatalf("%+v %+v", got, host.last)
			}
			if got := eventSnapshots(records(t, s)[0]); len(got) != 0 {
				t.Fatalf("%+v", got)
			}
		})
	}
}

// A trigger's deploy deletes expired snapshots without being asked, and its
// event carries the ID and state of each.
func TestTriggerDeployReportsRemovals(t *testing.T) {
	s, d, host, tr := hostAutomationRig(t)
	host.removal = true
	host.resources = []*agentapi.ResourceResult{removalStep("s1", "done"), removalStep("s2", "unknown")}
	if got := run(d, tr, "one"); got.Outcome != "success" || !host.last.GetRemoveSnapshots() {
		t.Fatalf("%+v", got)
	}
	got := eventSnapshots(records(t, s)[0])
	want := []webhooks.EventSnapshot{{Service: "db", Operation: "remove", State: "removed", ID: "s1"}, {Service: "db", Operation: "remove", State: "remove_unknown", ID: "s2"}}
	if !slices.Equal(got, want) {
		t.Fatalf("%+v", got)
	}
}

// An update with only snapshots to delete is not up to date.
func TestAPIUpdateWithOnlyRemovalsIsNotUpToDate(t *testing.T) {
	plan := &agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{{Verb: "none"}}, Removals: []*agentapi.PlannedRemoval{{Service: "db", Waiting: 1}}}
	if !nothingToDo(plan) {
		t.Fatal("one that waits is nothing to do")
	}
	plan.Removals[0].Snapshots = []*agentapi.RemovableSnapshot{{Id: "s1"}}
	if nothingToDo(plan) {
		t.Fatal("one to delete is something to do")
	}
}

// An event holds only so many snapshots. When a shorter keep rule expires many
// at once, those deleted are named before those only marked.
func TestEventNamesDeletedSnapshotsFirst(t *testing.T) {
	s, d, host, tr := hostAutomationRig(t)
	host.removal = true
	for i := range 20 {
		host.resources = append(host.resources, &agentapi.ResourceResult{Resource: &agentapi.DeployResource{Kind: "snapshot", Name: fmt.Sprintf("e%d", i), Service: "db"}, Verb: "keep", State: "kept"})
	}
	host.resources = append(host.resources, removalStep("s1", "done"), removalStep("s2", "failed"))
	run(d, tr, "one")
	got := eventSnapshots(records(t, s)[0])
	if len(got) != 22 || got[0].ID != "s1" || got[1].ID != "s2" || got[2].ID != "e0" {
		t.Fatalf("%+v", got)
	}
}
