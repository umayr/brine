package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/localattempts"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

var activityNow = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

func hexOf(c string, n int) string { return strings.Repeat(c, n) }

func attemptRow(stack, id, action, actor string, state localattempts.State, ago time.Duration) stackAttempt {
	started := activityNow.Add(-ago)
	r := localattempts.Record{ID: id, State: state, StartedAt: started, Input: localattempts.Input{Stack: stack, Action: action, Actor: actor, TargetDigest: hexOf("a", 64), SourceRevision: hexOf("5", 64)}}
	if state != localattempts.Pending {
		r.FinishedAt = started.Add(time.Second)
	}
	return stackAttempt{Stack: stack, Record: r}
}

func TestActivityAttemptRecordsOutcomes(t *testing.T) {
	rows := []stackAttempt{
		attemptRow("a", hexOf("1", 32), "deploy", "admin", localattempts.ReturnedOK, time.Hour),
		attemptRow("a", hexOf("2", 32), "deploy", "admin", localattempts.ReturnedError, 2*time.Hour),
		attemptRow("a", hexOf("3", 32), "start", "admin", localattempts.Unknown, 3*time.Hour),
		attemptRow("a", hexOf("4", 32), "stop", "admin", localattempts.Pending, 10*time.Second),
		attemptRow("a", hexOf("5", 32), "stop", "admin", localattempts.Pending, 2*time.Hour),
		attemptRow("a", hexOf("6", 32), "restart", "webhook", localattempts.ReturnedOK, 4*time.Hour),
	}
	got := attemptRecords(rows, activityNow, 15*time.Minute)
	want := []string{outSucceeded, outFailed, outUnknown, outPending, outUnknown, outSucceeded}
	for i, w := range want {
		if got[i].Outcome != w {
			t.Errorf("row %d outcome %q, want %q", i, got[i].Outcome, w)
		}
	}
	if got[0].Source != "UI / API" || got[5].Source != "Webhook" {
		t.Errorf("sources %q %q", got[0].Source, got[5].Source)
	}
	if got[0].Target != "Local" || got[0].Actor != "admin" || got[0].When.IsZero() {
		t.Errorf("row %+v", got[0])
	}
	found := false
	for _, f := range got[0].Fields {
		if f.Label == "Attempted source revision" && f.Value == hexOf("5", 64) {
			found = true
		}
	}
	if !found {
		t.Error("source revision missing from recorded fields")
	}
	if !validActivityID(got[0].ID) || !strings.HasPrefix(got[0].ID, "a-") {
		t.Errorf("id %q", got[0].ID)
	}
}

func TestActivityManualRecordsNeverInferResult(t *testing.T) {
	rows := []store.ManualDeploymentIntent{
		{Host: "alpha", Stack: "s1", Mode: "create", Request: hexOf("1", 16), Journal: hexOf("2", 16), Resolved: true},
		{Host: "alpha", Stack: "s2", Mode: store.ManualPreparedUpdate, Request: hexOf("3", 16), Journal: hexOf("4", 16)},
		{Host: "alpha", Stack: "s3", Mode: "stop", Request: hexOf("5", 16), Journal: hexOf("6", 16)},
	}
	got := manualRecords(rows, true)
	if len(got) != 3 || got[0].Stack != "s3" || got[2].Stack != "s1" {
		t.Fatalf("expected newest appended first, got %+v", got)
	}
	for _, r := range got {
		if r.Outcome != outUnknown {
			t.Errorf("%s outcome %q: a stored intent carries no result", r.Stack, r.Outcome)
		}
		if !r.When.IsZero() {
			t.Errorf("%s was given a time the ledger does not store", r.Stack)
		}
		if len(r.Links) == 0 || !strings.HasPrefix(r.Links[0].Href, "/remote/deployment?") || !strings.Contains(r.Links[0].Href, "id="+r.Fields[0].Value) {
			t.Errorf("%s links %+v", r.Stack, r.Links)
		}
	}
	if got[1].Action != "update (prepared)" || !strings.Contains(got[1].Note, "Unresolved") || !strings.Contains(got[0].Note, "Unresolved") {
		t.Errorf("notes %q %q", got[1].Note, got[2].Note)
	}
	if !strings.Contains(got[2].Note, "did not store") {
		t.Errorf("resolved note %q", got[2].Note)
	}
	if noRemote := manualRecords(rows, false); strings.Contains(noRemote[0].Links[0].Href, "/remote/") {
		t.Error("remote link offered with remote targets off")
	}
}

