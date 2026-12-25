package web

import (
	"context"
	"errors"
	"github.com/umayr/brine/internal/deploys"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
)

// goBackRig is a stack deployed twice, first with the image "sha256:old", by a
// host that keeps the uploads and runs recorded images.
func goBackRig(t *testing.T, target string) (r *deployRig, first, second *hostdeploy.Record) {
	t.Helper()
	r = rollbackRig(t, target)
	r.host.Pinned = true
	r.host.Images = []*agentapi.PlannedImage{hosttest.PlannedImage(webImage, "web")}
	ran := func(image string) *hostdeploy.Record {
		r.host.Resources = []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app", Service: "web"}, Verb: "create", State: "done", ImageId: image}}
		return r.apply(t, r.plan(nil))
	}
	first, second = ran("sha256:old"), ran("sha256:new")
	r.host.Snapshots = []*agentapi.Snapshot{{SnapshotId: first.SnapshotID, Stack: "web", Digest: first.ArchiveDigest}}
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

			uploads := r.host.Uploads
			review := r.plan(goBackForm(first))
			for _, want := range []string{"data-host-go-back", "not data", "data-host-apply-button", "Go back on"} {
				if !strings.Contains(review, want) {
					t.Fatalf("review lacks %q: %s", want, review)
				}
			}
			// A version no revision names is told by when it was deployed, as other
			// times are: relative, with the exact one behind it.
			if first.Revision == "" && !strings.Contains(review, `Going back to the version deployed <span class="relative-time"><time data-relative`) {
				t.Fatalf("review gives the raw time: %s", review)
			}
			req := r.lastPlanned()
			if r.host.Uploads != uploads || req.GetImages()["web"] != "sha256:old" || req.GetPull() != agentapi.PullPolicy_PULL_POLICY_UNSPECIFIED || !req.GetRollback() || req.GetRecipe().GetSnapshotId() != first.SnapshotID {
				t.Fatalf("request: %v, %d uploads", req, r.host.Uploads-uploads)
			}

			r.host.Resources[0].ImageId = "sha256:old"
			rec := r.apply(t, review)
			if rec.GoBack != first.RequestID || r.host.Applied.GetRequest().GetImages()["web"] != "sha256:old" || r.host.Uploads != uploads || recordAction(rec) != "deploy of "+earlierWhat(rec) {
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

// A go back whose saved data cannot be read says so, and one that was read and
// has nothing to offer does not.
func TestGoBackSaysSavedDataCouldNotBeRead(t *testing.T) {
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r, first, _ := goBackRig(t, target)
			r.host.Saves, r.host.Restoring = true, true
			if review := r.plan(goBackForm(first)); strings.Contains(review, "data-host-offers-unread") {
				t.Fatalf("review: %s", review)
			}
			r.host.SavedErr = context.DeadlineExceeded
			review := r.plan(goBackForm(first))
			if !strings.Contains(review, "data-host-offers-unread") || !strings.Contains(review, "data-host-apply-button") {
				t.Fatalf("review: %s", review)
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
	if err := r.handler.deploys.PauseAutoDeploy("tracked"); err != nil {
		t.Fatal(err)
	}
	if stack, err := r.store.Get("tracked"); err != nil || stack.Git.AutoDeploy {
		t.Fatalf("%+v %v", stack, err)
	}
	if err := r.handler.deploys.PauseAutoDeploy("web"); !errors.Is(err, deploys.ErrPauseAutoDeploy) {
		t.Fatal(err)
	}
}

// Nothing is offered or sent without the files, the image IDs, the agent's
// support, the same engine or a CSRF token.
func TestGoBackRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		break_ func(*deployRig, *hostdeploy.Record)
		want   string
	}{
		"files gone": {func(r *deployRig, _ *hostdeploy.Record) { r.host.Snapshots = nil }, "no longer has the files"},
		"old agent":  {func(r *deployRig, _ *hostdeploy.Record) { r.host.Pinned = false }, "cannot run recorded images"},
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
			plans := len(r.host.PlanReqs)
			if out := r.plan(goBackForm(first)); len(r.host.PlanReqs) != plans || !strings.Contains(out, tc.want) || strings.Contains(out, "data-host-apply-button") {
				t.Fatalf("review: %s", out)
			}
		})
	}

	r, first, _ := goBackRig(t, "local")
	plans, applies := len(r.host.PlanReqs), r.host.Applies
	if w := r.do("POST", "/web/stacks/web/host/plan", map[string]string{"Cookie": r.session["Cookie"]}, goBackForm(first)); w.Code != 403 || len(r.host.PlanReqs) != plans {
		t.Fatalf("without a CSRF token: %d", w.Code)
	}
	// An agent replaced by an older one after the review is not sent the request.
	review := r.plan(goBackForm(first))
	r.host.Pinned = false
	w := r.post("/web/stacks/web/host/apply", url.Values{"request": {requestID(t, review)}})
	if w.Code != 409 || r.host.Applies != applies || !strings.Contains(w.Body.String(), "cannot run recorded images") {
		t.Fatalf("apply: %d %s", w.Code, w.Body.String())
	}
}

