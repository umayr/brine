package web

import (
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/testutil"
)

func renderReview(t *testing.T, r *deployRig, action hostdeploy.Action, takeOver bool, plan *agentapi.DeployPlan) string {
	t.Helper()
	raw, err := protojson.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	rec := &hostdeploy.Record{Version: 1, RequestID: strings.Repeat("b", 32), Stack: "web", StackID: "web", Host: "h1", State: hostdeploy.StateReviewed, Action: action, TakeOver: takeOver, Plan: raw}
	d, err := reviewView(t.Context(), r.handler, rec)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r.handler.render(w, "host-review", d)
	return w.Body.String()
}

func change(verb, kind, name string) *agentapi.PlannedChange {
	return &agentapi.PlannedChange{Verb: verb, Resource: &agentapi.DeployResource{Kind: kind, Name: name}}
}

// A plan that changes nothing offers no apply, whatever its action; one with a
// hook to run or resources to take over still does.
func TestHostReviewWithNothingToChangeOffersNoApply(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	quiet := []*agentapi.PlannedChange{change("none", "container", "web-app")}
	for _, action := range []hostdeploy.Action{"", hostdeploy.ActionStop, hostdeploy.ActionDown} {
		body := renderReview(t, r, action, false, &agentapi.DeployPlan{Changes: quiet})
		if strings.Contains(body, "data-host-apply-button") || !strings.Contains(body, "data-host-nothing>Nothing to change<") || !strings.Contains(body, "/host/discard") {
			t.Errorf("action %q with nothing to change:\n%s", action, body)
		}
	}
	hooked := &agentapi.DeployPlan{Changes: quiet, Hooks: []*agentapi.PlannedHook{{Phase: "post-deploy", Job: "migrate"}}}
	if body := renderReview(t, r, "", false, hooked); !strings.Contains(body, "data-host-apply-button") {
		t.Errorf("a plan with a hook to run offers no apply:\n%s", body)
	}
	if body := renderReview(t, r, "", true, &agentapi.DeployPlan{Changes: quiet}); !strings.Contains(body, "data-host-apply-button") || !strings.Contains(body, `name="take_over"`) {
		t.Errorf("a take-over with no change offers no apply:\n%s", body)
	}
	if body := renderReview(t, r, hostdeploy.ActionStop, false, &agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{change("stop", "container", "web-app")}}); !strings.Contains(body, "data-host-apply-button") || strings.Contains(body, "data-host-nothing") {
		t.Errorf("a stop with a container to stop offers no apply:\n%s", body)
	}
}

// A plan that changes only jobs can be applied, and names each.
func TestHostReviewOffersToApplyJobsOnly(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	body := renderReview(t, r, "", false, &agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{change("none", "container", "web-app")},
		Jobs: []*agentapi.PlannedJob{{Job: "backup", Change: "added"}, {Job: "scan", Change: "changed"}, {Job: "sync", Change: "removed"}}, SaveSchedules: []*agentapi.PlannedSaveSchedule{{Service: "db", Change: "added"}}})
	if !strings.Contains(body, "data-host-apply-button") || strings.Contains(body, "Nothing to change") {
		t.Errorf("a plan that changes jobs offers no apply:\n%s", body)
	}
	for _, want := range []string{
		`ui-status-success">add</span>`, "job backup<",
		`ui-status-info">change</span>`, "job scan<",
		`ui-status-error">remove</span>`, "job sync<", "save schedule db<",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in:\n%s", want, body)
		}
	}
}