func TestActivityGitRecordsPhases(t *testing.T) {
	policy := func(name, phase, reason string) *store.Stack {
		return &store.Stack{Name: name, RemoteGit: &store.RemoteGitPolicy{Host: "alpha", Target: hexOf("a", 32), Source: hexOf("b", 32), Commit: hexOf("c", 20), Seen: hexOf("c", 20), Request: map[bool]string{true: hexOf("d", 16)}[phase == "pending"], Phase: phase, Reason: reason}}
	}
	stacks := []*store.Stack{
		policy("ok", "succeeded", ""), policy("run", "pending", "running"), policy("unk", "pending", "unknown"),
		policy("fail", "blocked", "failed"), policy("ref", "blocked", "not-admitted"), policy("cap", "blocked", "journal-capacity"),
		policy("ready", "ready", ""), policy("off", "disabled", ""),
		{Name: "plain"}, {Name: "nocommit", RemoteGit: &store.RemoteGitPolicy{Phase: "ready"}},
	}
	got := map[string]activityRecord{}
	for _, r := range gitRecords(stacks, true) {
		got[r.Stack] = r
	}
	want := map[string]string{"ok": outSucceeded, "run": outPending, "unk": outUnknown, "fail": outFailed, "ref": outRefused, "cap": outRefused}
	if len(got) != len(want) {
		t.Fatalf("got %d records, want %d (ready, disabled and unconfigured stacks have no attempt)", len(got), len(want))
	}
	for stack, outcome := range want {
		if got[stack].Outcome != outcome {
			t.Errorf("%s outcome %q, want %q", stack, got[stack].Outcome, outcome)
		}
		if !got[stack].When.IsZero() || got[stack].Source != "Git auto-deploy" {
			t.Errorf("%s record %+v", stack, got[stack])
		}
	}
	if links := got["unk"].Links; len(links) == 0 || !strings.Contains(links[0].Href, "id="+hexOf("d", 16)) {
		t.Errorf("pending request has no status link: %+v", links)
	}
	if links := got["ok"].Links; strings.Contains(links[0].Href, "/remote/") {
		t.Errorf("a settled record has no request to look up: %+v", links)
	}
}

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
	remote := req("d", "completed", "success")
	remote.Binding.TargetID = "remote_abc"
	if r := webhookRecords([]webhooks.IncomingRequest{remote}, names)[0]; r.Target != "Remote target" {
		t.Errorf("remote target shown as %q", r.Target)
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
	good := hashID("a", "x")
	if !validActivityID(good) || !validActivityID("w-"+hexOf("0", 32)) {
		t.Fatal("generated IDs must validate")
	}
	for _, bad := range []string{
		"", "a", "a-", "a-" + hexOf("0", 31), "a-" + hexOf("0", 33), "x-" + hexOf("0", 32), "A-" + hexOf("0", 32), "a-" + hexOf("G", 32),
		"a-" + hexOf("0", 32) + "\n", " a-" + hexOf("0", 32), "../a-" + hexOf("0", 32), "a-" + hexOf("0", 30) + "..", "a-" + hexOf("0", 30) + "%2e", "a_" + hexOf("0", 32),
	} {
		if validActivityID(bad) {
			t.Errorf("%q must not validate", bad)
		}
	}
}

// activityTestStore wraps a real store so the request ledger and stack list can be
// made unreadable or filled with known rows.
type activityTestStore struct {
	store.StackStore
	intents             []store.ManualDeploymentIntent
	intentsErr, listErr error
}

func (s activityTestStore) ExistingManualIntents() ([]store.ManualDeploymentIntent, error) {
	return s.intents, s.intentsErr
}
func (s activityTestStore) List() ([]*store.Stack, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	stacks, err := s.StackStore.List()
	for _, st := range stacks {
		if st.Name == "gitty" {
			st.RemoteGit = &store.RemoteGitPolicy{Host: "alpha-box", Target: hexOf("a", 32), Source: hexOf("b", 32), Commit: hexOf("c", 20), Seen: hexOf("c", 20), Request: hexOf("d", 16), Journal: hexOf("e", 16), Phase: "pending", Reason: "unknown"}
		}
	}
	return stacks, err
}

type activityLedgerStub struct {
	rows map[string][]localattempts.Record
	err  error
}

func (l activityLedgerStub) List(stack string, _ time.Time) ([]localattempts.Record, error) {
	return l.rows[stack], l.err
}

type activityHarness struct {
	router  *chi.Mux
	cookie  *http.Cookie
	handler *Handler
	token   string
}