// A deploy of a deleted stack of the same name is neither offered nor planned.
func TestGoBackNeverCrossesADeletedStack(t *testing.T) {
	r, first, _ := goBackRig(t, "paired")
	r.svc.Known = func(name string) (time.Time, error) {
		stack, err := r.store.Get(name)
		if err != nil {
			return time.Time{}, err
		}
		return stack.CreatedAt, nil
	}
	if err := r.store.Delete("web"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.Create("web", "amends \"x\"\n"); err != nil {
		t.Fatal(err)
	}
	if err := r.store.SetHost("web", "h1"); err != nil {
		t.Fatal(err)
	}
	if history := r.historyPage(); strings.Contains(history, `"goback"`) {
		t.Fatalf("history: %s", history)
	}
	plans := len(r.host.PlanReqs)
	if out := r.plan(goBackForm(first)); len(r.host.PlanReqs) != plans || !strings.Contains(out, "deleted stack") || strings.Contains(out, "data-host-apply-button") {
		t.Fatalf("review: %s", out)
	}
}

// Nothing of another host or engine is gone back to.
func TestGoBackStaysOnItsHostAndEngine(t *testing.T) {
	for want, change := range map[string]func(*hostdeploy.Record){
		"another host":   func(r *hostdeploy.Record) { r.Host = "h2" },
		"engine changed": func(r *hostdeploy.Record) { r.EngineID = "docker:two" },
	} {
		r, first, _ := goBackRig(t, "paired")
		change(first)
		if err := r.svc.Store.Save(first); err != nil {
			t.Fatal(err)
		}
		if history := r.historyPage(); strings.Contains(history, `"goback":"`+first.RequestID+`"`) {
			t.Fatalf("%s: offered: %s", want, history)
		}
		plans := len(r.host.PlanReqs)
		if out := r.plan(goBackForm(first)); len(r.host.PlanReqs) != plans || !strings.Contains(out, want) {
			t.Fatalf("%s: %s", want, out)
		}
	}
}

// Auto-deploy is saved as off before the host is asked to apply, by the page
// and by the API; if it cannot be, nothing is sent.
func TestGoBackPausesAutoDeployBeforeSending(t *testing.T) {
	for _, by := range []string{"page", "api"} {
		t.Run(by, func(t *testing.T) {
			r, _ := newLocalDeployRig(t)
			gitAutoDeployStack(t, r)
			r.host.Actions, r.host.Pinned = []string{"up", "recover"}, true
			r.host.Images = []*agentapi.PlannedImage{hosttest.PlannedImage(webImage, "web")}
			r.host.Resources = []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "g-web", Service: "web"}, Verb: "create", State: "done", ImageId: "sha256:old"}}
			apply := func(body string, form url.Values) {
				t.Helper()
				form.Set("request", requestID(t, body))
				form.Set("take_over", "on")
				if w := r.post("/web/stacks/g/host/apply", form); w.Code != 200 {
					t.Fatalf("apply: %d %s", w.Code, w.Body.String())
				}
			}
			apply(r.post("/web/stacks/g/host/plan", nil).Body.String(), url.Values{})
			records, err := r.svc.Store.List("g")
			if err != nil || len(records) != 1 {
				t.Fatalf("%v %v", records, err)
			}
			first := records[0]
			r.host.Snapshots = []*agentapi.Snapshot{{SnapshotId: first.SnapshotID, Stack: "g", Digest: first.ArchiveDigest}}

			on := func() bool {
				stack, err := r.store.Get("g")
				if err != nil {
					t.Fatal(err)
				}
				return stack.Git.AutoDeploy
			}
			sentWhileOn := false
			r.host.OnApply = func() { sentWhileOn = on() }
			applies := r.host.Applies
			if by == "page" {
				review := r.post("/web/stacks/g/host/plan", goBackForm(first)).Body.String()
				if !strings.Contains(review, `name="pause_auto_deploy"`) || !on() {
					t.Fatalf("review: %s", review)
				}
				apply(review, url.Values{"pause_auto_deploy": {"on"}})
			} else {
				out, err := r.handler.deploys.GoBack(context.Background(), "g", "api: admin", first.RequestID, true)
				if err != nil || !out.Paused || !out.Sent || !out.Known || len(out.Changed) != 0 {
					t.Fatalf("%+v %v", out, err)
				}
			}
			if r.host.Applies != applies+1 || sentWhileOn || on() {
				t.Fatalf("applies %d, sent while on %v, on %v", r.host.Applies-applies, sentWhileOn, on())
			}
		})
	}

	// "web" is not a Git stack, so there is nothing to pause: refused, unsent.
	r, first, _ := goBackRig(t, "paired")
	applies := r.host.Applies
	review := r.plan(goBackForm(first))
	w := r.post("/web/stacks/web/host/apply", url.Values{"request": {requestID(t, review)}, "pause_auto_deploy": {"on"}})
	if w.Code != 409 || r.host.Applies != applies || !strings.Contains(w.Body.String(), "could not be paused") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

