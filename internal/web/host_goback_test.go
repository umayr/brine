package web

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// goBackRig is a stack deployed twice, first with the image "sha256:old", by a
// host that keeps the uploads and runs recorded images.
func goBackRig(t *testing.T, target string) (r *deployRig, first, second *hostdeploy.Record) {
	t.Helper()
	r = rollbackRig(t, target)
	r.host.pinned = true
	r.host.images = []*agentapi.PlannedImage{planImage(webImage, "web")}
	ran := func(image string) *hostdeploy.Record {
		r.host.resources = []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app", Service: "web"}, Verb: "create", State: "done", ImageId: image}}
		return r.apply(t, r.plan(nil))
	}
	first, second = ran("sha256:old"), ran("sha256:new")
	r.host.snapshots = []*agentapi.Snapshot{{SnapshotId: first.SnapshotID, Stack: "web", Digest: first.ArchiveDigest}}
	return r, first, second
}

func (r *deployRig) historyPage() string {
	return r.do("GET", "/web/stacks/web/host/history", r.session, nil).Body.String()
}

func goBackForm(rec *hostdeploy.Record) url.Values {
	return url.Values{"action": {"up"}, "goback": {rec.RequestID}}
}

// Going back is a reviewed up of the earlier deploy's files and image IDs,
// which uploads nothing, leaves the source alone and is shown as that version.
func TestGoBackToAnEarlierVersion(t *testing.T) {
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r, first, second := goBackRig(t, target)
			history := r.historyPage()
			if !strings.Contains(history, `"goback":"`+first.RequestID+`"`) || strings.Contains(history, `"goback":"`+second.RequestID+`"`) {
				t.Fatalf("history: %s", history)
			}

			uploads := r.host.uploads
			review := r.plan(goBackForm(first))
			for _, want := range []string{"data-host-go-back", "not data", "data-host-apply-button", "Go back on"} {
				if !strings.Contains(review, want) {
					t.Fatalf("review lacks %q: %s", want, review)
				}
			}
			req := r.lastPlanned()
			if r.host.uploads != uploads || req.GetImages()["web"] != "sha256:old" || req.GetPull() != agentapi.PullPolicy_PULL_POLICY_UNSPECIFIED || !req.GetRollback() || req.GetRecipe().GetSnapshotId() != first.SnapshotID {
				t.Fatalf("request: %v, %d uploads", req, r.host.uploads-uploads)
			}

			r.host.resources[0].ImageId = "sha256:old"
			rec := r.apply(t, review)
			if rec.GoBack != first.RequestID || r.host.applied.GetRequest().GetImages()["web"] != "sha256:old" || r.host.uploads != uploads || recordAction(rec) != "deploy of "+earlierWhat(rec) {
				t.Fatalf("record: %+v", rec)
			}
			if page := r.do("GET", "/stacks/web", r.session, nil).Body.String(); !strings.Contains(page, "stack-earlier-version") {
				t.Fatalf("page: %s", page)
			}
			// The newer version can be gone back to in turn.
			if history := r.historyPage(); !strings.Contains(history, `"goback":"`+second.RequestID+`"`) {
				t.Fatalf("history: %s", history)
			}
		})
	}
}

func TestPauseAutoDeploy(t *testing.T) {
	r := rollbackRig(t, "paired")
	repo, err := r.store.RepoDir("tracked")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "compose.pkl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.CreateFromGit("tracked", &store.GitSource{URL: "https://example.invalid/tracked.git", Branch: "main", AutoDeploy: true}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	if said := r.handler.pauseAutoDeploy("tracked"); !strings.Contains(said, "is paused") {
		t.Fatal(said)
	}
	if stack, err := r.store.Get("tracked"); err != nil || stack.Git.AutoDeploy {
		t.Fatalf("%+v %v", stack, err)
	}
	if said := r.handler.pauseAutoDeploy("web"); !strings.Contains(said, "could NOT be paused") {
		t.Fatal(said)
	}
}

// Nothing is offered or sent without the files, the image IDs, the agent's
// support, the same engine or a CSRF token.
func TestGoBackRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		break_ func(*deployRig, *hostdeploy.Record)
		want   string
	}{
		"files gone": {func(r *deployRig, _ *hostdeploy.Record) { r.host.snapshots = nil }, "no longer has the files"},
		"old agent":  {func(r *deployRig, _ *hostdeploy.Record) { r.host.pinned = false }, "cannot run recorded images"},
		"no image": {func(r *deployRig, first *hostdeploy.Record) {
			first.Result = []byte(`{"outcome":"succeeded"}`)
			if err := r.svc.Store.Save(first); err != nil {
				t.Fatal(err)
			}
		}, "was not recorded"},
	} {
		t.Run(name, func(t *testing.T) {
			r, first, _ := goBackRig(t, "paired")
			tc.break_(r, first)
			history := r.historyPage()
			if strings.Contains(history, `"goback":"`+first.RequestID+`"`) || !strings.Contains(history, tc.want) {
				t.Fatalf("history: %s", history)
			}
			plans := len(r.host.planReqs)
			if out := r.plan(goBackForm(first)); len(r.host.planReqs) != plans || !strings.Contains(out, tc.want) || strings.Contains(out, "data-host-apply-button") {
				t.Fatalf("review: %s", out)
			}
		})
	}

	r, first, _ := goBackRig(t, "local")
	plans, applies := len(r.host.planReqs), r.host.applies
	if w := r.do("POST", "/web/stacks/web/host/plan", map[string]string{"Cookie": r.session["Cookie"]}, goBackForm(first)); w.Code != 403 || len(r.host.planReqs) != plans {
		t.Fatalf("without a CSRF token: %d", w.Code)
	}
	// An agent replaced by an older one after the review is not sent the request.
	review := r.plan(goBackForm(first))
	r.host.pinned = false
	w := r.post("/web/stacks/web/host/apply", url.Values{"request": {requestID(t, review)}})
	if w.Code != 409 || r.host.applies != applies || !strings.Contains(w.Body.String(), "cannot run recorded images") {
		t.Fatalf("apply: %d %s", w.Code, w.Body.String())
	}
}
