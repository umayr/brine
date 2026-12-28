package web

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
)

const otherRequest = "99999999999999999999999999999999"

// foreignUnknown is a stack whose host says a restore that Brine has no record
// of left the named services unknown, as a deleted stack of this name does.
func foreignUnknown(t *testing.T, target string, services ...string) *deployRig {
	t.Helper()
	r := dataRig(t, target)
	for _, service := range services {
		r.host.DataUnknown = append(r.host.DataUnknown, &agentapi.UnknownData{Service: service, SnapshotId: savedID, RequestId: otherRequest})
	}
	r.host.Saved[0].RequestId = otherRequest
	r.host.Saved = append(r.host.Saved, &agentapi.DataSnapshot{Id: safetyID, Service: "web", State: "saved", ImageId: "sha256:new", Kind: "safety", RequestId: otherRequest})
	return r
}

func (r *deployRig) page(path string) string { return r.do("GET", path, r.session, nil).Body.String() }

// The host names what is unknown though no record does, and the review, the
// stack page and Attention offer the ways on.
func TestUnknownDataBrineHasNoRestoreOf(t *testing.T) {
	t.Parallel()
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r := foreignUnknown(t, target, "web")
			review := r.plan(nil)
			for name, page := range map[string]string{"review": review, "stack page": r.page("/stacks/local/web")} {
				for _, want := range []string{`data-data-unknown="web"`, "Brine has no record of that restore", "data-unknown-may-be-writing", "data-unknown-retry", "data-unknown-safety", "data-unknown-accept", "99999999"} {
					if !strings.Contains(page, want) {
						t.Fatalf("%s lacks %q: %s", name, want, page)
					}
				}
			}
			if page := r.page("/attention"); !strings.Contains(page, "Data unknown: web is down") || !strings.Contains(page, "may still be writing") {
				t.Fatalf("attention: %s", page)
			}

			// Use the data as it is, with its warning.
			review = r.plan(url.Values{"action": {"up"}, "accept": {"web"}})
			if !strings.Contains(review, "data-host-may-be-writing") || strings.Contains(review, "data-host-data-unknown") {
				t.Fatalf("accept: %s", review)
			}
			applies := r.host.Applies
			if w := r.post("/web/stacks/local/web/host/apply", url.Values{"request": {requestID(t, review)}, "confirm": {"web"}}); w.Code != 200 || r.host.Applies != applies+1 {
				t.Fatalf("apply: %d %s", w.Code, w.Body.String())
			}
			if got := r.host.Applied.GetRequest().GetAcceptData(); len(got) != 1 || got[0] != "web" {
				t.Fatalf("applied: %v", got)
			}
			if page := r.page("/stacks/local/web"); strings.Contains(page, "data-data-unknown") {
				t.Fatalf("after the accept: %s", page)
			}
		})
	}
}

// Data the operator deleted is started fresh: accepted, with nothing saved
// first, on its own explanation and the stack's name.
func TestDeletedDataStartsFresh(t *testing.T) {
	t.Parallel()
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r := foreignUnknown(t, target, "web")
			review := r.plan(nil)
			for name, page := range map[string]string{"review": review, "stack page": r.page("/stacks/local/web")} {
				for _, want := range []string{"data-unknown-fresh", "The old data was deleted, start fresh", "data-unknown-fresh-help", "nothing is saved first"} {
					if !strings.Contains(page, want) {
						t.Fatalf("%s lacks %q: %s", name, want, page)
					}
				}
			}
			review = r.plan(url.Values{"action": {"up"}, "accept": {"web"}, "skip": {"web"}})
			for _, want := range []string{"data-host-start-fresh", "Start fresh on", `name="confirm"`} {
				if !strings.Contains(review, want) {
					t.Fatalf("review lacks %q: %s", want, review)
				}
			}
			for _, not := range []string{"data-host-accept-data", "data-host-skip-warning", "data-host-data-unknown"} {
				if strings.Contains(review, not) {
					t.Fatalf("review says %q: %s", not, review)
				}
			}
			id, applies := requestID(t, review), r.host.Applies
			if w := r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}}); w.Code == 200 || r.host.Applies != applies {
				t.Fatalf("without the name: %d", w.Code)
			}
			if w := r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}, "confirm": {"web"}}); w.Code != 200 || r.host.Applies != applies+1 {
				t.Fatalf("apply: %d %s", w.Code, w.Body.String())
			}
			sent := r.host.Applied.GetRequest()
			if strings.Join(sent.GetAcceptData(), ",") != "web" || strings.Join(sent.GetSkipSnapshots(), ",") != "web" {
				t.Fatalf("applied: %v", sent)
			}
		})
	}
}

// Over the API it is start_fresh, and never a service whose container may have
// written.
func TestStartFreshOverTheAPI(t *testing.T) {
	t.Parallel()
	r := foreignUnknown(t, "paired", "web")
	r.plan(nil)
	if note := r.handler.DataUnknownNote("web"); !strings.Contains(note, "start_fresh") {
		t.Fatalf("note: %s", note)
	}
	applies := r.host.Applies
	if _, err := r.handler.Deploys.Accept(context.Background(), "web", "api", []string{"web"}, "web", true, true); err != nil || r.host.Applies != applies+1 {
		t.Fatalf("start fresh: %v", err)
	}
	if sent := r.host.Applied.GetRequest(); strings.Join(sent.GetSkipSnapshots(), ",") != "web" {
		t.Fatalf("applied: %v", sent)
	}

	r = foreignUnknown(t, "paired", "web")
	r.host.DataUnknown[0].ServiceCreated = true
	r.plan(nil)
	if page := r.page("/stacks/local/web"); strings.Contains(page, "data-unknown-fresh") {
		t.Fatalf("page: %s", page)
	}
	applies = r.host.Applies
	if _, err := r.handler.Deploys.Accept(context.Background(), "web", "api", []string{"web"}, "web", true, true); !errors.Is(err, hostdeploy.ErrDataRequest) || r.host.Applies != applies {
		t.Fatalf("with a container: %v", err)
	}
}