// An auto-deploy that was being planned when a go back paused it sends nothing.
func TestAutoDeployPausedWhilePlanningSendsNothing(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	gitAutoDeployStack(t, r)
	r.host.OnPlan = func() {
		if err := r.handler.deploys.PauseAutoDeploy("g"); err != nil {
			t.Error(err)
		}
	}
	if _, err := r.handler.deploys.AutoDeployGit(context.Background(), "g"); !errors.Is(err, deploys.ErrAutoDeployOff) || r.host.Applies != 0 {
		t.Fatalf("%v, %d applies", err, r.host.Applies)
	}
}

// Changed variables are named as the Variables pages name them, without values.
func TestGoBackNamesChangedVariables(t *testing.T) {
	r, first, _ := goBackRig(t, "paired")
	vars, err := configvars.New(t.TempDir(), r.store)
	if err != nil {
		t.Fatal(err)
	}
	d := dill.New()
	d.Variables = vars
	r.handler.agent = agent.NewLocalAgent(r.local, d)
	r.remake(t)
	if err := vars.SetContext(context.Background(), "web", "ADDED", "synthetic-value", false, nil); err != nil {
		t.Fatal(err)
	}
	review := r.plan(goBackForm(first))
	if !strings.Contains(review, "data-host-changed-variables>ADDED</span>") || strings.Contains(review, "synthetic-value") {
		t.Fatalf("review: %s", review)
	}
}

// Images run by ID are told by the tag they were deployed as: in the review
// beside the ID, and on the containers. History is a line for each record,
// which counts the kept images.
func TestGoBackNamesImagesAndHistoryIsShort(t *testing.T) {
	r, first, _ := goBackRig(t, "paired")
	named := r.handler.namedImages([]engine.ContainerInfo{
		{Stack: "web", Image: "sha256:old", Labels: map[string]string{"dill.service": "web"}},
		{Stack: "web", Image: "sha256:unrecorded", Labels: map[string]string{"dill.service": "web"}},
	})
	if named[0].Image != webImage || named[1].Image != "sha256:unrecorded" {
		t.Fatalf("containers: %+v", named)
	}
	r.host.Answer = func(*agentapi.DeployRequest) []*agentapi.PlannedChange {
		return []*agentapi.PlannedChange{{Verb: "recreate", Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app", Service: "web"},
			Fields: []*agentapi.PlannedField{{Name: "image_id", Before: "new", After: "old"}}}}
	}
	review := r.plan(goBackForm(first))
	for _, want := range []string{webImage + " · old", webImage + " · new"} {
		if !strings.Contains(review, want) {
			t.Fatalf("review lacks %q: %s", want, review)
		}
	}
	r.host.Resources = append(r.host.Resources, &agentapi.ResourceResult{Resource: &agentapi.DeployResource{Kind: "image", Name: "kept-web"}, Verb: "keep", State: "kept"})
	r.apply(t, review)
	history := r.historyPage()
	for _, want := range []string{"data-details-toggle", "1 image kept"} {
		if !strings.Contains(history, want) {
			t.Fatalf("history lacks %q: %s", want, history)
		}
	}
	if strings.Contains(history, "kept-web") {
		t.Fatalf("a kept image is listed: %s", history)
	}
}
