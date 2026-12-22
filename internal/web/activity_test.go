package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

var activityNow = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

func hexOf(c string, n int) string { return strings.Repeat(c, n) }

func TestActivityWebhookRecords(t *testing.T) {
	req := func(id, status, outcome string) webhooks.IncomingRequest {
		return webhooks.IncomingRequest{ID: id, TriggerID: "trg_1", Status: status, Outcome: outcome, Reason: "r", CreatedAt: activityNow, UpdatedAt: activityNow,
			Binding: webhooks.Trigger{Name: "nightly", StackID: "s_1", TargetID: "t_local", Action: "deploy"}}
	}
	names := activityNames{Stacks: map[string]string{"s_1": "alpha"}, LocalTarget: "t_local"}
	cases := map[string]string{"accepted": outPending, "running": outPending, "completed": outUnknown, "rejected": outRefused, "unknown": outUnknown, "awaiting_review": outUnknown, "cancelled": outRefused, "weird": outUnknown}
	for status, want := range cases {
		r := webhookRecords([]webhooks.IncomingRequest{req("req_"+status, status, "")}, names)[0]
		if r.Outcome != want {
			t.Errorf("%s: outcome %q, want %q", status, r.Outcome, want)
		}
	}
	if r := webhookRecords([]webhooks.IncomingRequest{req("a", "completed", "success")}, names)[0]; r.Outcome != outSucceeded || r.Stack != "alpha" || r.Target != "Local" || r.Source != "Webhook" || r.Actor != "webhook: nightly" {
		t.Errorf("success record %+v", r)
	}
	if r := webhookRecords([]webhooks.IncomingRequest{req("b", "completed", "failure")}, names)[0]; r.Outcome != outFailed {
		t.Errorf("failure record %+v", r)
	}
	if r := webhookRecords([]webhooks.IncomingRequest{req("c", "completed", "success")}, activityNames{})[0]; r.Stack != "(unknown stack)" {
		t.Errorf("unresolvable stack shown as %q", r.Stack)
	}
}

func TestMergeActivityOrderAndPaging(t *testing.T) {
	rec := func(id string, ago time.Duration) activityRecord {
		r := activityRecord{ID: id}
		if ago >= 0 {
			r.When = activityNow.Add(-ago)
		}
		return r
	}
	got := mergeActivity(
		[]activityRecord{rec("m-undated-1", -1), rec("a-old", 3*time.Hour), rec("a-tie-b", time.Hour)},
		[]activityRecord{rec("g-undated-2", -1), rec("w-new", time.Minute), rec("a-tie-a", time.Hour)},
	)
	var ids []string
	for _, r := range got {
		ids = append(ids, r.ID)
	}
	want := []string{"w-new", "a-tie-a", "a-tie-b", "a-old", "m-undated-1", "g-undated-2"}
	if strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Errorf("order %v, want %v", ids, want)
	}
	for _, tc := range []struct{ total, want, start, end, page, pages int }{
		{0, 1, 0, 0, 1, 1}, {50, 1, 0, 50, 1, 1}, {51, 2, 50, 51, 2, 2}, {120, 99, 100, 120, 3, 3}, {120, -4, 0, 50, 1, 3},
	} {
		s, e, p, n := pageOf(tc.total, tc.want, 50)
		if s != tc.start || e != tc.end || p != tc.page || n != tc.pages {
			t.Errorf("pageOf(%d,%d) = %d %d %d %d", tc.total, tc.want, s, e, p, n)
		}
	}
}

