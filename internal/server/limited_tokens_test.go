//go:build linux || darwin

package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/runs"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/switches"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// limitedTokenRoutes are all that a limited token reaches, with the right each
// needs. A route that is not here has to be refused, one added later too.
var limitedTokenRoutes = map[string]auth.Right{
	"GET /git/{host}/{name}.git/info/refs":        auth.RightPlan,
	"POST /git/{host}/{name}.git/git-upload-pack": auth.RightPlan,

	"GET /api/attention":                                        auth.RightRead,
	"GET /api/stacks/":                                          auth.RightRead,
	"GET /api/stacks/{host}/{name}/containers":                  auth.RightRead,
	"GET /api/stacks/{host}/{name}/updates":                     auth.RightRead,
	"GET /api/stacks/{host}/{name}/snapshots":                   auth.RightRead,
	"GET /api/stacks/{host}/{name}/backup":                      auth.RightRead,
	"GET /api/stacks/{host}/{name}/requests":                    auth.RightRead,
	"GET /api/stacks/{host}/{name}/requests/{id}":               auth.RightRead,
	"GET /api/stacks/{host}/{name}/containers/{container}/logs": auth.RightRead,
	"GET /api/stacks/{host}/{name}/jobs":                        auth.RightRead,
	"GET /api/stacks/{host}/{name}/waiting":                     auth.RightRead,
	"DELETE /api/stacks/{host}/{name}/waiting":                  auth.RightDeploy,
	"GET /api/stacks/{host}/{name}/jobs/{job}/runs":             auth.RightRead,
	"GET /api/stacks/{host}/{name}/jobs/{job}/runs/{run}/log":   auth.RightRead,
	"GET /api/routines":                                         auth.RightRead,
	"GET /api/routines/{id}":                                    auth.RightRead,
	"GET /api/runs":                                             auth.RightRead,
	"GET /api/runs/{id}":                                        auth.RightRead,

	"GET /api/stacks/{host}/{name}/plan":     auth.RightPlan,
	"POST /api/stacks/{host}/{name}/plan":    auth.RightPlan,
	"POST /api/stacks/{host}/{name}/updates": auth.RightPlan,

	"POST /api/stacks/{host}/{name}/apply":       auth.RightDeploy,
	"POST /api/stacks/{host}/{name}/update/pull": auth.RightDeploy,
	"POST /api/stacks/{host}/{name}/update":      auth.RightDeploy,
	"POST /api/stacks/{host}/{name}/start":       auth.RightDeploy,
	"POST /api/stacks/{host}/{name}/stop":        auth.RightDeploy,
	"POST /api/stacks/{host}/{name}/restart":     auth.RightDeploy,
	"POST /api/stacks/{host}/{name}/job":         auth.RightDeploy,

	"POST /api/stacks/{host}/{name}/jobs/{job}/run":             auth.RightDeploy,
	"POST /api/stacks/{host}/{name}/jobs/{job}/runs/{run}/stop": auth.RightDeploy,
	"POST /api/stacks/{host}/{name}/jobs/{job}/pause":           auth.RightDeploy,
	"POST /api/stacks/{host}/{name}/jobs/{job}/resume":          auth.RightDeploy,
	"POST /api/stacks/{host}/{name}/saves/{service}/pause":      auth.RightDeploy,
	"POST /api/stacks/{host}/{name}/saves/{service}/resume":     auth.RightDeploy,
}

// limited makes a token limited to those stacks, or to all without any.
func (rig *proposeRig) limited(name string, right auth.Right, stacks ...string) string {
	rig.t.Helper()
	var secret string
	err := errors.New("not admitted")
	rig.asOwner(func(r *http.Request) {
		secret, err = rig.authn.CreateLimitedToken(r, rig.password, name, auth.Limit{Right: right, All: len(stacks) == 0, Stacks: rig.bound(stacks...)}, time.Hour)
	})
	if err != nil {
		rig.t.Fatal(err)
	}
	return secret
}

func newLimitedRig(t *testing.T) *proposeRig {
	t.Helper()
	rig := newProposeRigWith(t, func(f *classFixture) {
		testutil.OK(t, f.authn.EnableLimitedTokens(f.s.Config.DataDir))
	})
	testutil.OK(t, rig.s.switches.Turn(switches.GitAccess, true))
	return rig
}

