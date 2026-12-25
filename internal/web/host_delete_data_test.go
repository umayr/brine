package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/testutil"
)

// teardownRig is a stack on the target whose host lists teardown, and plans the
// removal of one volume and the keeping of another when asked to delete data.
func teardownRig(t *testing.T, target string) *deployRig {
	t.Helper()
	r := rollbackRig(t, target)
	r.host.Actions, r.host.Deletes = []string{"up", "teardown"}, true
	r.host.Answer = func(req *agentapi.DeployRequest) []*agentapi.PlannedChange {
		volume := func(verb, name, detail string) *agentapi.PlannedChange {
			return &agentapi.PlannedChange{Verb: verb, Detail: detail, Resource: &agentapi.DeployResource{Kind: "volume", Name: name}}
		}
		if !req.GetDeleteVolumes() {
			return []*agentapi.PlannedChange{volume("keep", "web_data", ""), volume("keep", "web_shared", "")}
		}
		return []*agentapi.PlannedChange{volume("remove", "web_data", ""), volume("keep", "web_shared", "in use by other")}
	}
	return r
}

func TestTeardownDeletesDataOnlyWhenTheReviewAsks(t *testing.T) {
	for _, target := range []string{"local", "paired"} {
		t.Run(target, func(t *testing.T) {
			r := teardownRig(t, target)
			store := audit.Open(t.TempDir(), audit.MinMaxBytes)
			plain := r.plan(url.Values{"action": {"teardown"}})
			hasAll(t, "review", plain, "data-host-delete-data", "Also delete this stack's data", `data-volumes="delete"`, "all volumes")
			hasNone(t, "review", plain, " checked", "data-host-delete-warning", "cannot be undone")
			if r.lastPlanned().GetDeleteVolumes() {
				t.Fatal("data deletion was on by default")
			}
			review := r.plan(url.Values{"action": {"teardown"}, "volumes": {"delete"}})
			hasAll(t, "review", review, "data-host-delete-warning", "web_data", "This cannot be undone", "Kept: in use by other.", `name="confirm"`, "Teardown and delete data on")
			if !r.lastPlanned().GetDeleteVolumes() {
				t.Fatal("the review did not ask the host to delete data")
			}
			id := requestID(t, review)
			audited := audit.Middleware(store, r.router.(chi.Routes))(r.router)
			apply := func(confirm string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPost, "/web/stacks/web/host/apply", strings.NewReader(url.Values{"request": {id}, "confirm": {confirm}}.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				for k, v := range r.session {
					req.Header.Set(k, v)
				}
				w := httptest.NewRecorder()
				audited.ServeHTTP(w, req)
				return w
			}
			for _, typed := range []string{"", "Web", "other"} {
				if w := apply(typed); w.Code != 409 || r.host.Applies != 0 {
					t.Fatalf("typed %q: %d applies=%d", typed, w.Code, r.host.Applies)
				}
			}
			if w := apply("web"); w.Code != 200 || r.host.Applies != 1 || !r.host.Applied.GetRequest().GetDeleteVolumes() {
				t.Fatalf("apply: %d %s applies=%d", w.Code, w.Body.String(), r.host.Applies)
			}
			entries, err := store.Read("", 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(entries.Entries, func(e audit.Entry) bool {
				return slices.Equal(e.Volumes, []string{"web_data"}) && slices.Contains(e.Options, "delete data")
			}) {
				t.Fatalf("audit: %+v", entries.Entries)
			}
		})
	}
}

func TestTeardownDataDeletionIsRefused(t *testing.T) {
	r := teardownRig(t, "paired")
	// Only a teardown takes it.
	r.host.Actions = []string{"up", "down", "teardown"}
	for _, action := range []string{"up", "down"} {
		plans := len(r.host.PlanReqs)
		out := r.plan(url.Values{"action": {action}, "volumes": {"delete"}})
		if strings.Contains(out, "data-host-apply-button") || len(r.host.PlanReqs) != plans {
			t.Errorf("%s planned with data deletion: %s", action, out)
		}
	}
	// An agent that cannot is neither offered it nor sent it.
	r.host.Deletes = false
	out := r.plan(url.Values{"action": {"teardown"}})
	hasAll(t, "old agent", out, "data-host-no-delete-data")
	hasNone(t, "old agent", out, "data-volumes")
	plans := len(r.host.PlanReqs)
	out = r.plan(url.Values{"action": {"teardown"}, "volumes": {"delete"}})
	if hasAll(t, "old agent", out, "cannot delete a stack&#39;s data"); len(r.host.PlanReqs) != plans {
		t.Error("an old agent was asked to delete data")
	}
	// Nor one that was replaced by an older one after the review.
	r.host.Deletes = true
	review := r.plan(url.Values{"action": {"teardown"}, "volumes": {"delete"}})
	r.host.Deletes = false
	if w := r.post("/web/stacks/web/host/apply", url.Values{"request": {requestID(t, review)}, "confirm": {"web"}}); w.Code == 200 || r.host.Applies != 0 {
		t.Fatalf("apply on an old agent: %d applies=%d", w.Code, r.host.Applies)
	}
	// Nothing automatic can ask, even naming the stack.
	r.host.Deletes = true
	plans = len(r.host.PlanReqs)
	_, err := r.svc.Automate(t.Context(), hostdeploy.PlanInput{Stack: "web", Host: "h1", Action: hostdeploy.ActionTeardown, DeleteData: true, SendOptions: hostdeploy.SendOptions{Confirm: "web"}}, nil)
	if !errors.Is(err, hostdeploy.ErrDeleteDataRequest) || len(r.host.PlanReqs) != plans || r.host.Applies != 0 {
		t.Fatalf("automate: %v", err)
	}
}

func TestDeletingAProtectedStackIsRefusedBeforeTheDialog(t *testing.T) {
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	testutil.OK(t, r.store.SetApproval("web", true, "local"))
	w := r.do("GET", "/web/stacks/web/volumes", r.session, nil)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "needs a second person") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestDeletingAStackSaysWhichVolumesStay(t *testing.T) {
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	note := func() string {
		t.Helper()
		w := r.do("GET", "/web/stacks/web/volumes", r.session, nil)
		if w.Code != 200 {
			t.Fatalf("note: %d %s", w.Code, w.Body.String())
		}
		// The first line is about volumes; the rest of what stays follows.
		first, _, _ := strings.Cut(w.Body.String(), "\n")
		return first
	}
	if got := note(); got != "No volumes of this stack are on edge." {
		t.Errorf("none: %q", got)
	}
	r.host.Existing = []*agentapi.Container{{Name: "web-app", Stack: "web"}}
	r.host.Volumes = []*agentapi.Volume{{Name: "web_data", Stack: "web"}, {Name: "web_old", Containers: []string{"web-app"}}, {Name: "other_data", Stack: "other"}}
	if got := note(); got != "These volumes stay on edge: web_data, web_old." {
		t.Errorf("some: %q", got)
	}
	r.host.VolumesErr = errors.New("no answer")
	if got := note(); got != "Which volumes stay on edge is unknown." {
		t.Errorf("unreadable: %q", got)
	}
	if w := r.do("GET", "/web/stacks/web/volumes", hostsBearer(), nil); w.Code != 200 && w.Code != 403 {
		t.Errorf("token: %d", w.Code)
	}
}

// The review says what it cannot know, puts a warning beside the volume it is
// about, promises nothing it then does not keep, and words an older agent's
// teardown as that agent does it.
func TestTeardownReviewWarnings(t *testing.T) {
	r := teardownRig(t, "paired")
	answer := r.host.Answer
	r.host.Answer = func(req *agentapi.DeployRequest) []*agentapi.PlannedChange {
		changes := answer(req)
		if req.GetDeleteVolumes() {
			changes[0].Detail = "may hold this stack's stored snapshots"
		}
		return changes
	}
	review := r.plan(url.Values{"action": {"teardown"}, "volumes": {"delete"}})
	hasAll(t, "review", review, "A stack that is down but shares one of these volumes is not detected.",
		`data-host-change-note>may hold this stack&#39;s stored snapshots<`, "Not deployed by Brine", "Teardown acts on what is listed below.", "images and networks of web")
	hasNone(t, "review", review, "Nothing else changes.")
	r.host.Deletes = false
	review = r.plan(url.Values{"action": {"teardown"}})
	hasAll(t, "old agent", review, "Removes the containers and images of web", "Keeps networks, files")
	hasNone(t, "old agent", review, "images and networks")
}
