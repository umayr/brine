package web

import (
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

// sentRecord saves a deploy of the rig's stack sent in minutes from now, which
// is after the stack was made, with the plan it was to run.
func (r *deployRig) sentRecord(t *testing.T, minutes int, outcome hostdeploy.Outcome, plan *agentapi.DeployPlan) *hostdeploy.Record {
	t.Helper()
	rec := hosttest.Record("h1", hostdeploy.ActionUp, outcome, "workspace", "", -time.Duration(minutes)*time.Minute, "")
	rec.Stack, rec.StackID = "web", "web"
	var err error
	rec.Plan, err = protojson.Marshal(plan)
	testutil.OK(t, err)
	testutil.OK(t, r.svc.Store.Save(rec))
	return rec
}

func imagePlan(ref, id string) *agentapi.DeployPlan {
	return &agentapi.DeployPlan{Images: &agentapi.PlanImages{Items: []*agentapi.PlannedImage{{Reference: ref, Id: "sha256:" + strings.Repeat(id, 64), Services: []string{"app"}}}}}
}

// Only the entries the History tab shows are built, so what it shows must not
// depend on the others being built: the request that blocks, however old, and
// the tag of an image that only an older record names.
func TestHistoryKeepsWhatOlderRecordsSay(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	testutil.OK(t, r.store.SetHost("web", "h1"))
	blocking := r.sentRecord(t, 1, hostdeploy.OutcomeUnknown, imagePlan("docker.io/library/app:old-name", "b"))
	for i := range historyPage + 4 {
		r.sentRecord(t, 10+i, hostdeploy.OutcomeSucceeded, imagePlan("docker.io/library/app:filler", "a"))
	}
	newest := imagePlan("docker.io/library/app:new-name", "c")
	newest.Changes = []*agentapi.PlannedChange{{Verb: "recreate", Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app", Service: "app"},
		Fields: []*agentapi.PlannedField{{Name: "image_id", Before: "sha256:" + strings.Repeat("b", 64), After: "sha256:" + strings.Repeat("c", 64)}}}}
	last := r.sentRecord(t, 100, hostdeploy.OutcomeSucceeded, newest)

	body := r.historyTab()
	for _, want := range []string{`data-host-record="` + blocking.RequestID, `data-host-record="` + last.RequestID, "app:old-name", "app:new-name", "history?show=" + strconv.Itoa(2*historyPage)} {
		if !strings.Contains(body, want) {
			t.Errorf("the tab lacks %q", want)
		}
	}
	if n := strings.Count(body, `data-host-record="`); n != historyPage+1 {
		t.Errorf("%d requests shown, want the one that blocks and %d others", n, historyPage)
	}
}

// Each record's plan is decoded a few times, not once for every row. The plans
// are large, so what is allocated counts the decodes.
func TestHistoryDecodesDoNotGrowWithTheSquareOfTheRecords(t *testing.T) {
	r := newDeployRig(t)
	testutil.OK(t, r.store.SetHost("web", "h1"))
	const records, size = 60, 64 << 10
	for i := range records {
		plan := imagePlan("docker.io/library/app:1", "a")
		plan.Digest = strings.Repeat("d", size)
		r.sentRecord(t, i+1, hostdeploy.OutcomeSucceeded, plan)
	}
	r.historyTab() // reads and keeps the records
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	body := r.historyTab()
	runtime.ReadMemStats(&after)
	if n := strings.Count(body, `data-host-record="`); n != historyPage {
		t.Fatalf("%d requests shown", n)
	}
	// Once per row would be records*historyPage, 192 MB and more.
	if got := (after.TotalAlloc - before.TotalAlloc) / size; got > 12*records {
		t.Errorf("a request allocated as much as %d plans, for %d records", got, records)
	}
}