// Restoring the snapshot the host names is restoring one Brine did not record,
// so it takes that confirmation.
func TestUnknownDataRetryTakesTheUnrecordedConfirmation(t *testing.T) {
	t.Parallel()
	r := foreignUnknown(t, "paired", "web")
	r.plan(nil)
	review := r.plan(restorePlan())
	if !strings.Contains(review, `data-host-unrecorded="web"`) || strings.Contains(review, "data-host-data-unknown") {
		t.Fatalf("retry: %s", review)
	}
}

// Dill goes on only once every unknown service has a way on, so each choice
// keeps the ones already made.
func TestTwoUnknownServicesAreBothGivenAWayOn(t *testing.T) {
	t.Parallel()
	r := foreignUnknown(t, "paired", "db", "web")
	r.plan(nil)
	review := r.plan(url.Values{"action": {"up"}, "accept": {"db"}})
	if !strings.Contains(review, `&#34;accept&#34;:&#34;db,web&#34;`) || !strings.Contains(review, `&#34;accept&#34;:&#34;db&#34;,&#34;action&#34;:&#34;up&#34;,&#34;restore&#34;:&#34;web:`+savedID) {
		t.Fatalf("review: %s", review)
	}
	r.plan(url.Values{"action": {"up"}, "accept": {"db"}, "restore": {"web:" + savedID}})
	if sent := r.lastPlanned(); sent.GetRestore()["web"] != savedID || len(sent.GetAcceptData()) != 1 {
		t.Fatalf("sent: %v", sent)
	}
	if _, err := r.handler.Deploys.Restore(context.Background(), "web", "api", "web", savedID, "web", false, true); !errors.Is(err, hostdeploy.ErrUnrecordedSnapshot) {
		t.Fatal(err)
	}
}

// A start refused over unknown data shows the ways on where it was refused.
func TestRefusedStartShowsTheWaysOn(t *testing.T) {
	t.Parallel()
	r := foreignUnknown(t, "paired", "web")
	r.host.Refusal = &agentapi.Refusal{Reason: "data_unknown", DataUnknown: r.host.DataUnknown}
	out := r.plan(url.Values{"action": {"start"}})
	if !strings.Contains(out, `data-data-unknown="web"`) || !strings.Contains(out, "data-unknown-accept") {
		t.Fatalf("notice: %s", out)
	}
}

// A plan of the whole stack that names nothing clears what was noted.
func TestNotedUnknownDataIsForgottenOnceTheHostDropsIt(t *testing.T) {
	t.Parallel()
	r := foreignUnknown(t, "paired", "web")
	r.plan(nil)
	r.host.DataUnknown = nil
	r.plan(nil)
	if page := r.page("/stacks/local/web"); strings.Contains(page, "data-data-unknown") {
		t.Fatalf("page: %s", page)
	}
}

// Over the API the data is accepted only with the warning acknowledged.
func TestAcceptUnknownDataOverTheAPI(t *testing.T) {
	t.Parallel()
	r := foreignUnknown(t, "paired", "web")
	r.plan(nil)
	applies := r.host.Applies
	accept := func(confirm string, writing bool) error {
		_, err := r.handler.Deploys.Accept(context.Background(), "web", "api", []string{"web"}, confirm, writing, false)
		return err
	}
	if err := accept("web", false); !errors.Is(err, deploys.ErrMayBeWriting) || r.host.Applies != applies {
		t.Fatalf("without the warning: %v", err)
	}
	if err := accept("", true); !errors.Is(err, hostdeploy.ErrConfirmStack) || r.host.Applies != applies {
		t.Fatalf("without the name: %v", err)
	}
	if note := r.handler.DataUnknownNote("web"); !strings.Contains(note, savedID) || !strings.Contains(note, safetyID) || !strings.Contains(note, "may still be writing") {
		t.Fatalf("note: %s", note)
	}
	if err := accept("web", true); err != nil || r.host.Applies != applies+1 {
		t.Fatalf("accept: %v", err)
	}
}

// A save that did not succeed is said to be stopped, or the service to run,
// only when Dill says so.
func TestSaveNotesTakeDillsWord(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		stopped, restarted bool
		want, not          string
	}{
		"nothing reported": {false, false, "may still be running", "is running again"},
		"stopped":          {true, false, "cannot tell whether web is running again", "may still be running"},
		"restarted":        {true, true, "web is running again", "may still be running"},
	} {
		result, err := protojson.Marshal(&agentapi.DeployResult{Outcome: "failed", Resources: []*agentapi.ResourceResult{
			{Resource: &agentapi.DeployResource{Kind: "snapshot", Name: "s", Service: "web"}, Verb: "save", State: "failed", Stopped: c.stopped, Restarted: c.restarted}}})
		if err != nil {
			t.Fatal(err)
		}
		rec := &hostdeploy.Record{Outcome: "failed", Result: result}
		if c.restarted {
			rec.AfterSave = map[string]string{"web": hostdeploy.ServiceRunning}
		}
		notes, mayRun := saveNotes(rec)
		got := strings.Join(notes, " ")
		if !strings.Contains(got, c.want) || strings.Contains(got, c.not) || mayRun == c.stopped {
			t.Errorf("%s: %v %s", name, mayRun, got)
		}
		// Skipping the save is pointed to only once its command has stopped.
		if strings.Contains(got, "Update web without saving it") != c.stopped {
			t.Errorf("%s: skip choice: %s", name, got)
		}
	}
}