func TestALimitedTokenReachesNoRouteThatIsNotListed(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	routes := walkRoutes(t, rig.s)
	for route := range limitedTokenRoutes {
		if !slices.Contains(routes, route) {
			t.Errorf("limitedTokenRoutes lists %s, which the router does not serve", route)
		}
	}
	for right := auth.RightRead; right <= auth.RightDeploy; right++ {
		for who, token := range map[string]string{"chosen": rig.limited(right.String(), right, "app"), "all": rig.limited(right.String()+"-all", right)} {
			for _, route := range routes {
				if routeClasses[route] == "public" {
					continue
				}
				method, pattern, _ := strings.Cut(route, " ")
				named := strings.HasPrefix(pattern, "/api/stacks/{host}/{name}") || strings.HasPrefix(pattern, "/git/{host}/{name}")
				path := strings.Replace(routePath(strings.Replace(pattern, "{name}", "STACK", 1)), "STACK", "app", 1)
				need, listed := limitedTokenRoutes[route]
				want := listed && right >= need
				if got := rig.admits(withToken(token, method, path)); got != want {
					t.Errorf("%s, %s stacks: %s admitted %v, want %v", right, who, route, got, want)
				}
				if !want {
					w := httptest.NewRecorder()
					rig.s.router.ServeHTTP(w, withToken(token, method, path))
					if w.Code != http.StatusForbidden {
						t.Errorf("%s, %s stacks: %s is answered %d", right, who, route, w.Code)
					}
				}
				if !named || who == "all" {
					continue
				}
				// Another stack and one that is not there get the same answer.
				answers := map[string]string{}
				for _, stack := range []string{"other", "absent"} {
					r := withToken(token, method, strings.Replace(path, "/app", "/"+stack, 1))
					if rig.admits(r.Clone(r.Context())) {
						t.Errorf("%s: %s of %s is admitted", right, route, stack)
					}
					w := httptest.NewRecorder()
					rig.s.router.ServeHTTP(w, r)
					answers[stack] = w.Result().Status + w.Body.String()
				}
				if answers["other"] != answers["absent"] || strings.Contains(answers["other"], "other") {
					t.Errorf("%s: %s tells a stack that is there by its answer: %v", right, route, answers)
				}
			}
		}
	}
	if rig.host.syntheticHost.sent() != 0 {
		t.Error("the host was asked")
	}
}