func newActivityHarness(t *testing.T, mutate func(*Handler, *activityTestStore)) *activityHarness {
	t.Helper()
	fs, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alpha", "beta", "gitty"} {
		if _, err := fs.Create(name, fmt.Sprintf("config {\n  name = %q\n}\n", name)); err != nil {
			t.Fatal(err)
		}
	}
	const password, token = "test-only-password", "test-only-token"
	authn, err := auth.New(auth.Config{User: "admin", Password: password, APIToken: token})
	if err != nil {
		t.Fatal(err)
	}
	st := &activityTestStore{StackStore: fs, intents: []store.ManualDeploymentIntent{
		{Host: "alpha-box", Target: hexOf("a", 32), Stack: "beta", Mode: "update", Request: hexOf("1", 16), Journal: hexOf("2", 16)},
	}}
	h := &Handler{auth: authn, store: st, remoteEnabled: true}
	h.localAttempts = activityLedgerStub{rows: map[string][]localattempts.Record{"alpha": {
		{ID: hexOf("9", 32), State: localattempts.ReturnedError, StartedAt: time.Now().Add(-time.Hour), FinishedAt: time.Now().Add(-time.Hour + time.Second), Input: localattempts.Input{Stack: "alpha", Actor: "admin", Action: "deploy", TargetDigest: hexOf("a", 64), SourceRevision: hexOf("5", 64)}},
	}}}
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

func TestActivityPageMergesSourcesAndLinksRecovery(t *testing.T) {
	a := newActivityHarness(t, nil)
	w := a.session("/activity")
	body := w.Body.String()
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, body)
	}
	for _, want := range []string{`data-outcome="failed"`, `data-outcome="unknown"`, "Local attempt", "Remote request", "Git auto-deploy (latest attempt)", `data-activity-off="webhooks"`, "alpha-box"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "data-activity-unavailable") {
		t.Error("nothing is unavailable here")
	}
	// The detail page of the remote request links to the existing recovery page and adds no action.
	var id string
	for _, r := range a.handler.readActivity(httptest.NewRequest("GET", "/", nil).Context(), time.Now()).Records {
		if r.Kind == srcManual {
			id = r.ID
		}
	}
	d := a.session("/activity/" + id)
	if d.Code != 200 {
		t.Fatalf("detail status %d", d.Code)
	}
	db := d.Body.String()
	for _, want := range []string{"/remote/deployment?host=alpha-box&amp;id=" + hexOf("1", 16), "Journal ID", hexOf("2", 16), "never authorizes a retry"} {
		if !strings.Contains(db, want) {
			t.Errorf("detail lacks %q", want)
		}
	}
	if strings.Contains(db, `action="/remote`) || strings.Contains(db, "fence-unadmitted") || strings.Contains(db, "check-and-fence") {
		t.Error("detail page must not add a mutation")
	}
}

func TestActivityOffAndUnreadableSourcesAreNotEmpty(t *testing.T) {
	t.Run("history off", func(t *testing.T) {
		a := newActivityHarness(t, func(h *Handler, _ *activityTestStore) { h.localAttempts = nil })
		body := a.session("/activity").Body.String()
		if !strings.Contains(body, "Local attempt history is off") || !strings.Contains(body, `data-activity-off="attempts"`) {
			t.Error("history off is not stated")
		}
		if strings.Contains(body, "No recorded activity") || !strings.Contains(body, "Remote request") {
			t.Error("history off must neither look like no activity nor hide the other sources")
		}
	})
	t.Run("unreadable ledger", func(t *testing.T) {
		a := newActivityHarness(t, func(h *Handler, _ *activityTestStore) {
			h.localAttempts = activityLedgerStub{err: localattempts.ErrUnavailable}
		})
		body := a.session("/activity").Body.String()
		if !strings.Contains(body, `data-activity-unavailable="attempts"`) || !strings.Contains(body, "Local attempts unavailable") {
			t.Error("unreadable ledger is not flagged")
		}
		if !strings.Contains(body, "Remote request") || !strings.Contains(body, "Git auto-deploy (latest attempt)") {
			t.Error("other sources must still render")
		}
	})
	t.Run("everything unreadable is not an empty list", func(t *testing.T) {
		a := newActivityHarness(t, func(h *Handler, s *activityTestStore) {
			h.localAttempts = activityLedgerStub{err: errors.New("x")}
			s.intentsErr = store.ErrManualIntent
			s.listErr = errors.New("x")
		})
		body := a.session("/activity").Body.String()
		for _, key := range []string{"attempts", "manual", "git"} {
			if !strings.Contains(body, `data-activity-unavailable="`+key+`"`) {
				t.Errorf("%s not flagged", key)
			}
		}
		if strings.Contains(body, "No recorded activity") || !strings.Contains(body, "could not be read") {
			t.Error("unreadable sources must not render as empty")
		}
	})
	t.Run("detail of an unreadable source is unavailable, not missing", func(t *testing.T) {
		a := newActivityHarness(t, func(_ *Handler, s *activityTestStore) { s.intentsErr = store.ErrManualIntent })
		w := a.session("/activity/m-" + hexOf("0", 32))
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "not reported as missing") {
			t.Errorf("status %d", w.Code)
		}
		if w := a.session("/activity/a-" + hexOf("0", 32)); w.Code != http.StatusNotFound {
			t.Errorf("a readable source without the record is %d, want 404", w.Code)
		}
	})
}

