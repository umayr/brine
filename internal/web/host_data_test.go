package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/webhooks"
)

const savedID, safetyID = "snap-before", "snap-safety"

// dataRig is a stack deployed once by a host that saved web's data and can
// restore it.
func dataRig(t *testing.T, target string) *deployRig {
	t.Helper()
	r := rollbackRig(t, target)
	r.host.actions = []string{"up", "start", "recover"}
	r.host.pinned, r.host.saves, r.host.restoring = true, true, true
	r.host.images = []*agentapi.PlannedImage{planImage(webImage, "web")}
	r.host.resources = []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app", Service: "web"}, Verb: "create", State: "done", ImageId: "sha256:new"}}
	r.host.steps = []*agentapi.PlannedSnapshot{{Service: "web", Action: "save"}}
	first := r.apply(t, r.plan(nil))
	r.host.steps, r.host.resources = nil, nil
	r.host.snapshots = []*agentapi.Snapshot{{SnapshotId: first.SnapshotID, Stack: "web", Digest: first.ArchiveDigest}}
	r.host.saved = []*agentapi.DataSnapshot{{Id: savedID, Service: "web", State: "saved", ImageId: "sha256:old", Kind: "update", RequestId: first.RequestID}}
	return r
}

// A snapshot this stack did not save, which the host lists by the stack's name,
// is restored only when that snapshot is confirmed on its own.
func TestUnrecordedSnapshotTakesItsOwnConfirmation(t *testing.T) {
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r := dataRig(t, target)
			r.host.saved[0].RequestId = strings.Repeat("0", 32)
			r.host.saved[0].Created = timestamppb.New(time.Date(2026, 3, 4, 5, 6, 0, 0, time.UTC))
			if page := r.savedPage(); !strings.Contains(page, "No record in Brine") || !strings.Contains(page, "data-snapshot-restore") {
				t.Fatalf("list: %s", page)
			}
			review := r.plan(restorePlan())
			for _, want := range []string{`data-host-unrecorded="web"`, `value="` + savedID + `"`, "2026-03-04 05:06 UTC", "sha256:old", "no record in Brine", `name="confirm"`} {
				if !strings.Contains(review, want) {
					t.Fatalf("review lacks %q: %s", want, review)
				}
			}
			id, applies := requestID(t, review), r.host.applies
			for _, ticked := range [][]string{nil, {safetyID}} {
				w := r.post("/web/stacks/web/host/apply", url.Values{"request": {id}, "confirm": {"web"}, "unrecorded": ticked})
				if w.Code == 200 || r.host.applies != applies {
					t.Fatalf("ticked %v: %d %s", ticked, w.Code, w.Body.String())
				}
			}
			if w := r.post("/web/stacks/web/host/apply", url.Values{"request": {id}, "unrecorded": {savedID}}); w.Code == 200 || r.host.applies != applies {
				t.Fatalf("without the name: %d", w.Code)
			}
			if w := r.post("/web/stacks/web/host/apply", url.Values{"request": {id}, "confirm": {"web"}, "unrecorded": {savedID}}); w.Code != 200 || r.host.applies != applies+1 {
				t.Fatalf("apply: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

// The API's restore sends it only with its own field.
func TestUnrecordedSnapshotOverTheAPI(t *testing.T) {
	r := dataRig(t, "paired")
	r.host.saved[0].RequestId = ""
	applies := r.host.applies
	restore := func(unrecorded bool) (hostdeploy.AutomateResult, error) {
		return r.handler.AutomateHostRestore(context.Background(), "web", "api", "web", savedID, "web", unrecorded, true)
	}
	if out, err := restore(false); !errors.Is(err, hostdeploy.ErrUnrecordedSnapshot) || out.Sent || r.host.applies != applies {
		t.Fatalf("without the field: %+v %v", out, err)
	}
	if out, err := restore(true); err != nil || !out.Sent || r.host.applies != applies+1 {
		t.Fatalf("with it: %+v %v", out, err)
	}
}

// After a stack was deleted and created again no deploy of it is recorded, so
// the restore deploys the current source, on the images the host has.
func TestRestoreWithNoEarlierDeployDeploysTheCurrentSource(t *testing.T) {
	r := dataRig(t, "paired")
	born := time.Now()
	r.svc.Known = func(string) (time.Time, error) { return born, nil }
	dbImage := "sha256:" + strings.Repeat("d", 64)
	db := planImage("db:1", "db")
	db.Id = dbImage
	r.host.images = []*agentapi.PlannedImage{planImage(webImage, "web"), db}
	review := r.plan(restorePlan())
	for _, want := range []string{"data-host-current-source", "saved by an earlier stack of this name", `data-host-unrecorded="web"`} {
		if !strings.Contains(review, want) {
			t.Fatalf("review lacks %q: %s", want, review)
		}
	}
	sent := r.lastPlanned()
	if sent.GetImages()["web"] != "sha256:old" || sent.GetImages()["db"] != dbImage || sent.GetRestore()["web"] != savedID {
		t.Fatalf("sent: %v", sent)
	}

	db.Id = ""
	if out := r.plan(restorePlan()); strings.Contains(out, "data-host-apply-button") || !strings.Contains(out, "does not have the image of db") {
		t.Fatalf("an image that is gone: %s", out)
	}
}

// What stops a restore is named.
func TestRestoreSaysWhatIsMissing(t *testing.T) {
	r := dataRig(t, "paired")
	out := r.plan(url.Values{"action": {"up"}, "restore": {"db:" + savedID}})
	if !strings.Contains(out, "snapshot of service web, not db") {
		t.Fatalf("service: %s", out)
	}
	r.host.saved[0].ImageId = ""
	if out = r.plan(restorePlan()); !strings.Contains(out, "did not record the image") {
		t.Fatalf("image: %s", out)
	}
}

func TestSnapshotOrigin(t *testing.T) {
	record := &hostdeploy.Record{Host: "h", State: hostdeploy.StateRecorded, RequestID: "a"}
	all := []*hostdeploy.Record{record}
	for name, c := range map[string]struct {
		own  []*hostdeploy.Record
		id   string
		want string
	}{
		"this stack's": {all, "a", ""},
		"earlier":      {nil, "a", hostdeploy.OriginEarlierStack},
		"no record":    {all, "b", hostdeploy.OriginNoRecord},
	} {
		if got := hostdeploy.SnapshotOrigin(c.own, all, "h", &agentapi.DataSnapshot{RequestId: c.id}); got != c.want {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func (r *deployRig) savedPage() string {
	return r.do("GET", "/web/stacks/web/host/snapshots", r.session, nil).Body.String()
}

func restorePlan() url.Values {
	return url.Values{"action": {"up"}, "restore": {"web:" + savedID}}
}

// A restore's review says which deploy's files it runs, and when the current
// source is no longer those.
func TestRestoreReviewSaysWhatItRedeploys(t *testing.T) {
	r := dataRig(t, "paired")
	out := r.plan(restorePlan())
	for _, want := range []string{"data-host-redeploys", "from the workspace files of the deploy", "has the same files"} {
		if !strings.Contains(out, want) {
			t.Fatalf("review lacks %q: %s", want, out)
		}
	}
	if err := r.store.WriteFile("web", "compose.pkl", "amends \"x\"\n// newer\n"); err != nil {
		t.Fatal(err)
	}
	if out = r.plan(restorePlan()); !strings.Contains(out, "differs from these files and is not deployed") {
		t.Fatalf("review: %s", out)
	}
}

// Only a stack with an enabled deploy trigger is told that triggers go on.
func TestRestoreReviewSaysTriggersAreNotPaused(t *testing.T) {
	r := dataRig(t, "paired")
	svc, err := webhooks.Open(webhooks.Config{Directory: t.TempDir() + "/hooks", EncryptionKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	r.handler.EnableWebhooks(svc, nil)
	if out := r.plan(restorePlan()); strings.Contains(out, "data-host-triggers") {
		t.Fatalf("no trigger: %s", out)
	}
	stack, err := r.store.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.SaveTrigger(context.Background(), webhooks.Trigger{Name: "Release", StackID: webhooks.StackID("web", stack.CreatedAt), TargetID: "local", Action: "deploy", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if out := r.plan(restorePlan()); !strings.Contains(out, "data-host-triggers") {
		t.Fatalf("trigger: %s", out)
	}
}

// A review says what is saved, and a save is skipped only by the choice made on
// it, which plans again.
func TestReviewShowsSavesAndSkipsOnlyByChoice(t *testing.T) {
	r := dataRig(t, "paired")
	if out := r.plan(nil); strings.Contains(out, "data-host-snapshots") || len(r.lastPlanned().GetSkipSnapshots()) > 0 {
		t.Fatalf("review without snapshot steps: %s", out)
	}
	r.host.steps = []*agentapi.PlannedSnapshot{{Service: "web", Action: "save"}}
	out := r.plan(nil)
	for _, want := range []string{"data-host-snapshots", "for at most 5m", "Runs in a container", `data-snapshot-skip="web"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("review lacks %q: %s", want, out)
		}
	}
	if strings.Contains(out, "data-host-skip-warning") || len(r.lastPlanned().GetSkipSnapshots()) > 0 {
		t.Fatalf("skipped unasked: %s", out)
	}
	r.host.steps[0].Action = "skipped"
	out = r.plan(url.Values{"action": {"up"}, "skip": {"web"}})
	if !slices.Equal(r.lastPlanned().GetSkipSnapshots(), []string{"web"}) || !strings.Contains(out, "data-host-skip-warning") {
		t.Fatalf("skip: %v %s", r.lastPlanned(), out)
	}
}

func TestRestoreIsReviewedAndConfirmedByName(t *testing.T) {
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r := dataRig(t, target)
			if page := r.savedPage(); !strings.Contains(page, "data-snapshot-restore") {
				t.Fatalf("list: %s", page)
			}
			r.host.steps = []*agentapi.PlannedSnapshot{{Service: "web", Action: "restore", SnapshotId: savedID, ImageId: "sha256:old"}}
			uploads := r.host.uploads
			review := r.plan(restorePlan())
			req := r.lastPlanned()
			if req.GetRestore()["web"] != savedID || req.GetImages()["web"] != "sha256:old" || req.GetRollback() || r.host.uploads != uploads {
				t.Fatalf("request: %v", req)
			}
			for _, want := range []string{"Everything written after that time is lost", `name="confirm"`, "data-host-apply-button"} {
				if !strings.Contains(review, want) {
					t.Fatalf("review lacks %q: %s", want, review)
				}
			}
			id, applies := requestID(t, review), r.host.applies
			for _, typed := range []string{"", "Web"} {
				w := r.post("/web/stacks/web/host/apply", url.Values{"request": {id}, "confirm": {typed}})
				if w.Code == 200 || r.host.applies != applies {
					t.Fatalf("confirm %q: %d %s", typed, w.Code, w.Body.String())
				}
			}
			if w := r.do("POST", "/web/stacks/web/host/apply", map[string]string{"Cookie": r.session["Cookie"]}, url.Values{"request": {id}, "confirm": {"web"}}); w.Code != 403 || r.host.applies != applies {
				t.Fatalf("without a CSRF token: %d", w.Code)
			}
			if w := r.post("/web/stacks/web/host/apply", url.Values{"request": {id}, "confirm": {"web"}}); w.Code != 200 || r.host.applies != applies+1 {
				t.Fatalf("apply: %d %s", w.Code, w.Body.String())
			}
			if got := r.host.applied.GetRequest().GetRestore()["web"]; got != savedID {
				t.Fatalf("applied: %v", r.host.applied)
			}
		})
	}
}

// Nothing is offered or sent to an agent that does not report it, and nothing
// without a person restores.
func TestRestoreRefusals(t *testing.T) {
	r := dataRig(t, "paired")
	plans := len(r.host.planReqs)
	if out := r.plan(url.Values{"action": {"up"}, "restore": {"web:gone"}}); strings.Contains(out, "data-host-apply-button") || len(r.host.planReqs) != plans {
		t.Fatalf("unknown snapshot: %s", out)
	}
	if _, err := r.handler.AutomateHostRestore(context.Background(), "web", "api", "web", savedID, "", false, true); !errors.Is(err, hostdeploy.ErrConfirmStack) {
		t.Fatalf("automated without the name: %v", err)
	}

	review := r.plan(restorePlan())
	applies := r.host.applies
	r.host.restoring = false // replaced by an older agent
	if w := r.post("/web/stacks/web/host/apply", url.Values{"request": {requestID(t, review)}, "confirm": {"web"}}); w.Code != 409 || r.host.applies != applies {
		t.Fatalf("apply on an older agent: %d %s", w.Code, w.Body.String())
	}
	plans = len(r.host.planReqs)
	if out := r.plan(restorePlan()); strings.Contains(out, "data-host-apply-button") || len(r.host.planReqs) != plans {
		t.Fatalf("plan on an older agent: %s", out)
	}
	if page := r.savedPage(); strings.Contains(page, "data-snapshot-restore") {
		t.Fatalf("offered: %s", page)
	}
}

func TestUnavailableSavedDataIsNotEmpty(t *testing.T) {
	r := dataRig(t, "paired")
	r.host.savedErr = errors.New("the agent did not answer")
	if page := r.savedPage(); !strings.Contains(page, "data-snapshots-unavailable") || strings.Contains(page, "data-snapshots-empty") {
		t.Fatalf("list: %s", page)
	}
}

// The safety copy of a restore only the host knows of is offered when its list
// can be read, and said to be unread when it cannot.
func TestUnreadSafetyCopyIsNotNone(t *testing.T) {
	for _, readable := range []bool{true, false} {
		r := dataRig(t, "paired")
		r.host.dataUnknown = []*agentapi.UnknownData{{Service: "web", SnapshotId: savedID, RequestId: safetyID}}
		if !readable {
			r.host.savedErr = errors.New("the agent did not answer")
		}
		r.plan(url.Values{"action": {"up"}})
		page := r.do("GET", "/stacks/web", r.session, nil).Body.String()
		if !strings.Contains(page, `data-data-unknown="web"`) || strings.Contains(page, "data-unknown-safety-unread") == readable {
			t.Fatalf("readable %v: %s", readable, page)
		}
	}
}

// A restore with no known outcome leaves the data unknown, with three ways on,
// and accepting it says the command may still be writing.
func TestUnknownRestoreOffersThreeWaysOn(t *testing.T) {
	r := dataRig(t, "paired")
	review := r.plan(restorePlan())
	r.host.outcome = hostdeploy.OutcomeUnknown
	r.host.resources = []*agentapi.ResourceResult{
		{Resource: &agentapi.DeployResource{Kind: "snapshot", Name: safetyID, Service: "web"}, Verb: "save", State: "done"},
		{Resource: &agentapi.DeployResource{Kind: "snapshot", Name: savedID, Service: "web"}, Verb: "restore", State: "unknown"},
	}
	r.host.saved = append(r.host.saved, &agentapi.DataSnapshot{Id: safetyID, Service: "web", State: "saved", ImageId: "sha256:new", Kind: "safety"})
	id := requestID(t, review)
	// What the host answers when asked again afterwards.
	r.host.dataUnknown = []*agentapi.UnknownData{{Service: "web", SnapshotId: savedID, RequestId: id}}
	r.post("/web/stacks/web/host/apply", url.Values{"request": {id}, "confirm": {"web"}})
	rec, err := r.svc.Store.Load("web", id)
	if err != nil {
		t.Fatal(err)
	}

	records, err := r.svc.Store.List("web")
	if err != nil {
		t.Fatal(err)
	}
	unknown := hostdeploy.DataUnknown(records, rec.Host)
	if len(unknown) != 1 || unknown[0].Service != "web" || unknown[0].SnapshotID != savedID || unknown[0].SafetyID != safetyID || !unknown[0].MayBeWriting {
		t.Fatalf("unknown: %+v; record %s %s %v %v %s", unknown, rec.State, rec.Outcome, rec.Host, rec.Restores(), rec.Result)
	}
	// The unanswered request blocks every way on until it is acknowledged.
	page := r.do("GET", "/stacks/web", r.session, nil).Body.String()
	if !strings.Contains(page, `data-data-unknown="web"`) || strings.Contains(page, "data-unknown-accept") {
		t.Fatalf("page: %s", page)
	}
	if w := r.post("/web/stacks/web/host/acknowledge", url.Values{"request": {rec.RequestID}}); w.Code != 200 {
		t.Fatalf("acknowledge: %d %s", w.Code, w.Body.String())
	}
	page = r.do("GET", "/stacks/web", r.session, nil).Body.String()
	for _, want := range []string{"data-unknown-retry", "data-unknown-safety", "data-unknown-accept"} {
		if !strings.Contains(page, want) {
			t.Fatalf("page lacks %q: %s", want, page)
		}
	}
	accept := r.plan(url.Values{"action": {"up"}, "accept": {"web"}})
	if !slices.Equal(r.lastPlanned().GetAcceptData(), []string{"web"}) || !strings.Contains(accept, "data-host-may-be-writing") || !strings.Contains(accept, `name="confirm"`) {
		t.Fatalf("accept: %v %s", r.lastPlanned(), accept)
	}
}

// Acknowledge answers that the unknown request has been inspected.
func (d *deployHost) Acknowledge(context.Context, *agentapi.AcknowledgeRequest, ...grpc.CallOption) (*agentapi.AcknowledgeResponse, error) {
	return &agentapi.AcknowledgeResponse{Answer: &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{
		Outcome: string(hostdeploy.OutcomeUnknown), Acknowledged: true, Resources: d.resources}}}}, nil
}

// The choice to skip a save on an Update's review plans again without pulling.
func TestUpdateReviewKeepsTheSkip(t *testing.T) {
	r, _ := updateRig(t, "paired", newImage())
	r.host.saves = true
	r.host.steps = []*agentapi.PlannedSnapshot{{Service: "web", Action: "save"}}
	out := r.post("/web/stacks/web/host/update-pull", pullForm("registry.example.com", "", "")).Body.String()
	pulls := len(r.host.pulled)
	r.plan(url.Values{"action": {"update"}, "request": {requestID(t, out)}, "skip": {"web"}})
	if !slices.Equal(r.lastPlanned().GetSkipSnapshots(), []string{"web"}) || len(r.host.pulled) != pulls {
		t.Fatalf("planned %v, %d pulls", r.lastPlanned(), len(r.host.pulled)-pulls)
	}
}

// A save with no known outcome says the service stays stopped, and asks the
// person to confirm that the command is no longer running.
func TestUnknownSaveAsksForTheCommandToBeConfirmedStopped(t *testing.T) {
	r := dataRig(t, "paired")
	review := r.plan(nil)
	r.host.outcome = hostdeploy.OutcomeUnknown
	r.host.resources = []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "snapshot", Name: "web", Service: "web"}, Verb: "save", State: "unknown"}}
	out := r.post("/web/stacks/web/host/apply", url.Values{"request": {requestID(t, review)}, "take_over": {"on"}}).Body.String()
	history := r.historyPage()
	for _, want := range []string{"web stays stopped", "The command is no longer running"} {
		if !strings.Contains(history, want) {
			t.Fatalf("history lacks %q: %s\n%s", want, history, out)
		}
	}
}

// A lost answer can leave a record with no restore step. Acknowledging it is not
// worded as inspecting the host and going on, and the page warns before the
// choice.
func TestLostRestoreAnswerSaysTheCommandMayStillWrite(t *testing.T) {
	r := dataRig(t, "paired")
	id := requestID(t, r.plan(restorePlan()))
	r.host.outcome, r.host.resources = hostdeploy.OutcomeUnknown, nil
	r.host.dataUnknown = []*agentapi.UnknownData{{Service: "web", SnapshotId: savedID, RequestId: id}}
	r.post("/web/stacks/web/host/apply", url.Values{"request": {id}, "confirm": {"web"}})
	history := r.historyPage()
	for _, want := range []string{"The restore of web may still be writing", "The command is no longer running"} {
		if !strings.Contains(history, want) {
			t.Fatalf("history lacks %q: %s", want, history)
		}
	}
	for _, path := range []string{"/stacks/web", "/attention"} {
		if page := r.do("GET", path, r.session, nil).Body.String(); !strings.Contains(page, "may still be writing") {
			t.Fatalf("%s: %s", path, page)
		}
	}
}

// Skipping a save on a review that accepts data plans the accept again, not an
// ordinary update.
func TestSkipKeepsTheAcceptedData(t *testing.T) {
	r := dataRig(t, "paired")
	r.host.outcome = hostdeploy.OutcomeFailed
	r.host.dataUnknown = []*agentapi.UnknownData{{Service: "web"}}
	r.post("/web/stacks/web/host/apply", url.Values{"request": {requestID(t, r.plan(restorePlan()))}, "confirm": {"web"}})
	r.host.steps = []*agentapi.PlannedSnapshot{{Service: "db", Action: "save"}}
	out := r.plan(url.Values{"action": {"up"}, "accept": {"web"}})
	if !strings.Contains(out, `data-accept="web" data-skip="" data-skip-toggle="db"`) {
		t.Fatalf("review: %s", out)
	}
}

// Data can only be accepted where Brine knows it is unknown.
func TestAcceptNeedsUnknownData(t *testing.T) {
	r := dataRig(t, "paired")
	plans := len(r.host.planReqs)
	if out := r.plan(url.Values{"action": {"up"}, "accept": {"web"}}); strings.Contains(out, "data-host-apply-button") || len(r.host.planReqs) != plans {
		t.Fatalf("accept: %s", out)
	}
}

// A host's name for a service stays one value of what a button sends.
func TestAHostsServiceNameAddsNothingToAPlan(t *testing.T) {
	r := dataRig(t, "paired")
	r.host.saved[0].Service = `web","remove":"on`
	page := r.savedPage()
	_, vals, found := strings.Cut(page, `hx-vals="`)
	vals, _, _ = strings.Cut(vals, `"`)
	var sent map[string]string
	if err := json.Unmarshal([]byte(html.UnescapeString(vals)), &sent); !found || err != nil || len(sent) != 2 || sent["restore"] != `web","remove":"on:`+savedID {
		t.Fatalf("%q sends %v (%v)", vals, sent, err)
	}
}
