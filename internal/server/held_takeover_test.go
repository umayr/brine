package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
)

// postAs posts a form as p's browser does.
func (f *heldFixture) postAs(p principal, path string, form url.Values) *httptest.ResponseRecorder {
	r := f.as(p, true, http.MethodPost, path)
	r.Body = io.NopCloser(strings.NewReader(form.Encode()))
	r.ContentLength = -1
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return f.do(r, nil)
}

// deployHost gives the fixture a paired host "edge" that plans and applies, with
// a stack on it.
func (f *heldFixture) deployHost(t *testing.T) (*hosttest.DeployHost, *store.Stack) {
	t.Helper()
	lab, err := hosttest.NewLab(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lab.Close)
	st, err := f.stacks.CreateFiles("h1", "farapp", "stack.pkl", map[string]string{"stack.pkl": "// farapp\n"})
	if err != nil {
		t.Fatal(err)
	}
	host := &hosttest.DeployHost{}
	dir := &hosttest.DeployDir{Host: host, Listed: []hosts.Host{{ID: "h1", Name: "edge", Connected: true}}}
	f.s = remake(t, f.s, pairedWith(dir, lab.Manager()))
	return host, st
}

// What is in the way of a stack may be another's, so a person who deploys only
// through lines for chosen stacks takes nothing over, in a plan or an apply.
func TestAHeldPersonTakesNothingOver(t *testing.T) {
	f := newHeldFixture(t)
	host, st := f.deployHost(t)
	held := f.held(t, "dora", stackLine(st, auth.LevelDeploy))
	raised := f.held(t, "rita", auth.Line{All: true, Level: auth.LevelView}, stackLine(st, auth.LevelDeploy))
	// A line for all stacks that deploys keeps what a deployer may do.
	whole := f.held(t, "tess", auth.Line{All: true, Level: auth.LevelDeploy}, stackLine(st, auth.LevelView))

	const plan, apply = "/web/stacks/edge/farapp/host/plan", "/web/stacks/edge/farapp/host/apply"
	replace := url.Values{"replace": {"abcdefabcdef"}}
	for name, p := range map[string]principal{"held": held, "raised": raised} {
		w := f.postAs(p, plan, replace)
		if len(host.PlanReqs) != 0 || !strings.Contains(w.Body.String(), "Only an owner may") {
			t.Fatalf("%s planned a take-over: %d requests, %d %s", name, len(host.PlanReqs), w.Code, w.Body)
		}
	}

	w := f.postAs(whole, plan, replace)
	id := regexp.MustCompile(`data-request="([^"]+)"`).FindStringSubmatch(w.Body.String())
	if id == nil || !slices.ContainsFunc(host.PlanReqs, func(r *agentapi.PlanRequest) bool { return len(r.GetRequest().GetTakeOver()) == 1 }) {
		t.Fatalf("a deployer of all stacks cannot plan a take-over: %d %s", w.Code, w.Body)
	}
	// Another's review of a take-over is not theirs to send.
	for name, p := range map[string]principal{"held": held, "raised": raised} {
		w := f.postAs(p, apply, url.Values{"request": {id[1]}})
		if host.Applies != 0 || !strings.Contains(w.Body.String(), "Only an owner may") {
			t.Fatalf("%s applied a take-over: %d applies, %d %s", name, host.Applies, w.Code, w.Body)
		}
	}
	if w := f.postAs(whole, apply, url.Values{"request": {id[1]}}); host.Applies != 1 {
		t.Fatalf("a deployer of all stacks cannot apply it: %d %s", w.Code, w.Body)
	}
}