func TestActivityFiltersAndPagingOverHTTP(t *testing.T) {
	rows := []localattempts.Record{}
	for i := 0; i < 120; i++ {
		rows = append(rows, localattempts.Record{ID: fmt.Sprintf("%032x", i+1), State: localattempts.ReturnedOK, StartedAt: time.Now().Add(-time.Duration(i+1) * time.Minute), FinishedAt: time.Now().Add(-time.Duration(i) * time.Minute), Input: localattempts.Input{Stack: "alpha", Actor: "admin", Action: "restart", TargetDigest: hexOf("a", 64)}})
	}
	a := newActivityHarness(t, func(h *Handler, _ *activityTestStore) {
		h.localAttempts = activityLedgerStub{rows: map[string][]localattempts.Record{"alpha": rows}}
	})
	count := func(body string) int { return strings.Count(body, "data-activity-row") }
	first := a.session("/activity").Body.String()
	if count(first) != activityPageSize || !strings.Contains(first, "Showing 1–50 of 122") || !strings.Contains(first, `rel="next"`) || strings.Contains(first, `rel="prev"`) {
		t.Errorf("first page rows %d", count(first))
	}
	// 120 dated rows, then the undated remote and Git rows land on the last page.
	last := a.session("/activity?page=3").Body.String()
	if count(last) != 22 || !strings.Contains(last, "Time not recorded") || !strings.Contains(last, `rel="prev"`) || strings.Contains(last, `rel="next"`) {
		t.Errorf("last page rows %d", count(last))
	}
	if beyond := a.session("/activity?page=999").Body.String(); count(beyond) != 22 {
		t.Error("an out-of-range page is clamped to the last page")
	}
	if junk := a.session("/activity?page=abc&outcome=bogus").Body.String(); count(junk) != activityPageSize {
		t.Error("junk paging and outcome parameters fall back to defaults")
	}
	if unknown := a.session("/activity?outcome=unknown").Body.String(); count(unknown) != 2 || strings.Contains(unknown, `data-outcome="succeeded"`) {
		t.Errorf("outcome filter matched %d rows", count(unknown))
	}
	if byStack := a.session("/activity?stack=beta").Body.String(); count(byStack) != 1 {
		t.Errorf("stack filter matched %d rows", count(byStack))
	}
	if byTarget := a.session("/activity?target=alpha-box").Body.String(); count(byTarget) != 2 {
		t.Errorf("target filter matched %d rows", count(byTarget))
	}
	if q := a.session("/activity?q=%3Cscript%3E").Body.String(); strings.Contains(q, "<script>alert") || !strings.Contains(q, "No matching activity") {
		t.Error("a hostile query must be escaped and match nothing")
	}
}

func TestActivityDenial(t *testing.T) {
	a := newActivityHarness(t, nil)
	valid := "/activity/" + hashID("a", hexOf("9", 32))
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
		if !strings.Contains(body, `data-activity-unavailable="webhooks"`) || !strings.Contains(body, "Remote request") {
			t.Error("a closed webhook store must be flagged while other sources render")
		}
	})
}

type listAllLedger struct {
	activityLedgerStub
	all   []localattempts.Record
	calls *int
}

func (l listAllLedger) ListAll() ([]localattempts.Record, error) {
	*l.calls++
	return l.all, l.err
}