func TestListsLeaveOutWhatIsNotTheTokens(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	member := func(name string) runs.Member {
		made := rig.bound(name)[0].Made
		return runs.Member{Stack: store.StackID(name), Identity: webhooks.StackID(store.StackID(name), made), TargetID: "local"}
	}
	ids := map[string]string{}
	for name, members := range map[string][]runs.Member{"mine": {member("app")}, "theirs": {member("other")}, "both": {member("app"), member("other")}} {
		run, err := rig.s.runs.Save(runs.Run{Name: name, Action: runs.Restart, Stacks: members})
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = run.ID
	}
	token, all := rig.limited("ci", auth.RightRead, "app"), rig.limited("ci-all", auth.RightRead)

	if w := rig.do(token, "GET", "/api/stacks", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"app"`) || strings.Contains(w.Body.String(), "other") {
		t.Errorf("stacks: %d %s", w.Code, w.Body)
	}
	if w := rig.do(token, "GET", "/api/runs", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "mine") || strings.Contains(w.Body.String(), "other") || strings.Contains(w.Body.String(), "both") {
		t.Errorf("runs: %d %s", w.Code, w.Body)
	}
	if w := rig.do(token, "GET", "/api/runs/"+ids["mine"], nil); w.Code != 200 {
		t.Errorf("its run: %d %s", w.Code, w.Body)
	}
	absent := rig.do(token, "GET", "/api/runs/absent", nil)
	for _, name := range []string{"theirs", "both"} {
		if w := rig.do(token, "GET", "/api/runs/"+ids[name], nil); w.Code != http.StatusNotFound || w.Body.String() != absent.Body.String() {
			t.Errorf("run %s: %d %s", name, w.Code, w.Body)
		}
	}
	for path, want := range map[string]string{"/api/stacks": "other", "/api/runs": "both"} {
		if w := rig.do(all, "GET", path, nil); w.Code != 200 || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s for all stacks: %d %s", path, w.Code, w.Body)
		}
	}
	if w := rig.do(token, "GET", "/api/stacks/local/app/containers", nil); w.Code != 200 || strings.Contains(w.Body.String(), "other") || strings.Contains(w.Body.String(), "loose") {
		t.Errorf("containers: %d %s", w.Code, w.Body)
	}

	// A token stays with the stack it was made for, not with the name.
	testutil.OK(t, rig.stacks.Delete("app"))
	testutil.Create(t, rig.stacks, "app", "// another one\n")
	if w := rig.do(token, "GET", "/api/stacks/local/app/containers", nil); w.Code != http.StatusNotFound {
		t.Errorf("a later stack of the name: %d %s", w.Code, w.Body)
	}
	if w := rig.do(token, "GET", "/api/stacks", nil); w.Code != 200 || strings.Contains(w.Body.String(), "app") {
		t.Errorf("a later stack of the name is listed: %d %s", w.Code, w.Body)
	}
}

// What stops a port can be another stack's container.
func TestAPlanNamesNoOtherStacksContainer(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	plan := &agentapi.DeployPlan{Checks: &agentapi.PlanChecks{Items: []*agentapi.PlanCheck{
		{Id: "port.available", Status: "fail", Resource: &agentapi.DeployResource{Kind: "port", Name: "0.0.0.0:80/tcp"}, Detail: "other-web publishes it", Remedy: "stop other-web"},
		{Id: "bind.source", Status: "fail", Detail: "/srv/app is not there"},
	}}}
	rig.host.checks = plan.Checks
	for name, c := range map[string]struct {
		token string
		named bool
	}{"chosen": {rig.limited("ci", auth.RightPlan, "app"), false}, "all": {rig.limited("ci-all", auth.RightPlan), true}, "owner": {rig.ownerToken, true}} {
		w := rig.do(c.token, "GET", "/api/stacks/local/app/plan", nil)
		got := w.Body.String()
		if strings.Contains(got, "other-web") != c.named || !strings.Contains(got, "/srv/app") || !strings.Contains(got, "0.0.0.0:80/tcp") || !strings.Contains(got, "fail") {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// A token never stands in for the second person, nor for one who has read what
// an agent wrote.
func TestALimitedTokenApprovesNothing(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	rig.host.outcome, rig.host.images = "succeeded", &agentapi.PlanImages{}
	token := rig.limited("ci", auth.RightDeploy, "app")
	testutil.OK(t, rig.stacks.SetApproval("app", true, "carol"))
	id := rig.ok(token, "POST", "/api/stacks/local/app/update/pull", nil)["request_id"]
	if w := rig.do(token, "POST", "/api/stacks/local/app/update", map[string]any{"request": id}); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "waiting_for_approval") || rig.host.appliesNow() != 0 {
		t.Errorf("%d %s, applied %d", w.Code, w.Body, rig.host.appliesNow())
	}
	testutil.OK(t, rig.stacks.SetApproval("app", false, "carol"))
	id = rig.ok(token, "POST", "/api/stacks/local/app/update/pull", nil)["request_id"]
	if w := rig.do(token, "POST", "/api/stacks/local/app/update", map[string]any{"request": id}); w.Code != 200 || rig.host.appliesNow() != 1 {
		t.Errorf("without a second person: %d %s", w.Code, w.Body)
	}
}

func TestTheTokenFormMakesALimitedToken(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	create := func(form url.Values) *httptest.ResponseRecorder {
		form.Set("role", "limited")
		return rig.page("POST", "/settings/tokens", form)
	}
	for what, form := range map[string]url.Values{
		"no stack":       {"name": {"a"}, "days": {"30"}, "right": {"plan"}, "password": {rig.password}},
		"missing stack":  {"name": {"a"}, "days": {"30"}, "right": {"plan"}, "password": {rig.password}, "stack": {"local/missing"}},
		"no right":       {"name": {"a"}, "days": {"30"}, "password": {rig.password}, "stack": {"local/app"}},
		"wrong password": {"name": {"a"}, "days": {"30"}, "right": {"plan"}, "password": {"wrong"}, "stack": {"local/app"}},
		"too long":       {"name": {"a"}, "days": {"366"}, "right": {"plan"}, "password": {rig.password}, "stack": {"local/app"}},
		"no end":         {"name": {"a"}, "right": {"plan"}, "password": {rig.password}, "stack": {"local/app"}},
	} {
		if w := create(form); w.Code/100 != 4 {
			t.Errorf("%s: %d", what, w.Code)
		}
	}
	w := create(url.Values{"name": {"nightly"}, "days": {"30"}, "right": {"plan"}, "password": {rig.password}, "stack": {"local/app"}})
	secret := regexp.MustCompile(`<code>([^<]{20,})</code>`).FindStringSubmatch(w.Body.String())
	if w.Code != 200 || secret == nil || !strings.Contains(w.Body.String(), "plan: app") || !strings.Contains(w.Body.String(), "never") {
		t.Fatal(w.Code, w.Body)
	}
	if w := rig.do(secret[1], "GET", "/api/stacks/local/app/containers", nil); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	page := rig.page("GET", "/settings/tokens", nil).Body.String()
	if strings.Contains(page, secret[1]) || strings.Contains(page, ">never<") || !strings.Contains(page, ":00 UTC") {
		t.Error("shown again, or its last use is not:", page)
	}

	if w := rig.page("POST", "/settings/tokens/days", url.Values{"days": {"400"}}); w.Code/100 != 4 {
		t.Error("a default of more than a year:", w.Code)
	}
	if w := rig.page("POST", "/settings/tokens/days", url.Values{"days": {"45"}}); w.Code != 200 || !strings.Contains(w.Body.String(), `name="days" type="number" min="1" max="365" value="45"`) {
		t.Error(w.Code, w.Body)
	}
	r := rig.as(rig.owner, false, "POST", "/settings/tokens/days")
	if w := rig.send(r); w.Code != http.StatusForbidden {
		t.Error("without CSRF:", w.Code)
	}
	if got := rig.authn.TokenDays(); got != 45 {
		t.Error(got)
	}
}