func TestActivityFilter(t *testing.T) {
	recs := []activityRecord{
		{Stack: "alpha", Target: "Local", Action: "deploy", Outcome: outFailed, Label: "Failed"},
		{Stack: "beta", Target: "box-1", Action: "stop", Outcome: outUnknown, Label: "Unknown"},
		{Stack: "alpha", Target: "box-1", Action: "update", Outcome: outSucceeded, Label: "Succeeded"},
	}
	for _, tc := range []struct {
		f    activityFilter
		want int
	}{
		{activityFilter{}, 3}, {activityFilter{Stack: "alpha"}, 2}, {activityFilter{Target: "box-1"}, 2},
		{activityFilter{Outcome: outUnknown}, 1}, {activityFilter{Q: "ALPHA box"}, 1}, {activityFilter{Q: "nothing"}, 0},
		{activityFilter{Stack: "alpha", Outcome: outFailed, Target: "Local"}, 1},
	} {
		if got := len(tc.f.apply(recs)); got != tc.want {
			t.Errorf("%+v matched %d, want %d", tc.f, got, tc.want)
		}
	}
	if q := (activityFilter{Q: "a b", Stack: "x/y"}).query(2); q != "?page=2&q=a+b&stack=x%2Fy" {
		t.Errorf("query %q", q)
	}
}

func TestActivityIDValidation(t *testing.T) {
	good := hashID("d", "x")
	if !validActivityID(good) || !validActivityID("w-"+hexOf("0", 32)) {
		t.Fatal("generated IDs must validate")
	}
	for _, bad := range []string{
		// a- was the retired local attempt ledger's kind.
		"a-" + hexOf("0", 32), "", "a", "a-", "a-" + hexOf("0", 31), "a-" + hexOf("0", 33), "x-" + hexOf("0", 32), "A-" + hexOf("0", 32), "a-" + hexOf("G", 32),
		"a-" + hexOf("0", 32) + "\n", " a-" + hexOf("0", 32), "../a-" + hexOf("0", 32), "a-" + hexOf("0", 30) + "..", "a-" + hexOf("0", 30) + "%2e", "a_" + hexOf("0", 32),
	} {
		if validActivityID(bad) {
			t.Errorf("%q must not validate", bad)
		}
	}
}

// activityTestStore wraps a real store so the stack list can be made unreadable.
type activityTestStore struct {
	store.StackStore
	listErr error
}

func (s activityTestStore) List() ([]*store.Stack, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.StackStore.List()
}

type activityHarness struct {
	router  *chi.Mux
	cookie  *http.Cookie
	handler *Handler
	token   string
}

// withDeploys turns host deploys on over a store holding recs, all of them for
// the stack alpha. The directory is the record store's, for corrupting it.
func withDeploys(t *testing.T, recs ...*hostdeploy.Record) (func(*Handler, *activityTestStore), string) {
	t.Helper()
	dir := t.TempDir()
	st := hostdeploy.NewStore(dir)
	for _, r := range recs {
		r.Stack = "alpha"
		if err := st.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	return func(h *Handler, _ *activityTestStore) { h.EnableHostDeploys(hostdeploy.New(nil, st, nil)) }, dir
}

func newActivityHarness(t *testing.T, mutate func(*Handler, *activityTestStore)) *activityHarness {
	t.Helper()
	fs, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alpha", "beta"} {
		if _, err := fs.Create(name, fmt.Sprintf("config {\n  name = %q\n}\n", name)); err != nil {
			t.Fatal(err)
		}
	}
	const password, token = "test-only-password", "test-only-token"
	authn, err := auth.New(auth.Config{User: "admin", Password: password, APIToken: token})
	if err != nil {
		t.Fatal(err)
	}
	st := &activityTestStore{StackStore: fs}
	h := &Handler{auth: authn, store: st}
	if mutate != nil {
		mutate(h, st)
	}
	r := chi.NewRouter()
	r.Use(authn.Middleware)
	r.Post("/login", authn.HandleLogin)
	Mount(r, h, httpx.Timeouts{})
	login := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(url.Values{"user": {"admin"}, "password": {password}}.Encode()))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, login)
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("login status %d", w.Code)
	}
	return &activityHarness{router: r, cookie: cookies[0], handler: h, token: token}
}

func (a *activityHarness) get(path string, mutate func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	if mutate != nil {
		mutate(r)
	}
	w := httptest.NewRecorder()
	a.router.ServeHTTP(w, r)
	return w
}

func (a *activityHarness) session(path string) *httptest.ResponseRecorder {
	return a.get(path, func(r *http.Request) { r.AddCookie(a.cookie) })
}