func TestActivityLoadsLedgerOnceAndKeepsRegistrationBoundary(t *testing.T) {
	a := newActivityHarness(t, nil)
	stacks, err := a.handler.store.List()
	if err != nil {
		t.Fatal(err)
	}
	var alpha *store.Stack
	for _, st := range stacks {
		if st.Name == "alpha" {
			alpha = st
		}
	}
	rec := func(id string, registered time.Time) localattempts.Record {
		return localattempts.Record{ID: id, State: localattempts.ReturnedOK, StartedAt: time.Now().Add(-time.Hour), FinishedAt: time.Now(), Input: localattempts.Input{Stack: "alpha", Actor: "admin", Action: "deploy", TargetDigest: hexOf("a", 64), RegisteredAt: registered}}
	}
	calls := 0
	a.handler.localAttempts = listAllLedger{all: []localattempts.Record{
		rec(hexOf("1", 32), alpha.CreatedAt.UTC()),
		rec(hexOf("2", 32), alpha.CreatedAt.UTC().Add(-48*time.Hour)), // an earlier stack of the same name
		{ID: hexOf("3", 32), Input: localattempts.Input{Stack: "gone", RegisteredAt: alpha.CreatedAt.UTC()}, State: localattempts.Unknown, StartedAt: time.Now(), FinishedAt: time.Now()},
	}, calls: &calls}
	snap := a.handler.readActivity(httptest.NewRequest("GET", "/", nil).Context(), time.Now())
	n := 0
	for _, r := range snap.Records {
		if r.Kind == srcAttempts {
			n++
		}
	}
	if calls != 1 || n != 1 {
		t.Fatalf("ledger loads %d (want 1), attempt rows %d (want 1: no inherited or orphan rows)", calls, n)
	}
}

func TestActivityCrossLinksWebhookAttemptsWithoutGuessingAMerge(t *testing.T) {
	req := webhooks.IncomingRequest{ID: "req_x", TriggerID: "trg_1", Status: "completed", Outcome: "success", CreatedAt: activityNow, UpdatedAt: activityNow.Add(5 * time.Second),
		Binding: webhooks.Trigger{Name: "n", StackID: "s_1", TargetID: "t_local", Action: "deploy"}}
	web := webhookRecords([]webhooks.IncomingRequest{req}, activityNames{Stacks: map[string]string{"s_1": "alpha"}, LocalTarget: "t_local"})
	row := attemptRow("alpha", hexOf("1", 32), "deploy", "webhook", localattempts.ReturnedOK, -2*time.Second)
	other := attemptRow("alpha", hexOf("2", 32), "deploy", "admin", localattempts.ReturnedOK, -2*time.Second)
	early := attemptRow("alpha", hexOf("3", 32), "deploy", "webhook", localattempts.ReturnedOK, time.Hour)
	recs := mergeActivity(attemptRecords([]stackAttempt{row, other, early}, activityNow, time.Hour), web)
	crossLinkWebhookAttempts(recs)
	if len(recs) != 4 {
		t.Fatalf("rows were merged or dropped: %d", len(recs))
	}
	byID := map[string]activityRecord{}
	for _, r := range recs {
		byID[r.ID] = r
	}
	a, w := byID[hashID("a", hexOf("1", 32))], byID[hashID("w", "req_x")]
	if a.RecordKind != "Local attempt (webhook)" {
		t.Errorf("attempt %+v", a)
	}
	foundA, foundW := false, false
	for _, l := range a.Links {
		foundA = foundA || l.Href == "/activity/"+w.ID
	}
	for _, l := range w.Links {
		foundW = foundW || l.Href == "/activity/"+a.ID
	}
	if !foundA || !foundW {
		t.Errorf("links not both ways: %v %v", a.Links, w.Links)
	}
	for _, r := range recs {
		if r.Source != "Webhook" && strings.Contains(fmt.Sprint(r.Links), "Possible") {
			t.Errorf("an operator attempt was linked to a webhook request: %+v", r)
		}
	}
	if early := byID[hashID("a", hexOf("3", 32))]; strings.Contains(fmt.Sprint(early.Links), "Possible webhook request") {
		t.Errorf("an attempt that began before the request was linked")
	}
}

