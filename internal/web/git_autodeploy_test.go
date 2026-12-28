package web

import (
	"html"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

// The stack page and the stack list show the last auto-deploy pass: what it came
// to, the commit, the reason word and when; and nothing from before it ran.
func TestGitAutoDeployStatusShowsOnTheStackPages(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	gitAutoDeployStack(t, r)
	page := func() string { return r.do("GET", "/stacks/local/g", r.session, nil).Body.String() }
	list := func() string { return r.do("GET", "/web/stacks", r.session, nil).Body.String() }
	if body := page(); !strings.Contains(body, `id="git-auto-deploy-last"`) || !strings.Contains(body, "None since Brine started") {
		t.Fatalf("before a pass: %s", body)
	}
	at := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	r.handler.Deploys.NoteAutoDeploy("g", deploys.AutoDeployStatus{Commit: "abc1234", State: "refused", Reason: "plan_refused", At: at})
	body := page()
	for _, want := range []string{">Refused<", "abc1234", `data-git-auto-reason>plan_refused<`, `<time data-relative datetime="2026-12-19T10:00:00Z"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q: %s", want, body)
		}
	}
	if body = list(); !strings.Contains(body, ">auto-deploy refused<") {
		t.Fatalf("list: %s", body)
	}
	if !strings.Contains(body, `data-level="wrong"`) {
		t.Fatalf("refused level: %s", body)
	}
	r.handler.Deploys.NoteAutoDeploy("g", deploys.AutoDeployStatus{Commit: "abc1234", State: "failed", Reason: "engine_error", At: at})
	if body = list(); !strings.Contains(body, `data-level="wrong"`) || !strings.Contains(body, ">auto-deploy failed<") {
		t.Fatalf("failed: %s", body)
	}
	r.handler.Deploys.NoteAutoDeploy("g", deploys.AutoDeployStatus{Commit: "def5678", State: "succeeded", At: at})
	if body = list(); strings.Contains(body, "auto-deploy") || strings.Contains(body, `data-level="wrong"`) {
		t.Fatalf("succeeded: %s", body)
	}
	r.handler.Deploys.NoteAutoDeploy("g", deploys.AutoDeployStatus{Commit: "def5678", State: "superseded", Last: "abc1234", At: at})
	body = page()
	for _, want := range []string{">Waiting for a person<", "def5678", "abc1234 was deployed last"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q: %s", want, body)
		}
	}
	if strings.Contains(body, ">Succeeded<") {
		t.Fatalf("superseded: %s", body)
	}
	// With auto-deploy off, an earlier pass is not shown.
	st, _ := r.store.Get("g")
	src := *st.Git
	src.AutoDeploy = false
	testutil.OK(t, r.store.UpdateGitSource("g", &src))
	if body = page(); strings.Contains(body, "git-auto-deploy-last") || strings.Contains(body, "def5678") {
		t.Fatalf("off: %s", body)
	}
}

func gitAutoDeployStack(t *testing.T, r *deployRig) (push func(body string)) {
	t.Helper()
	return hosttest.GitStack(t, r.store)
}

// After a go back the switch says that turning auto-deploy on deploys the
// branch's commit, and it then does so once.
func TestGitAutoDeployTurnedOnAfterAGoBackDeploysTheNewestCommit(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	push := gitAutoDeployStack(t, r)
	r.host.Images = []*agentapi.PlannedImage{hosttest.PlannedImage(webImage, "web")}
	r.host.Resources = []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "g-web", Service: "web"}, Verb: "create", State: "done", ImageId: "sha256:old"}}
	form := url.Values{"take_over": {"on"}, "request": {requestID(t, r.post("/web/stacks/local/g/host/plan", nil).Body.String())}}
	if w := r.post("/web/stacks/local/g/host/apply", form); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	records, err := r.svc.Store.List("g")
	testutil.OK(t, err)
	first := records[0]
	r.host.Snapshots = []*agentapi.Snapshot{{SnapshotId: first.SnapshotID, Stack: "g", Digest: first.ArchiveDigest}}
	push("amends \"dill.pkl\"\n// two\n")
	auto := deploys.NewAutoDeployer(r.handler.Deploys, nil)
	two, err := auto.Now(t.Context(), "g")
	testutil.OK(t, err)
	const says = "Turning it on deploys the branch&#39;s newest commit"
	page := func() string {
		return html.UnescapeString(r.do("GET", "/stacks/local/g", r.session, nil).Body.String())
	}
	if strings.Contains(page(), html.UnescapeString(says)) {
		t.Fatal("the switch is on already")
	}

	back, err := r.handler.Deploys.GoBack(t.Context(), "g", "api: admin", first.RequestID, true)
	if err != nil || !back.Sent || !back.Paused {
		t.Fatalf("%+v %v", back, err)
	}
	if body := page(); !strings.Contains(body, html.UnescapeString(says)+". At the last pull that was <span class=\"ui-mono\">"+two.Commit+"<") {
		t.Fatalf("the switch: %s", body)
	}
	testutil.OK(t, r.store.SetApproval("g", true, "owner"))
	if !strings.Contains(page(), html.UnescapeString(says)+", once a second person approves.") {
		t.Fatal("the switch does not say that a second person approves")
	}
	testutil.OK(t, r.store.SetApproval("g", false, "owner"))

	applies := r.host.Applies
	if w := r.do("PUT", "/web/stacks/local/g/git", r.session, url.Values{"git_branch": {"main"}, "git_auto_deploy": {"on"}, "git_poll_interval": {"5m"}}); w.Code != 200 || !strings.Contains(w.Body.String(), "Git settings saved") {
		t.Fatal(w.Code, w.Body.String())
	}
	for pass := range 2 {
		out, err := auto.Now(t.Context(), "g")
		if err != nil || out.Commit != two.Commit || out.Deploy.Sent != (pass == 0) || r.host.Applies != applies+1 {
			t.Fatalf("pass %d: %+v %v (applies %d)", pass, out, err, r.host.Applies-applies)
		}
	}
	if body := page(); !strings.Contains(body, ">Succeeded<") || strings.Contains(body, "was deployed last") {
		t.Fatalf("the page: %s", body)
	}
}