// A down's review says up front that the network stays, and what removes it,
// and a network left alone is not a reason to apply.
func TestHostDownReviewMarksTheNetworkKept(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	body := renderReview(t, r, hostdeploy.ActionDown, false, &agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{change("remove", "container", "web-app"), change("keep", "network", "web")}})
	if !strings.Contains(body, `data-changes="1"`) || strings.Count(body, "data-host-kept") != 1 || !strings.Contains(body, "Down keeps it. Teardown removes it.") || !strings.Contains(body, "data-host-apply-button") {
		t.Fatalf("down review:\n%s", body)
	}
	if strings.Count(body, ">remove<") != 1 {
		t.Fatalf("the network is still listed as removed:\n%s", body)
	}
	only := renderReview(t, r, hostdeploy.ActionDown, false, &agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{change("keep", "network", "web")}})
	if strings.Contains(only, "data-host-apply-button") || !strings.Contains(only, "data-host-kept") {
		t.Fatalf("a down that would only keep the network offers apply:\n%s", only)
	}
	// A down of a stack Brine never deployed, with only the network left, says
	// there is nothing to do rather than pointing at containers it does not list.
	raw, _ := protojson.Marshal(&agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{change("keep", "network", "web")}})
	rec := &hostdeploy.Record{Version: 1, RequestID: strings.Repeat("c", 32), Stack: "web", StackID: "web", Host: "h1", State: hostdeploy.StateReviewed, Action: hostdeploy.ActionDown, NotDeployedByBrine: true, Plan: raw}
	d, err := reviewView(t.Context(), r.handler, rec)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r.handler.render(w, "host-review", d)
	if foreign := w.Body.String(); !strings.Contains(foreign, "There is nothing to do on the host.") || strings.Contains(foreign, "acts on the containers listed below") {
		t.Fatalf("foreign down with nothing to do:\n%s", foreign)
	}
	// A resource the host plans to keep is kept, not a change, in any review.
	kept := renderReview(t, r, "", false, &agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{change("keep", "volume", "data")}})
	if !strings.Contains(kept, `data-changes="0"`) || strings.Count(kept, "data-host-kept") != 1 || strings.Contains(kept, "data-host-apply-button") {
		t.Fatalf("keep verb:\n%s", kept)
	}
	// A deploy that keeps a network is not told to remove it by hand.
	if keptNet := renderReview(t, r, "", false, &agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{change("keep", "network", "web")}}); !strings.Contains(keptNet, "data-host-kept") || strings.Contains(keptNet, "Down keeps it") {
		t.Fatalf("deploy keeping a network:\n%s", keptNet)
	}
	// A deploy that drops a network is not relabelled.
	up := renderReview(t, r, "", false, &agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{change("remove", "network", "old")}})
	if strings.Contains(up, "data-host-kept") || !strings.Contains(up, "data-host-apply-button") {
		t.Fatalf("deploy review:\n%s", up)
	}
}

// A plan that changes nothing still waits for a second person, so its review
// says whose it is before anyone discards it.
func TestHostReviewWithNothingToChangeSaysWhoseItIs(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	testutil.OK(t, r.handler.Stacks.SetApproval("web", true, "local"))
	quiet := &agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{change("none", "container", "web-app")}}
	raw, err := protojson.Marshal(quiet)
	if err != nil {
		t.Fatal(err)
	}
	rec := &hostdeploy.Record{Version: 1, RequestID: strings.Repeat("b", 32), Stack: "web", StackID: "web", Host: "h1", State: hostdeploy.StateReviewed, PlannedBy: "sso:bob", Plan: raw}
	d, err := reviewView(t.Context(), r.handler, rec)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r.handler.render(w, "host-review", d)
	if body := w.Body.String(); !strings.Contains(body, "data-host-nothing") || !strings.Contains(body, "Planned by bob") {
		t.Errorf("the review does not say whose the plan is:\n%s", body)
	}
}

func TestHostReviewNamesTheFilesTheRecipeImports(t *testing.T) {
	r := newDeployRig(t)
	for body, plan := range map[string]*agentapi.DeployPlan{
		"<summary>2 files</summary>": {Imports: []string{"../shared/web.pkl", "own.pkl"}},
		"<summary>1 file</summary>":  {Imports: []string{"own.pkl"}},
		"could not be listed":        {ImportsUnknown: true},
	} {
		if got := renderReview(t, r, "", false, plan); !strings.Contains(got, body) || strings.Contains(got, "<li class=\"stack-mono stack-break\">own.pkl</li>") == plan.ImportsUnknown {
			t.Errorf("%v:\n%s", plan, got)
		}
	}
	if got := renderReview(t, r, "", false, &agentapi.DeployPlan{}); strings.Contains(got, "data-host-imports") {
		t.Error("a recipe of one file names others")
	}
}

// A memory limit is said as people write it, and never rounded; the bytes that
// were reported stand with it.
func TestPlanSaysMemoryAsPeopleWriteIt(t *testing.T) {
	t.Parallel()
	c := change("recreate", "container", "web-app")
	c.Fields = []*agentapi.PlannedField{{Name: "memLimit", Before: "0", After: "268435456"},
		{Name: "memReservation", Before: "268435457", After: "1610612736"}}
	body := renderReview(t, newDeployRig(t), "", false, &agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{c}})
	hasAll(t, "review", body, `<span data-exact tabindex="0" title="268435456 bytes">256 MiB</span><span class="exact-time" hidden>268435456 bytes</span>`,
		">1.5 GiB</span>", ">268435457 bytes</span>", "removed: </span>0</span>")
}
