package server

import (
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// A take-over and the removal of what it keeps are a person's: who is signed in
// decides, and a token does neither.
func TestTakeOverAndKeptContainersArePermissioned(t *testing.T) {
	t.Parallel()
	rig := newAnswerRig(t, &strings.Builder{})
	rig.host.Held = []*agentapi.HeldContainer{{Id: "c1", Name: "shop-web-1", Service: "web", Project: "shop", Running: true, Image: "example.test/web:1", Data: []string{"volume shop_data at /data"}}}
	rig.host.Kept = []*agentapi.KeptContainer{{Id: "k1", Name: "shop-web-1", KeptAs: "shop-web-1.dill-taken-over", Restart: "always"}}

	// as sends a form as a person of a role, with the CSRF token unless bare.
	as := func(role auth.Role) func(method, path string, form url.Values, bare ...bool) *httptest.ResponseRecorder {
		id, err := rig.auth.StartSession(fmt.Sprintf("sso:%d", role), role)
		testutil.OK(t, err)
		cookie := &http.Cookie{Name: auth.SessionCookie, Value: id}
		var csrf string
		r := fixtureRequest(http.MethodGet, "/", "")
		r.AddCookie(cookie)
		rig.auth.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			csrf = rig.auth.CSRFFor(r)
		})).ServeHTTP(httptest.NewRecorder(), r)
		return func(method, path string, form url.Values, bare ...bool) *httptest.ResponseRecorder {
			r := fixtureRequest(method, path, form.Encode())
			r.AddCookie(cookie)
			if len(bare) == 0 {
				r.Header.Set("X-CSRF-Token", csrf)
			}
			w := httptest.NewRecorder()
			rig.s.router.ServeHTTP(w, r)
			return w
		}
	}
	viewer, deployer, owner := as(auth.RoleViewer), as(auth.RoleDeployer), as(auth.RoleOwner)
	const plan, apply = "/web/stacks/h1/paired/host/plan", "/web/stacks/h1/paired/host/apply"
	const kept, remove = "/web/stacks/h1/paired/host/kept", "/web/stacks/h1/paired/host/kept/remove"

	// A plan refused for what runs there offers to take it over.
	rig.host.Refusal = &agentapi.Refusal{Reason: "check_failed", Held: rig.host.Held}
	refused := deployer("POST", plan, url.Values{}).Body.String()
	for _, want := range []string{"data-host-take-over", "Containers already run here", "c1"} {
		if !strings.Contains(refused, want) {
			t.Fatalf("refusal lacks %q: %s", want, refused)
		}
	}
	rig.host.Refusal, rig.host.PlanReqs = nil, nil

	chosen := url.Values{"replace": {"c1"}}
	if w := viewer("POST", plan, chosen); w.Code != http.StatusForbidden || len(rig.host.PlanReqs) != 0 {
		t.Fatalf("a viewer planned a take-over: %d", w.Code)
	}
	review := deployer("POST", plan, chosen)
	for _, want := range []string{"data-host-take-over", "shop-web-1", "checked", "service web, image", "example.test/web:1", "volume shop_data at /data"} {
		if !strings.Contains(review.Body.String(), want) {
			t.Fatalf("review lacks %q: %d %s", want, review.Code, review.Body)
		}
	}
	sent := rig.host.PlanReqs[len(rig.host.PlanReqs)-1].GetRequest()
	if len(sent.GetTakeOver()) != 1 || sent.GetTakeOver()[0] != "c1" || !sent.GetRollback() {
		t.Fatalf("plan asked for %v, rollback %v", sent.GetTakeOver(), sent.GetRollback())
	}
	request := regexp.MustCompile(`data-request="([0-9a-f]{32})"`).FindStringSubmatch(review.Body.String())
	if request == nil {
		t.Fatalf("no request in the review: %s", review.Body)
	}

	w := rig.send("POST", "/api/stacks/h1/paired/apply", `{"request":"`+request[1]+`"}`)
	if !strings.Contains(w.Body.String(), "take_over_needs_person") || rig.host.Applies != 0 {
		t.Fatalf("a token applied a take-over: %d %s", w.Code, w.Body)
	}
	// A send that is refused drops its review, as any does.
	request = regexp.MustCompile(`data-request="([0-9a-f]{32})"`).FindStringSubmatch(deployer("POST", plan, chosen).Body.String())
	if w := deployer("POST", apply, url.Values{"request": {request[1]}}); w.Code != http.StatusOK {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	testutil.Eventually(t, "the take-over to be sent", func() bool { return !rig.s.deploys.Following("paired", request[1]) })
	audited := func(action string, want ...string) {
		t.Helper()
		page, err := rig.s.audit.Read(action, 0, 20)
		testutil.OK(t, err)
		var all strings.Builder
		for _, e := range page.Entries {
			testutil.OK(t, json.NewEncoder(&all).Encode(e))
		}
		for _, s := range want {
			if !strings.Contains(all.String(), s) {
				t.Fatalf("audit of %q lacks %q: %s", action, s, all.String())
			}
		}
	}
	audited("", "take over", `"object":"shop-web-1"`, `"stack":"paired"`)

	// Deleting the stack leaves them on the host, and its question names them.
	const note = "/web/stacks/h1/paired/volumes"
	if w := viewer("GET", note, nil); !strings.Contains(w.Body.String(), "take-over stay on") || !strings.Contains(w.Body.String(), "shop-web-1.dill-taken-over") {
		t.Fatalf("the delete question: %d %s", w.Code, w.Body)
	}
	rig.host.KeptErr = errors.New("away")
	if w := viewer("GET", note, nil); !strings.Contains(w.Body.String(), "Whether old containers are kept") {
		t.Fatalf("the delete question, unread: %d %s", w.Code, w.Body)
	}
	rig.host.KeptErr = nil

	if w := viewer("GET", kept, nil); !strings.Contains(w.Body.String(), "1 old container kept") || strings.Contains(w.Body.String(), ">Remove<") {
		t.Fatalf("a viewer's kept line: %d %s", w.Code, w.Body)
	}
	ids := url.Values{"id": {"k1"}}
	for who, w := range map[string]*httptest.ResponseRecorder{
		"a viewer":              viewer("POST", remove, ids),
		"a deployer":            deployer("POST", remove, ids),
		"a page without a CSRF": owner("POST", remove, ids, true),
		"a token":               rig.send("POST", remove, ""),
	} {
		if w.Code != http.StatusForbidden || len(rig.host.Kept) != 1 {
			t.Errorf("%s removed kept containers: %d", who, w.Code)
		}
	}
	rig.host.KeptErr = errors.New("synthetic")
	if w := owner("GET", kept, nil); !strings.Contains(w.Body.String(), "data-host-kept-unknown") {
		t.Fatalf("an unread list is not unknown: %d %s", w.Code, w.Body)
	}
	rig.host.KeptErr = nil
	if w := owner("POST", remove, ids); w.Code != http.StatusOK || len(rig.host.Kept) != 0 {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	audited("stack.remove_kept", `"object":"shop-web-1"`, `"stack":"paired"`)
}

// The containers a take-over left stopped and renamed have no labels of Dill's,
// so the keeper does not start them, though they lost the network they shared.
func TestKeeperLeavesTakenOverContainersAlone(t *testing.T) {
	t.Parallel()
	s, d, host, tr := hostAutomationRig(t)
	if got := run(d, tr, "first"); got.Outcome != "success" {
		t.Fatalf("deploy: %+v", got)
	}
	now := time.Now()
	s.keeper.now = func() time.Time { return now }
	// old is a container of Compose that was taken over, renamed or about to be.
	old := func(id, name string) engine.ContainerInfo {
		return engine.ContainerInfo{ID: id, Name: name, State: "exited", CutOff: engine.CutOffDue, NetworkOf: "vpn", HoldsStorage: true,
			Labels: map[string]string{"com.docker.compose.project": "example", "com.docker.compose.service": id}}
	}
	web := engine.ContainerInfo{ID: "new", Name: "example-web", Stack: "example", State: "running",
		Labels: map[string]string{"dill.managed": "true", "dill.stack": "example", "dill.service": "web"}}
	list := []engine.ContainerInfo{old("db", "example-db-1.dill-taken-over"), old("web", "example-web-1"), web}
	// samples reads the list as often as it takes to act on what it says.
	samples := func() {
		t.Helper()
		for range 3 {
			testutil.OK(t, s.observeRuntime(t.Context(), runtimeSample{target: webhooks.Resource{ID: hostTargetID("h1"), Name: "edge", Kind: "host"},
				listed: list, inspected: map[string]*engine.ContainerInfo{}, deploys: func(*store.Stack) bool { return true }}))
			s.keeper.workers.Wait()
			now = now.Add(time.Minute)
		}
	}
	samples()
	if host.appliesNow() != 1 {
		t.Fatalf("the keeper sent %v", host.last)
	}
	// The same trouble of one of the stack's own containers is acted on.
	list[2].State, list[2].CutOff = "exited", engine.CutOffDue
	samples()
	// It is tried again while it does not help.
	if host.appliesNow() < 2 || !slices.Equal(host.last.GetServices(), []string{"web"}) {
		t.Fatalf("applies %d, last %v", host.appliesNow(), host.last)
	}
}
