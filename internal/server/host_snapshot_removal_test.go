package server

import (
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
