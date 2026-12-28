package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

// Every owner route that can be refused for a take-over takes the volumes the
// caller saw in take_over_volumes, and carries none without it.
func TestTakeOverVolumesPerRoute(t *testing.T) {
	t.Parallel()
	// setup is a stack on a host that has two volumes of its name, and a call of
	// one of the stack's routes with these fields.
	setup := func(t *testing.T) (*deployRig, func(route func(*stackHandler) http.HandlerFunc, fields ...string) *httptest.ResponseRecorder) {
		st := testutil.Stacks(t, "")
		testutil.Create(t, st, "demo", "x")
		testutil.OK(t, st.SetHost("demo", "h1"))
		host := newDeployRig(t, st)
		host.Volumes = []*agentapi.Volume{{Name: "a", Stack: "demo"}, {Name: "b", Stack: "demo"}}
		host.Saved = []*agentapi.DataSnapshot{{Id: "s", Service: "db", State: "saved", Kind: "save", ImageId: "sha256:db"}}
		host.EngineImages = []string{"sha256:db", "sha256:web"}
		host.Images = []*agentapi.PlannedImage{hosttest.PlannedImage(hosttest.WebImage, "web")}
		host.Images[0].Id = "sha256:web"
		host.Resources = []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app", Service: "web"}, Verb: "create", State: "created", ImageId: "sha256:web"}}
		h := &stackHandler{whole(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, dill.New()), DeployTimeout: time.Second, Deploys: host.service})}
		return host, func(handler func(*stackHandler) http.HandlerFunc, fields ...string) *httptest.ResponseRecorder {
			body := strings.Trim(strings.Join(fields, ","), ",")
			route := chi.NewRouteContext()
			route.URLParams.Add("host", "h1")
			route.URLParams.Add("name", "demo")
			r := httptest.NewRequest("POST", "/", strings.NewReader("{"+body+"}")).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
			w := httptest.NewRecorder()
			handler(h)(w, r)
			return w
		}
	}
	const both, one = `"take_over_volumes":["b","a"]`, `"take_over_volumes":["a"]`
	up := func(h *stackHandler) http.HandlerFunc { return h.up }
	for name, c := range map[string]struct {
		route  func(*stackHandler) http.HandlerFunc
		fields string
	}{
		"up":          {up, ``},
		"up rollback": {up, `"rollback":true`},
		"update/pull": {func(h *stackHandler) http.HandlerFunc { return h.updatePull }, ``},
		"job":         {func(h *stackHandler) http.HandlerFunc { return h.job }, `"job":"seed"`},
		"restore-data": {func(h *stackHandler) http.HandlerFunc { return h.restoreData },
			`"service":"db","snapshot":"s","confirm":"demo","restore_unrecorded":true`},
	} {
		t.Run(name, func(t *testing.T) {
			host, do := setup(t)
			for _, extra := range []string{``, one} {
				if w := do(c.route, c.fields, extra); w.Code != 409 || !strings.Contains(w.Body.String(), "take_over_needs_review") || host.Applies != 0 {
					t.Errorf("%q: %d %s, sent %d", extra, w.Code, w.Body, host.Applies)
				}
			}
			for _, bad := range []string{`"take_over_volumes":"a"`, `"take_over_volumes":true`, `"take_over":true`} {
				plans := len(host.PlanReqs)
				if w := do(c.route, c.fields, bad); w.Code != 400 || len(host.PlanReqs) != plans {
					t.Errorf("%s: %d %s", bad, w.Code, w.Body)
				}
			}
			if w := do(c.route, c.fields, both); w.Code != 200 || strings.Contains(w.Body.String(), "[brine:error]") {
				t.Errorf("both named: %d %s", w.Code, w.Body)
			}
		})
	}
	// An update's apply has to name them again.
	t.Run("update", func(t *testing.T) {
		host, do := setup(t)
		pull := func(h *stackHandler) http.HandlerFunc { return h.updatePull }
		apply := func(h *stackHandler) http.HandlerFunc { return h.updateApply }
		w := do(pull, both)
		_, id, _ := strings.Cut(w.Body.String(), `"request_id":"`)
		id, _, _ = strings.Cut(id, `"`)
		request := `"request":"` + id + `"`
		if w := do(apply, request); w.Code != 409 || !strings.Contains(w.Body.String(), "take_over_needs_review") || host.Applies != 0 {
			t.Errorf("none named: %d %s", w.Code, w.Body)
		}
		if w := do(apply, request, `"take_over":true`); w.Code != 400 || host.Applies != 0 {
			t.Errorf("unknown field: %d %s", w.Code, w.Body)
		}
		if w := do(apply, request, both); w.Code != 200 || host.Applies != 1 {
			t.Errorf("both named: %d %s", w.Code, w.Body)
		}
	})
	// Once deployed there is nothing to take over, so a route that needs a deploy
	// first shows that it carries the names by refusing them.
	for name, c := range map[string]struct {
		route  func(*stackHandler) http.HandlerFunc
		fields func(earlier string) string
	}{
		"goback": {func(h *stackHandler) http.HandlerFunc { return h.goBack },
			func(earlier string) string { return `"request":"` + earlier + `"` }},
		"accept-data": {func(h *stackHandler) http.HandlerFunc { return h.acceptData },
			func(string) string { return `"services":["db"],"confirm":"demo","may_be_writing":true` }},
		"accept, fresh": {func(h *stackHandler) http.HandlerFunc { return h.acceptData },
			func(string) string {
				return `"services":["db"],"confirm":"demo","may_be_writing":true,"start_fresh":true`
			}},
	} {
		t.Run(name, func(t *testing.T) {
			host, do := setup(t)
			do(up, both)
			records, err := host.records.List("demo")
			testutil.OK(t, err)
			host.Snapshots = []*agentapi.Snapshot{{Stack: "demo", SnapshotId: records[0].SnapshotID, Digest: records[0].ArchiveDigest}}
			host.DataUnknown = []*agentapi.UnknownData{{Service: "db"}}
			fields := c.fields(records[0].RequestID)
			if w := do(c.route, fields, both); w.Code != 409 || !strings.Contains(w.Body.String(), "take_over_not_needed") || host.Applies != 1 {
				t.Errorf("named: %d %s, sent %d", w.Code, w.Body, host.Applies)
			}
			if w := do(c.route, fields, `"take_over":true`); w.Code != 400 || host.Applies != 1 {
				t.Errorf("unknown field: %d %s", w.Code, w.Body)
			}
			if w := do(c.route, fields); w.Code != 200 || host.Applies != 2 {
				t.Errorf("none named: %d %s, sent %d", w.Code, w.Body, host.Applies)
			}
		})
	}
}
