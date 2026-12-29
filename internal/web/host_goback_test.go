package web

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/findings"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// goBackRig is a stack deployed twice, first with the image "sha256:old", by a
// host that keeps the uploads and runs recorded images.
func goBackRig(t *testing.T, target string) (r *deployRig, first, second *hostdeploy.Record) {
	t.Helper()
	r = rollbackRig(t, target)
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
	return r.do("GET", "/web/stacks/local/web/host/history", r.session, nil).Body.String()
}

func goBackForm(rec *hostdeploy.Record) url.Values {
	return url.Values{"action": {"up"}, "goback": {rec.RequestID}}
}

// Going back is a reviewed up of the earlier deploy's files and image IDs,
// which uploads nothing, leaves the source alone and is shown as that version.
func TestGoBackToAnEarlierVersion(t *testing.T) {
	t.Parallel()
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
			if rec.GoBack != first.RequestID || r.host.Applied.GetRequest().GetImages()["web"] != "sha256:old" || r.host.Uploads != uploads || findings.RecordAction(rec) != "deploy of "+findings.EarlierWhat(rec) {
				t.Fatalf("record: %+v", rec)
			}
			if page := r.do("GET", "/stacks/local/web", r.session, nil).Body.String(); !strings.Contains(page, "stack-earlier-version") {
				t.Fatalf("page: %s", page)
			}
			// The newer version can be gone back to in turn.
			if history := r.historyPage(); !strings.Contains(history, `"goback":"`+second.RequestID+`"`) {
				t.Fatalf("history: %s", history)
			}
		})
	}
}

// After going back from changed files, the stack's line says that they are newer
// and offers to restore the ones that run. Only a later save is not deployed.
func TestGoBackSaysTheFilesAreNewer(t *testing.T) {
	t.Parallel()
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r := rollbackRig(t, target)
			r.host.Images = []*agentapi.PlannedImage{hosttest.PlannedImage(webImage, "web")}
			ran := func(image string) *hostdeploy.Record {
				r.host.Resources = []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app", Service: "web"}, Verb: "create", State: "done", ImageId: image}}
				return r.apply(t, r.plan(nil))
			}
			write := func(line string) {
				testutil.OK(t, r.store.WriteFile("web", "compose.pkl", "amends \"x\"\n// "+line+"\n"))
			}
			page := func() string { return r.do("GET", "/stacks/local/web", r.session, nil).Body.String() }
			write("one")
			first := ran("sha256:old")
			write("two")
			ran("sha256:new")
			r.host.Snapshots = []*agentapi.Snapshot{{SnapshotId: first.SnapshotID, Stack: "web", Digest: first.ArchiveDigest}}
			r.host.Resources[0].ImageId = "sha256:old"
			r.apply(t, r.plan(goBackForm(first)))

			st, err := r.store.Get("web")
			testutil.OK(t, err)
			if out := page(); !strings.Contains(out, "the files are newer") || !strings.Contains(out, `href="/stacks/`+r.handler.at(st)+`/restore?version=`) || strings.Contains(out, "Changes not deployed") {
				t.Fatalf("page: %s", out)
			}
			write("three")
			if out := page(); !strings.Contains(out, "the files are newer") || !strings.Contains(out, "Changes not deployed") {
				t.Fatalf("page after a save: %s", out)
			}
		})
	}
}