func TestActivityWordingDoesNotOverclaim(t *testing.T) {
	a := attemptRecords([]stackAttempt{attemptRow("a", hexOf("1", 32), "deploy", "admin", localattempts.ReturnedOK, time.Hour)}, activityNow, time.Hour)[0]
	if a.Label != "Returned OK" {
		t.Errorf("ledger label %q", a.Label)
	}
	req := webhooks.IncomingRequest{ID: "r", Status: "completed", Outcome: "success", Binding: webhooks.Trigger{Name: "n"}}
	if w := webhookRecords([]webhooks.IncomingRequest{req}, activityNames{})[0]; w.Label != "Reported success" || w.Target != "Unknown target" {
		t.Errorf("webhook %q target %q", w.Label, w.Target)
	}
	policy := func(phase, reason string) activityRecord {
		return gitRecords([]*store.Stack{{Name: "g", RemoteGit: &store.RemoteGitPolicy{Host: "h", Commit: hexOf("c", 20), Phase: phase, Reason: reason}}}, false)[0]
	}
	if g := policy("succeeded", ""); g.Label != "Succeeded" || g.RecordKind != "Git auto-deploy (latest attempt)" {
		t.Errorf("git %+v", g)
	}
	if g := policy("pending", "running"); g.Label != "In progress (as last seen)" {
		t.Errorf("git running label %q", g.Label)
	}
	remote := webhooks.IncomingRequest{ID: "q", Status: "completed", Binding: webhooks.Trigger{TargetID: "remote_" + hexOf("a", 64)}}
	if w := webhookRecords([]webhooks.IncomingRequest{remote}, activityNames{RemoteHosts: map[string]string{hexOf("a", 64): "alpha-box"}})[0]; w.Target != "alpha-box" {
		t.Errorf("remote host not resolved from recorded fingerprint: %q", w.Target)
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

func TestActivityBusyLedgerAndNameFailure(t *testing.T) {
	svc, err := webhooks.Open(webhooks.Config{Directory: t.TempDir() + "/hooks", EncryptionKey: []byte(strings.Repeat("k", 32))})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	a := newActivityHarness(t, func(h *Handler, s *activityTestStore) {
		s.intentsErr = store.ErrManualBusy
		h.webhooks = svc
		h.webhookDispatcher = failingNames{}
	})
	body := a.session("/activity").Body.String()
	if !strings.Contains(body, `data-activity-busy="manual"`) || strings.Contains(body, `data-activity-unavailable="manual"`) || !strings.Contains(body, "busy, try again") {
		t.Error("a busy ledger must read as busy, not unavailable")
	}
	if !strings.Contains(body, `data-activity-note="webhook-names"`) {
		t.Error("failed name resolution is not noted")
	}
	w := a.session("/activity/m-" + hexOf("0", 32))
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Errorf("busy detail %d", w.Code)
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

func TestActivityAttemptShowsReportedOperationEvidence(t *testing.T) {
	id := "op_0123456789abcdef0123456789abcdef"
	row := attemptRow("a", hexOf("1", 32), "deploy", "admin", localattempts.ReturnedError, time.Hour)
	row.Record.Operation = &localattempts.Operation{ID: id, Outcome: "failed", Effects: "partial"}
	got := attemptRecords([]stackAttempt{row}, activityNow, 15*time.Minute)[0]
	if got.Outcome != outFailed || !strings.Contains(got.Note, "some changes were applied") {
		t.Errorf("partial effects not stated: %q %q", got.Outcome, got.Note)
	}
	fields := map[string]string{}
	for _, f := range got.Fields {
		fields[f.Label] = f.Value
	}
	if fields["Dill outcome"] != "failed" || fields["Dill effects"] != "partial" || fields["Dill operation ID"] != id {
		t.Errorf("reported values not kept verbatim: %v", fields)
	}
	// An attempt without a result carries no Dill fields.
	plain := attemptRecords([]stackAttempt{attemptRow("a", hexOf("2", 32), "deploy", "admin", localattempts.ReturnedOK, time.Hour)}, activityNow, 15*time.Minute)[0]
	for _, f := range plain.Fields {
		if strings.HasPrefix(f.Label, "Dill ") {
			t.Errorf("unexpected %q", f.Label)
		}
	}
}

func TestActivityRefusedManualRequestIsNotUnknown(t *testing.T) {
	rows := []store.ManualDeploymentIntent{{Host: "alpha", Stack: "s1", Mode: "stop", Request: hexOf("1", 16), Journal: hexOf("2", 16), Resolved: true, Refusal: "STALE_REVIEW"}}
	got := manualRecords(rows, true)
	if got[0].Outcome != outRefused || !strings.Contains(got[0].Note, "Refused, nothing started") {
		t.Fatalf("refusal shown as %q: %q", got[0].Outcome, got[0].Note)
	}
	for _, l := range got[0].Links {
		if strings.HasPrefix(l.Href, "/remote/deployment") {
			t.Fatal("status link offered for an ID Dill never recorded")
		}
	}
}