func TestActivityPageListsSourcesAndDetail(t *testing.T) {
	rec := hostRecord(hostdeploy.LocalHost, "up", "failed", "workspace", revID(1), time.Hour, "")
	deploys, _ := withDeploys(t, rec)
	a := newActivityHarness(t, deploys)
	w := a.session("/activity")
	body := w.Body.String()
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, body)
	}
	for _, want := range []string{`data-outcome="failed"`, "Host deploy", `data-activity-off="webhooks"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "data-activity-unavailable") {
		t.Error("nothing is unavailable here")
	}
	d := a.session("/activity/" + a.handler.readActivity(httptest.NewRequest("GET", "/", nil).Context(), time.Now()).Records[0].ID)
	if d.Code != 200 || !strings.Contains(d.Body.String(), rec.RequestID) {
		t.Errorf("detail status %d, or it lacks the request ID", d.Code)
	}
}

func TestActivityOffAndUnreadableSourcesAreNotEmpty(t *testing.T) {
	t.Run("host deploys off", func(t *testing.T) {
		a := newActivityHarness(t, nil)
		body := a.session("/activity").Body.String()
		if !strings.Contains(body, "Host deploys are off.") || !strings.Contains(body, `data-activity-off="deploys"`) {
			t.Error("host deploys off is not stated")
		}
	})
	t.Run("unreadable deploy record", func(t *testing.T) {
		deploys, dir := withDeploys(t, hostRecord(hostdeploy.LocalHost, "up", "succeeded", "workspace", revID(1), time.Hour, ""))
		if err := os.WriteFile(filepath.Join(dir, "alpha", strings.Repeat("f", 32)+".json"), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		a := newActivityHarness(t, deploys)
		body := a.session("/activity").Body.String()
		if !strings.Contains(body, `data-activity-unavailable="deploys"`) || !strings.Contains(body, "Deploy records could not be read.") {
			t.Error("unreadable deploy records are not flagged")
		}
	})
	t.Run("an unreadable stack list is not an empty list", func(t *testing.T) {
		deploys, _ := withDeploys(t)
		a := newActivityHarness(t, func(h *Handler, s *activityTestStore) {
			deploys(h, s)
			s.listErr = errors.New("x")
		})
		body := a.session("/activity").Body.String()
		if !strings.Contains(body, `data-activity-unavailable="deploys"`) || strings.Contains(body, "No recorded activity") || !strings.Contains(body, "could not be read") {
			t.Error("unreadable sources must not render as empty")
		}
	})
	t.Run("detail of an unreadable source is unavailable, not missing", func(t *testing.T) {
		deploys, _ := withDeploys(t)
		a := newActivityHarness(t, func(h *Handler, s *activityTestStore) {
			deploys(h, s)
			s.listErr = errors.New("x")
		})
		w := a.session("/activity/d-" + hexOf("0", 32))
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "not reported as missing") {
			t.Errorf("status %d", w.Code)
		}
		if w := a.session("/activity/w-" + hexOf("0", 32)); w.Code != http.StatusNotFound {
			t.Errorf("a source that is off without the record is %d, want 404", w.Code)
		}
	})
}

func TestActivityFiltersAndPagingOverHTTP(t *testing.T) {
	var rows []*hostdeploy.Record
	for i := 0; i < 120; i++ {
		outcome := "succeeded"
		if i >= 118 {
			outcome = "unknown"
		}
		rows = append(rows, hostRecord(hostdeploy.LocalHost, "restart", outcome, "workspace", "", time.Duration(i+1)*time.Minute, ""))
	}
	deploys, _ := withDeploys(t, rows...)
	a := newActivityHarness(t, deploys)
	count := func(body string) int { return strings.Count(body, "data-activity-row") }
	first := a.session("/activity").Body.String()
	if count(first) != activityPageSize || !strings.Contains(first, "Showing 1–50 of 120") || !strings.Contains(first, `rel="next"`) || strings.Contains(first, `rel="prev"`) {
		t.Errorf("first page rows %d", count(first))
	}
	last := a.session("/activity?page=3").Body.String()
	if count(last) != 20 || !strings.Contains(last, `rel="prev"`) || strings.Contains(last, `rel="next"`) {
		t.Errorf("last page rows %d", count(last))
	}
	if beyond := a.session("/activity?page=999").Body.String(); count(beyond) != 20 {
		t.Error("an out-of-range page is clamped to the last page")
	}
	if junk := a.session("/activity?page=abc&outcome=bogus").Body.String(); count(junk) != activityPageSize {
		t.Error("junk paging and outcome parameters fall back to defaults")
	}
	if unknown := a.session("/activity?outcome=unknown").Body.String(); count(unknown) != 2 || strings.Contains(unknown, `data-outcome="succeeded"`) {
		t.Errorf("outcome filter matched %d rows", count(unknown))
	}
	if byStack := a.session("/activity?stack=beta").Body.String(); count(byStack) != 0 {
		t.Errorf("stack filter matched %d rows", count(byStack))
	}
	if byTarget := a.session("/activity?target=nowhere").Body.String(); count(byTarget) != 0 {
		t.Errorf("target filter matched %d rows", count(byTarget))
	}
	if q := a.session("/activity?q=%3Cscript%3E").Body.String(); strings.Contains(q, "<script>alert") || !strings.Contains(q, "No matching activity") {
		t.Error("a hostile query must be escaped and match nothing")
	}
}

func TestActivityDenial(t *testing.T) {
	a := newActivityHarness(t, nil)
	valid := "/activity/" + hashID("d", hexOf("9", 32))
	noAuth, err := auth.New(auth.Config{NoAuth: true})
	if err != nil {
		t.Fatal(err)
	}
	local := chi.NewRouter()
	local.Use(noAuth.Middleware)
	Mount(local, &Handler{auth: noAuth, store: a.handler.store}, httpx.Timeouts{})
	for _, path := range []string{"/activity", valid} {
		if w := a.get(path, nil); w.Code != http.StatusUnauthorized && w.Code != http.StatusFound && w.Code != http.StatusSeeOther {
			t.Errorf("anonymous %s: %d", path, w.Code)
		}
		bearer := a.get(path, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+a.token) })
		if bearer.Code != http.StatusForbidden || !strings.Contains(bearer.Body.String(), "interactive admin session") {
			t.Errorf("bearer %s: %d %q", path, bearer.Code, bearer.Body.String())
		}
		both := a.get(path, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+a.token); r.AddCookie(a.cookie) })
		if both.Code != http.StatusForbidden {
			t.Errorf("bearer with cookie %s: %d", path, both.Code)
		}
		w := httptest.NewRecorder()
		local.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "alpha") {
			t.Errorf("no-auth %s: %d", path, w.Code)
		}
	}
	// Nothing but the read-only GET routes exists.
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		r := httptest.NewRequest(m, "/activity/"+hashID("a", "x"), nil)
		r.AddCookie(a.cookie)
		w := httptest.NewRecorder()
		a.router.ServeHTTP(w, r)
		if w.Code != http.StatusMethodNotAllowed && w.Code != http.StatusForbidden && w.Code != http.StatusNotFound {
			t.Errorf("%s accepted: %d", m, w.Code)
		}
	}
	for _, id := range []string{"..", "%2e%2e", "a-" + hexOf("0", 31), "not-an-id", "a-" + hexOf("Z", 32), "..%2fsettings", "a-" + hexOf("0", 32) + "%00"} {
		w := a.session("/activity/" + id)
		if w.Code != http.StatusNotFound && w.Code != http.StatusMovedPermanently {
			t.Errorf("id %q: %d, want 404", id, w.Code)
		}
	}
}

func TestActivityWebhookSourceStates(t *testing.T) {
	open := func(t *testing.T) *webhooks.Service {
		svc, err := webhooks.Open(webhooks.Config{Directory: t.TempDir() + "/hooks", EncryptionKey: []byte(strings.Repeat("k", 32))})
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	t.Run("readable and empty", func(t *testing.T) {
		svc := open(t)
		defer svc.Close()
		a := newActivityHarness(t, func(h *Handler, _ *activityTestStore) { h.webhooks = svc })
		body := a.session("/activity").Body.String()
		if strings.Contains(body, `data-activity-off="webhooks"`) || strings.Contains(body, `data-activity-unavailable="webhooks"`) || !strings.Contains(body, `data-source="webhooks" data-state="ok"`) {
			t.Error("an empty readable webhook store is neither off nor unavailable")
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		svc := open(t)
		svc.Close()
		a := newActivityHarness(t, func(h *Handler, _ *activityTestStore) { h.webhooks = svc })
		body := a.session("/activity").Body.String()
		if !strings.Contains(body, `data-activity-unavailable="webhooks"`) || !strings.Contains(body, `data-activity-off="deploys"`) {
			t.Error("a closed webhook store must be flagged while other sources render")
		}
	})
}

func TestActivityWordingDoesNotOverclaim(t *testing.T) {
	d := deployRecords([]*hostdeploy.Record{hostRecord(hostdeploy.LocalHost, "up", "succeeded", "workspace", "", time.Hour, "")}, func(string) string { return "x" }, time.Now().UTC(), time.Hour)[0]
	if d.Label != "Succeeded" || !strings.Contains(d.Note, "Brine did not check the target afterwards") {
		t.Errorf("deploy label %q note %q", d.Label, d.Note)
	}
	req := webhooks.IncomingRequest{ID: "r", Status: "completed", Outcome: "success", Binding: webhooks.Trigger{Name: "n"}}
	if w := webhookRecords([]webhooks.IncomingRequest{req}, activityNames{})[0]; w.Label != "Reported success" || w.Target != "Unknown target" {
		t.Errorf("webhook %q target %q", w.Label, w.Target)
	}
	onHost := webhooks.IncomingRequest{ID: "h", Status: "completed", Binding: webhooks.Trigger{TargetID: "host_h1"}}
	names := func(id string) string {
		if id == "h1" {
			return "edge"
		}
		return ""
	}
	if w := webhookRecords([]webhooks.IncomingRequest{onHost}, activityNames{HostNames: names})[0]; w.Target != "edge" {
		t.Errorf("paired host not named: %q", w.Target)
	}
	if w := webhookRecords([]webhooks.IncomingRequest{onHost}, activityNames{})[0]; w.Target != "Host" {
		t.Errorf("unnamed paired host: %q", w.Target)
	}
}

type failingNames struct{ webhooks.TriggerDispatcher }

func (failingNames) ActivityNames() (map[string]string, string, error) {
	return nil, "", errors.New("x")
}

func TestActivityNameFailureIsNoted(t *testing.T) {
	svc, err := webhooks.Open(webhooks.Config{Directory: t.TempDir() + "/hooks", EncryptionKey: []byte(strings.Repeat("k", 32))})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	a := newActivityHarness(t, func(h *Handler, _ *activityTestStore) {
		h.webhooks = svc
		h.webhookDispatcher = failingNames{}
	})
	if body := a.session("/activity").Body.String(); !strings.Contains(body, `data-activity-note="webhook-names"`) {
		t.Error("failed name resolution is not noted")
	}
}

func TestActivityHiddenWithoutSignIn(t *testing.T) {
	noAuth, _ := auth.New(auth.Config{NoAuth: true})
	h := &Handler{auth: noAuth}
	for _, p := range h.palettePages() {
		if p.Label == "Activity" {
			t.Error("palette offers Activity without sign-in")
		}
	}
	a := newActivityHarness(t, nil)
	found := false
	for _, p := range a.handler.palettePages() {
		found = found || p.Label == "Activity"
	}
	if !found {
		t.Error("palette lacks Activity with sign-in")
	}
	// Session is checked before the ID shape: an anonymous caller learns nothing.
	if w := a.get("/activity/not-an-id", nil); w.Code == http.StatusNotFound {
		t.Errorf("anonymous bad ID got %d; the session check must come first", w.Code)
	}
	if w := a.session("/activity/not-an-id"); w.Code != http.StatusNotFound {
		t.Errorf("signed-in bad ID got %d", w.Code)
	}
}