// A go back whose saved data cannot be read says so, and one that was read and
// has nothing to offer does not.
func TestGoBackSaysSavedDataCouldNotBeRead(t *testing.T) {
	t.Parallel()
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r, first, _ := goBackRig(t, target)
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

// Nothing is offered or sent without the files, the image IDs, the same engine
// or a CSRF token.
func TestGoBackRefusals(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		break_ func(*deployRig, *hostdeploy.Record)
		want   string
	}{
		"files gone": {func(r *deployRig, _ *hostdeploy.Record) { r.host.Snapshots = nil }, "no longer has the files"},
		"no image": {func(r *deployRig, first *hostdeploy.Record) {
			first.Result = []byte(`{"outcome":"succeeded"}`)
			testutil.OK(t, r.svc.Store.Save(first))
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
	plans := len(r.host.PlanReqs)
	if w := r.do("POST", "/web/stacks/local/web/host/plan", map[string]string{"Cookie": r.session["Cookie"]}, goBackForm(first)); w.Code != 403 || len(r.host.PlanReqs) != plans {
		t.Fatalf("without a CSRF token: %d", w.Code)
	}
}

// A deploy of a deleted stack of the same name is neither offered nor planned.
func TestGoBackNeverCrossesADeletedStack(t *testing.T) {
	t.Parallel()
	r, first, _ := goBackRig(t, "paired")
	r.svc.Known = func(name store.StackID) (*store.Stack, error) {
		stack, err := r.store.Get(name)
		if err != nil {
			return nil, err
		}
		return stack, nil
	}
	testutil.OK(t, r.store.Delete("web"))
	testutil.Create(t, r.store, "web", "amends \"x\"\n")
	testutil.OK(t, r.store.SetHost("web", "h1"))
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
	t.Parallel()
	for want, change := range map[string]func(*hostdeploy.Record){
		"another host":   func(r *hostdeploy.Record) { r.Host = "h2" },
		"engine changed": func(r *hostdeploy.Record) { r.EngineID = "docker:two" },
	} {
		r, first, _ := goBackRig(t, "paired")
		change(first)
		testutil.OK(t, r.svc.Store.Save(first))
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
			r.host.Images = []*agentapi.PlannedImage{hosttest.PlannedImage(webImage, "web")}
			r.host.Resources = []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "g-web", Service: "web"}, Verb: "create", State: "done", ImageId: "sha256:old"}}
			apply := func(body string, form url.Values) {
				t.Helper()
				form.Set("request", requestID(t, body))
				form.Set("take_over", "on")
				if w := r.post("/web/stacks/local/g/host/apply", form); w.Code != 200 {
					t.Fatalf("apply: %d %s", w.Code, w.Body.String())
				}
			}
			apply(r.post("/web/stacks/local/g/host/plan", nil).Body.String(), url.Values{})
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
				review := r.post("/web/stacks/local/g/host/plan", goBackForm(first)).Body.String()
				if !strings.Contains(review, `name="pause_auto_deploy"`) || !on() {
					t.Fatalf("review: %s", review)
				}
				apply(review, url.Values{"pause_auto_deploy": {"on"}})
			} else {
				out, err := r.handler.Deploys.GoBack(context.Background(), "g", "api: admin", first.RequestID, true)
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
	w := r.post("/web/stacks/local/web/host/apply", url.Values{"request": {requestID(t, review)}, "pause_auto_deploy": {"on"}})
	if w.Code != 409 || r.host.Applies != applies || !strings.Contains(w.Body.String(), "could not be paused") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

// Changed variables are named as the Variables pages name them, without values.
func TestGoBackNamesChangedVariables(t *testing.T) {
	t.Parallel()
	r, first, _ := goBackRig(t, "paired")
	vars, err := configvars.New(t.TempDir(), r.store)
	if err != nil {
		t.Fatal(err)
	}
	d := dill.New()
	d.Variables = vars
	r.handler.Agent = hosttest.Local(t, agent.NewLocalAgent(r.local, d), r.handler.Stacks, t.TempDir())
	r.remake(t)
	testutil.OK(t, vars.SetContext(context.Background(), "web", "ADDED", "synthetic-value", false, nil))
	review := r.plan(goBackForm(first))
	if !strings.Contains(review, "data-host-changed-variables>ADDED</span>") || strings.Contains(review, "synthetic-value") {
		t.Fatalf("review: %s", review)
	}
}

// Images run by ID are told by the tag they were deployed as: in the review
// beside the ID, and on the containers. History is a line for each record,
// which counts the kept images.
func TestGoBackNamesImagesAndHistoryIsShort(t *testing.T) {
	t.Parallel()
	r, first, _ := goBackRig(t, "paired")
	named := r.handler.namedImages(first.Host, []engine.ContainerInfo{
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
	for _, want := range []string{`data-host-kept-images>1, on purpose`} {
		if !strings.Contains(history, want) {
			t.Fatalf("history lacks %q: %s", want, history)
		}
	}
	if strings.Contains(history, "kept-web") {
		t.Fatalf("a kept image is listed: %s", history)
	}
}
