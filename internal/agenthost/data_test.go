package agenthost

import (
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
)

func TestSavedDataGoesToBrineAsDillRecordsIt(t *testing.T) {
	t.Parallel()
	c, fake, _, _ := deploying(t)
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	fake.saved = []host.SnapshotRecord{{ID: "a1", Service: "db", State: host.SnapshotExpired, Created: at, ImageID: "sha256:1", Kind: host.SnapshotSafety}}
	out, err := c.ListDataSnapshots(t.Context(), &agentapi.ListDataSnapshotsRequest{Stack: "media"})
	if err != nil {
		t.Fatal(err)
	}
	items := out.GetSnapshots().GetItems()
	if len(items) != 1 || items[0].GetState() != "expired" || items[0].GetKind() != "safety" || !items[0].GetCreated().AsTime().Equal(at) {
		t.Fatal(out)
	}
	// A refusal is an answer, never an empty list.
	fake.planErr = &host.Error{Reason: host.ReasonStateUnavailable}
	out, err = c.ListDataSnapshots(t.Context(), &agentapi.ListDataSnapshotsRequest{Stack: "media"})
	if err != nil || out.GetSnapshots() != nil || out.GetRefusal().GetReason() != string(host.ReasonStateUnavailable) {
		t.Fatal(out, err)
	}
}

func TestSnapshotRequestFieldsAndPlanReachDill(t *testing.T) {
	t.Parallel()
	d := &Deploying{}
	s := &Service{}
	request, err := s.hostRequest(d, &agentapi.DeployRequest{Action: agentapi.DeployAction_DEPLOY_ACTION_UP, Stack: "media",
		SkipSnapshots: []string{"db"}, Restore: map[string]string{"db": "a1"}, AcceptData: []string{"web"}})
	if err != nil || request.Restore["db"] != "a1" || len(request.SkipSnapshots) != 1 || len(request.AcceptData) != 1 {
		t.Fatal(request, err)
	}
	if request, err := s.hostRequest(d, &agentapi.DeployRequest{Action: agentapi.DeployAction_DEPLOY_ACTION_UP, Stack: "media"}); err != nil || request.Restore != nil {
		t.Fatal(request, err)
	}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	saves := planMessage(host.Plan{SaveSchedules: []host.PlanSaveSchedule{{Service: "db", Change: host.JobChanged}}}).GetSaveSchedules()
	if len(saves) != 1 || saves[0].GetService() != "db" || saves[0].GetChange() != "changed" {
		t.Error(saves)
	}
	if jobs := planMessage(host.Plan{Jobs: []host.PlanJob{{Job: "hello", Change: host.JobRemoved}}}).GetJobs(); len(jobs) != 1 || jobs[0].GetJob() != "hello" || jobs[0].GetChange() != "removed" {
		t.Fatal(jobs)
	}
	plan := planMessage(host.Plan{
		Snapshots:   []host.SnapshotStep{{Service: "db", Action: host.SnapshotRestore, SnapshotID: "a1", Created: at, ImageID: "sha256:1", Stops: []string{"web"}}},
		DataUnknown: []host.DataUnknown{{Service: "db", SnapshotID: "a1", RequestID: "r", Restored: true}},
	})
	if step := plan.GetSnapshots()[0]; step.GetAction() != "restore" || !step.GetCreated().AsTime().Equal(at) || step.GetStops()[0] != "web" {
		t.Fatal(step)
	}
	if u := plan.GetDataUnknown()[0]; u.GetRequestId() != "r" || !u.GetRestored() {
		t.Fatal(u)
	}
}

func TestSnapshotRemovalReachesDillAndBrine(t *testing.T) {
	t.Parallel()
	c, fake, _, _ := deploying(t)
	for _, asked := range []bool{false, true} {
		request, err := (&Service{}).hostRequest(&Deploying{}, &agentapi.DeployRequest{Action: agentapi.DeployAction_DEPLOY_ACTION_UP, Stack: "media", RemoveSnapshots: asked})
		if err != nil || request.RemoveSnapshots != asked {
			t.Fatal(request, err)
		}
	}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	removals := planMessage(host.Plan{Removals: []host.SnapshotRemoval{{Service: "db", Waiting: 3, Why: "others are left alone",
		Snapshots: []host.RemovableSnapshot{{ID: "a1", Kind: host.SnapshotSafety, Created: at, ImageID: "sha256:1", Retry: true}}}}}).GetRemovals()
	if len(removals) != 1 || removals[0].GetService() != "db" || removals[0].GetWaiting() != 3 || removals[0].GetWhy() != "others are left alone" {
		t.Fatal(removals)
	}
	if s := removals[0].GetSnapshots(); len(s) != 1 || s[0].GetId() != "a1" || s[0].GetKind() != "safety" || !s[0].GetCreated().AsTime().Equal(at) || s[0].GetImageId() != "sha256:1" || !s[0].GetRetry() {
		t.Fatal(s)
	}
	// Where a snapshot was saved is Dill's own fingerprint and stays on the host.
	fake.saved = []host.SnapshotRecord{{ID: "a1", Service: "db", State: "remove_unknown", RemoveRequestID: "r2", Place: "fingerprint"}}
	out, err := c.ListDataSnapshots(t.Context(), &agentapi.ListDataSnapshotsRequest{Stack: "media"})
	if err != nil {
		t.Fatal(err)
	}
	if item := out.GetSnapshots().GetItems()[0]; item.GetState() != "remove_unknown" || item.GetRemoveRequestId() != "r2" || strings.Contains(item.String(), "fingerprint") {
		t.Fatal(item)
	}
}
