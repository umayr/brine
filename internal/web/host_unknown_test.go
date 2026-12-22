package web

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

const otherRequest = "99999999999999999999999999999999"

// foreignUnknown is a stack whose host says a restore that Brine has no record
// of left the named services unknown, as a deleted stack of this name does.
func foreignUnknown(t *testing.T, target string, services ...string) *deployRig {
	t.Helper()
	r := dataRig(t, target)
	for _, service := range services {
		r.host.dataUnknown = append(r.host.dataUnknown, &agentapi.UnknownData{Service: service, SnapshotId: savedID, RequestId: otherRequest})
	}
	r.host.saved[0].RequestId = otherRequest
	r.host.saved = append(r.host.saved, &agentapi.DataSnapshot{Id: safetyID, Service: "web", State: "saved", ImageId: "sha256:new", Kind: "safety", RequestId: otherRequest})
	return r
}

func (r *deployRig) page(path string) string { return r.do("GET", path, r.session, nil).Body.String() }

// The host names what is unknown though no record does, and the review, the
// stack page and Attention offer the ways on.
func TestUnknownDataBrineHasNoRestoreOf(t *testing.T) {
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r := foreignUnknown(t, target, "web")
			review := r.plan(nil)
			for name, page := range map[string]string{"review": review, "stack page": r.page("/stacks/web")} {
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
			applies := r.host.applies
			if w := r.post("/web/stacks/web/host/apply", url.Values{"request": {requestID(t, review)}, "confirm": {"web"}}); w.Code != 200 || r.host.applies != applies+1 {
				t.Fatalf("apply: %d %s", w.Code, w.Body.String())
			}
			if got := r.host.applied.GetRequest().GetAcceptData(); len(got) != 1 || got[0] != "web" {
				t.Fatalf("applied: %v", got)
			}
			if page := r.page("/stacks/web"); strings.Contains(page, "data-data-unknown") {
				t.Fatalf("after the accept: %s", page)
			}
		})
	}
}

// Restoring the snapshot the host names is restoring one Brine did not record,
// so it takes that confirmation.
func TestUnknownDataRetryTakesTheUnrecordedConfirmation(t *testing.T) {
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
	if _, err := r.handler.AutomateHostRestore(context.Background(), "web", "api", "web", savedID, "web", false, true); !errors.Is(err, hostdeploy.ErrUnrecordedSnapshot) {
		t.Fatal(err)
	}
}

// A start refused over unknown data shows the ways on where it was refused.
func TestRefusedStartShowsTheWaysOn(t *testing.T) {
	r := foreignUnknown(t, "paired", "web")
	r.host.refusal = &agentapi.Refusal{Reason: "data_unknown", DataUnknown: r.host.dataUnknown}
	out := r.plan(url.Values{"action": {"start"}})
	if !strings.Contains(out, `data-data-unknown="web"`) || !strings.Contains(out, "data-unknown-accept") {
		t.Fatalf("notice: %s", out)
	}
}

// A plan of the whole stack that names nothing clears what was noted.
func TestNotedUnknownDataIsForgottenOnceTheHostDropsIt(t *testing.T) {
	r := foreignUnknown(t, "paired", "web")
	r.plan(nil)
	r.host.dataUnknown = nil
	r.plan(nil)
	if page := r.page("/stacks/web"); strings.Contains(page, "data-data-unknown") {
		t.Fatalf("page: %s", page)
	}
}

// Over the API the data is accepted only with the warning acknowledged.
func TestAcceptUnknownDataOverTheAPI(t *testing.T) {
	r := foreignUnknown(t, "paired", "web")
	r.plan(nil)
	applies := r.host.applies
	accept := func(confirm string, writing bool) error {
		_, err := r.handler.AutomateHostAccept(context.Background(), "web", "api", []string{"web"}, confirm, writing)
		return err
	}
	if err := accept("web", false); !errors.Is(err, ErrMayBeWriting) || r.host.applies != applies {
		t.Fatalf("without the warning: %v", err)
	}
	if err := accept("", true); !errors.Is(err, hostdeploy.ErrConfirmStack) || r.host.applies != applies {
		t.Fatalf("without the name: %v", err)
	}
	if note := r.handler.DataUnknownNote("web"); !strings.Contains(note, savedID) || !strings.Contains(note, safetyID) || !strings.Contains(note, "may still be writing") {
		t.Fatalf("note: %s", note)
	}
	if err := accept("web", true); err != nil || r.host.applies != applies+1 {
		t.Fatalf("accept: %v", err)
	}
}
