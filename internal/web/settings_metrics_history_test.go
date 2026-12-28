package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/metricshistory"
	"github.com/umayr/brine/internal/testutil"
)

// The clear is owner-only and CSRF checked. It shows the rows it would delete,
// deletes exactly the reviewed rows, keeps recording, and reports failure as
// failure. History off is a 404.
func TestMetricsHistoryClearIsOwnerOnlyCSRFCheckedAndExact(t *testing.T) {
	t.Parallel()
	const password, apiToken = "test-only-password", "test-only-token"
	const hostA, hostB = "aa00aa00aa00aa00", "bb00bb00bb00bb00"
	authn := testutil.Auth(t, auth.Config{User: "admin", Password: password, APIToken: apiToken})
	noAuth := testutil.Auth(t, auth.Config{NoAuth: true})
	store, err := metricshistory.Open(filepath.Join(t.TempDir(), metricshistory.FileName), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	now := time.Now().UTC()
	old, recent := now.AddDate(0, 0, -100), now.Add(-time.Hour)
	cpu := 0.5
	for i := range 3 {
		store.Record(hostA, metricshistory.Sample{At: old.Add(time.Duration(i) * time.Minute), CPU: &cpu})
	}
	store.Record(hostA, metricshistory.Sample{At: recent, CPU: &cpu})
	for i := range 2 {
		store.Record(hostB, metricshistory.Sample{At: old.Add(time.Duration(i) * time.Minute), CPU: &cpu})
	}

	mount := func(a *auth.Authenticator, history metricshistory.History) *chi.Mux {
		r := chi.NewRouter()
		r.Use(a.Middleware)
		r.Post("/login", a.HandleLogin)
		r.Get("/test/csrf", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Test-CSRF", a.CSRFFor(r))
		})
		newHandler(t, Deps{Auth: a, History: history, Timeouts: httpx.Timeouts{Default: 5 * time.Second}}).Mount(r)
		return r
	}
	router := mount(authn, store)
	do := func(h http.Handler, method, path string, form url.Values, cookie *http.Cookie, csrf string) *httptest.ResponseRecorder {
		t.Helper()
		var body *strings.Reader
		if form != nil {
			if csrf != "" {
				form.Set("_csrf", csrf)
			}
			body = strings.NewReader(form.Encode())
		} else {
			body = strings.NewReader("")
		}
		r := httptest.NewRequest(method, "http://localhost"+path, body)
		if form != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	login := do(router, http.MethodPost, "/login", url.Values{"user": {"admin"}, "password": {password}}, nil, "")
	cookies := login.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != auth.SessionCookie {
		t.Fatalf("login: status %d", login.Code)
	}
	session := cookies[0]
	csrfResp := do(router, http.MethodGet, "/test/csrf", nil, session, "")
	csrf := csrfResp.Header().Get("X-Test-CSRF")
	if csrf == "" {
		t.Fatal("no CSRF token")
	}

	// The review counts exactly the old rows of the chosen host.
	review := do(router, http.MethodGet, "/settings/metrics-history/clear?host="+hostA+"&days=30", nil, session, "")
	if review.Code != http.StatusOK || !strings.Contains(review.Body.String(), `id="metrics-history-clear-samples">3<`) {
		t.Fatalf("review: %d %s", review.Code, review.Body.String())
	}
	settings := do(router, http.MethodGet, "/settings/metrics-history", nil, session, "")
	if settings.Code != http.StatusOK || !strings.Contains(settings.Body.String(), `name="days"`) {
		t.Fatalf("settings does not offer a clear: %d", settings.Code)
	}

	// Refusals, each leaving the rows as they were.
	before := strconv.FormatInt(now.AddDate(0, 0, -30).Unix(), 10)
	clearForm := func() url.Values {
		return url.Values{"host": {hostA}, "days": {"30"}, "before": {before}}
	}
	if w := do(router, http.MethodGet, "/settings/metrics-history/clear?host="+hostA+"&days=30", nil, nil, ""); w.Code != http.StatusFound && w.Code != http.StatusUnauthorized {
		t.Errorf("anonymous review: %d", w.Code)
	}
	if w := do(router, http.MethodPost, "/settings/metrics-history/clear", clearForm(), session, ""); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "CSRF") {
		t.Errorf("missing CSRF: %d %s", w.Code, w.Body.String())
	}
	if w := do(router, http.MethodPost, "/settings/metrics-history/clear", clearForm(), session, "wrong-"+csrf); w.Code != http.StatusForbidden {
		t.Errorf("mismatched CSRF: %d", w.Code)
	}
	// A session that is not the owner's, here a machine with no sign-in, is refused.
	nonOwner := mount(noAuth, store)
	if w := do(nonOwner, http.MethodGet, "/settings/metrics-history/clear?host="+hostA+"&days=30", nil, nil, ""); w.Code != http.StatusForbidden {
		t.Errorf("non-owner review: %d", w.Code)
	}
	if w := do(nonOwner, http.MethodPost, "/settings/metrics-history/clear", clearForm(), nil, ""); w.Code != http.StatusForbidden {
		t.Errorf("non-owner clear: %d", w.Code)
	}
	bad := clearForm()
	bad.Set("before", strconv.FormatInt(now.Add(time.Hour).Unix(), 10))
	if w := do(router, http.MethodPost, "/settings/metrics-history/clear", bad, session, csrf); w.Code != http.StatusBadRequest {
		t.Errorf("a cutoff in the future: %d", w.Code)
	}
	newer := clearForm()
	newer.Set("before", strconv.FormatInt(now.Add(-time.Hour).Unix(), 10))
	if w := do(router, http.MethodPost, "/settings/metrics-history/clear", newer, session, csrf); w.Code != http.StatusBadRequest {
		t.Errorf("a cutoff newer than the age: %d", w.Code)
	}
	nameless := clearForm()
	nameless.Del("host")
	if w := do(router, http.MethodPost, "/settings/metrics-history/clear", nameless, session, csrf); w.Code != http.StatusBadRequest {
		t.Errorf("no host: %d", w.Code)
	}
	unknown := clearForm()
	unknown.Set("host", "dd00dd00dd00dd00")
	if w := do(router, http.MethodPost, "/settings/metrics-history/clear", unknown, session, csrf); w.Code != http.StatusBadRequest {
		t.Errorf("a host with no history: %d", w.Code)
	}
	if n, _ := store.Preview(t.Context(), hostA, now.AddDate(0, 0, -30)); n.Samples != 3 {
		t.Fatalf("a refused clear deleted rows: %d left", n.Samples)
	}

	// A valid clear with CSRF deletes the reviewed rows of that host only.
	done := do(router, http.MethodPost, "/settings/metrics-history/clear", clearForm(), session, csrf)
	if done.Code != http.StatusOK || !strings.Contains(done.Body.String(), "History cleared") || !strings.Contains(done.Body.String(), "Deleted 3 samples") {
		t.Fatalf("clear: %d %s", done.Code, done.Body.String())
	}
	if n, _ := store.Preview(t.Context(), hostA, now.AddDate(0, 0, -30)); n.Samples != 0 {
		t.Fatalf("host A's old rows left: %d", n.Samples)
	}
	if n, _ := store.Preview(t.Context(), hostB, now.AddDate(0, 0, -30)); n.Samples != 2 {
		t.Fatalf("host B lost rows: %d left", n.Samples)
	}
	if n, _ := store.Preview(t.Context(), hostA, now); n.Samples != 1 {
		t.Fatalf("host A's recent row was deleted: %d", n.Samples)
	}
	// Recording goes on after the clear.
	store.Record(hostA, metricshistory.Sample{At: now, CPU: &cpu})
	if !store.Status().Recording {
		t.Fatalf("recording stopped after a clear: %s", store.Status().Reason)
	}

	// How long it is kept: refusals first, then a save that deletes what is older.
	const keep = "/settings/metrics-history/keep"
	for name, w := range map[string]*httptest.ResponseRecorder{
		"signed out": do(router, http.MethodPost, keep, url.Values{"days": {"30"}}, nil, ""),
		"no CSRF":    do(router, http.MethodPost, keep, url.Values{"days": {"30"}}, session, ""),
		"non-owner":  do(nonOwner, http.MethodPost, keep, url.Values{"days": {"30"}}, nil, ""),
		"no days":    do(router, http.MethodPost, keep, url.Values{}, session, csrf),
		"zero":       do(router, http.MethodPost, keep, url.Values{"days": {"0"}}, session, csrf),
		"too many":   do(router, http.MethodPost, keep, url.Values{"days": {"99999"}}, session, csrf),
		"no number":  do(router, http.MethodPost, keep, url.Values{"days": {"many"}}, session, csrf),
	} {
		if w.Code < 400 && w.Code != http.StatusFound {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if n, _ := store.Preview(t.Context(), hostB, now); n.Samples != 2 || store.Status().KeepDays != metricshistory.DefaultKeepDays {
		t.Fatalf("a refused save changed the history: %d left, %+v", n.Samples, store.Status())
	}
	if page := do(router, http.MethodGet, "/settings/metrics-history", nil, session, ""); !strings.Contains(page.Body.String(), `value="90" aria-describedby`) {
		t.Fatalf("the page does not show the default: %d %s", page.Code, page.Body.String())
	}
	kept := do(router, http.MethodPost, keep, url.Values{"days": {"30"}}, session, csrf)
	if kept.Code != http.StatusOK || !strings.Contains(kept.Body.String(), "Deleted 2 samples older than 30 days") || !strings.Contains(kept.Body.String(), `value="30" aria-describedby`) {
		t.Fatalf("keep: %d %s", kept.Code, kept.Body.String())
	}
	if kept := do(router, http.MethodPost, keep, url.Values{"days": {""}}, session, csrf); kept.Code != http.StatusOK || store.Status().KeepDays != 0 {
		t.Fatalf("keep everything: %d, %+v", kept.Code, store.Status())
	}

	// History off: nothing to clear, so 404 for both steps.
	off := mount(authn, nil)
	if w := do(off, http.MethodGet, "/settings/metrics-history/clear?host="+hostA+"&days=30", nil, session, ""); w.Code != http.StatusNotFound {
		t.Errorf("history off review: %d", w.Code)
	}
	if w := do(off, http.MethodPost, "/settings/metrics-history/clear", clearForm(), session, csrf); w.Code != http.StatusNotFound {
		t.Errorf("history off clear: %d", w.Code)
	}

	// A history that could not open reports the failure as a failure.
	failed := mount(authn, metricshistory.Failed{Path: "/synthetic/metrics-history.db", Reason: "Recording never began."})
	if w := do(failed, http.MethodPost, "/settings/metrics-history/clear", clearForm(), session, csrf); w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "/synthetic") {
		t.Errorf("failed history clear: %d %s", w.Code, w.Body.String())
	}
}
