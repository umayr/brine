package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/httpx"
)

const auditTestToken = "synthetic-audit-page-token"

func auditPageRouter(t *testing.T, store *audit.Store, noAuth bool) http.Handler {
	t.Helper()
	authn, err := auth.New(auth.Config{User: "admin", Password: "test-only-password", APIToken: auditTestToken, NoAuth: noAuth})
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{auth: authn}
	h.EnableAudit(store)
	router := chi.NewRouter()
	router.Use(authn.Middleware)
	Mount(router, h, httpx.Timeouts{Default: time.Second})
	return router
}

func auditGet(router http.Handler, path string, token bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token {
		req.Header.Set("Authorization", "Bearer "+auditTestToken)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func seededAudit(t *testing.T, n int, max int64) *audit.Store {
	t.Helper()
	store := audit.Open(t.TempDir(), max)
	for i := 0; i < n; i++ {
		store.Record(audit.Entry{Time: time.Now().Add(-time.Duration(i) * time.Minute), Actor: "admin", Via: "cookie", Action: "stack.deploy", Object: "web", Result: audit.ResultAccepted, Status: 200, Remote: "192.0.2.1"})
	}
	store.Record(audit.Entry{Time: time.Now(), Actor: audit.Anonymous, Action: "auth.login", Result: audit.ResultRefused, Status: 401})
	return store
}

func TestAuditPageDeniesEveryoneButTheOwner(t *testing.T) {
	store := seededAudit(t, 2, 0)
	router := auditPageRouter(t, store, false)
	for _, path := range []string{"/settings/audit", "/settings/audit/export"} {
		if w := auditGet(router, path, false); w.Code == http.StatusOK || strings.Contains(w.Body.String(), "stack.deploy") {
			t.Errorf("%s: unauthenticated request served: %d", path, w.Code)
		}
		if w := auditGet(router, path, true); w.Code != http.StatusOK {
			t.Errorf("%s: owner refused: %d", path, w.Code)
		}
	}
	// Development mode without authentication is not an administrator.
	devRouter := auditPageRouter(t, store, true)
	for _, path := range []string{"/settings/audit", "/settings/audit/export"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "127.0.0.1:8080"
		w := httptest.NewRecorder()
		devRouter.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized || strings.Contains(w.Body.String(), "stack.deploy") {
			t.Errorf("%s: no-auth mode: %d", path, w.Code)
		}
	}
}

func TestAuditPageRendersRowsFilterAndExport(t *testing.T) {
	router := auditPageRouter(t, seededAudit(t, 3, 0), false)
	body := auditGet(router, "/settings/audit", true).Body.String()
	for _, want := range []string{"Audit log", `data-filter`, `data-filter-rows="#audit-body"`, "stack.deploy", "auth.login", "Refused", "Accepted", `<time data-relative`, `class="exact-time"`, "/settings/audit/export", `aria-current="page">Audit log`} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	// Newest first: the login row is recorded last.
	if strings.Index(body, "auth.login") > strings.Index(body, "stack.deploy") {
		t.Error("rows are not newest first")
	}
	filtered := auditGet(router, "/settings/audit?q=auth.login", true).Body.String()
	if strings.Contains(filtered, "stack.deploy") || !strings.Contains(filtered, "auth.login") {
		t.Error("server-side filter ignored")
	}
	export := auditGet(router, "/settings/audit/export", true)
	if !strings.HasPrefix(export.Header().Get("Content-Type"), "application/x-ndjson") || !strings.Contains(export.Header().Get("Content-Disposition"), "attachment") || strings.Count(export.Body.String(), "\n") != 4 {
		t.Errorf("export: %v %q", export.Header(), export.Body.String())
	}
}

func TestAuditPagePaginates(t *testing.T) {
	store := audit.Open(t.TempDir(), audit.MaxMaxBytes)
	for i := 0; i < auditPageSize+5; i++ {
		store.Record(audit.Entry{Time: time.Now(), Actor: "admin", Action: "stack.stop", Object: "web", Result: audit.ResultAccepted, Status: 200})
	}
	router := auditPageRouter(t, store, false)
	first := auditGet(router, "/settings/audit", true).Body.String()
	if strings.Count(first, "<tr class=\"ui-row\"") != auditPageSize || !strings.Contains(first, "page=2") {
		t.Errorf("first page rows %d", strings.Count(first, "<tr class=\"ui-row\""))
	}
	second := auditGet(router, "/settings/audit?page=2", true).Body.String()
	if strings.Count(second, "<tr class=\"ui-row\"") != 5 || strings.Contains(second, "rel=\"next\"") {
		t.Errorf("second page rows %d", strings.Count(second, "<tr class=\"ui-row\""))
	}
}

func TestAuditPageStates(t *testing.T) {
	// Near full: warning with the percentage, rows still shown.
	near := audit.Open(t.TempDir(), audit.MinMaxBytes)
	for near.Status().State != audit.StateNearFull {
		near.Record(audit.Entry{Time: time.Now(), Actor: "admin", Action: "stack.stop", Result: audit.ResultAccepted, Status: 200})
	}
	body := auditGet(auditPageRouter(t, near, false), "/settings/audit", true).Body.String()
	if !strings.Contains(body, "Audit log nearly full") || !strings.Contains(body, "stack.stop") {
		t.Error("near-full state not shown")
	}
	// Full: recording stopped.
	for near.Status().State != audit.StateFull {
		near.Record(audit.Entry{Time: time.Now(), Actor: "admin", Action: "stack.stop", Result: audit.ResultAccepted, Status: 200})
	}
	body = auditGet(auditPageRouter(t, near, false), "/settings/audit", true).Body.String()
	if !strings.Contains(body, "Audit log full") {
		t.Error("full state not shown")
	}
	// Unavailable is never shown as an empty log, and export refuses.
	broken := audit.Open(t.TempDir(), 0)
	if err := os.WriteFile(broken.Path(), []byte("garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	router := auditPageRouter(t, broken, false)
	w := auditGet(router, "/settings/audit", true)
	body = w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, "Audit log unavailable") || strings.Contains(body, "No requests have been recorded") || strings.Contains(body, "<table") {
		t.Errorf("unavailable page: %d", w.Code)
	}
	if w := auditGet(router, "/settings/audit/export", true); w.Code != http.StatusServiceUnavailable || w.Body.Len() > 100 {
		t.Errorf("export of an unavailable log: %d", w.Code)
	}
	// An empty, healthy log says so.
	empty := auditGet(auditPageRouter(t, audit.Open(t.TempDir(), 0), false), "/settings/audit", true).Body.String()
	if !strings.Contains(empty, "No requests have been recorded yet") {
		t.Error("empty state missing: " + empty[strings.Index(empty, "Audit log</h2>"):][:1500])
	}
}

func TestAuditPageIsInThePalette(t *testing.T) {
	for _, p := range (&Handler{}).palettePages() {
		if p.Href == "/settings/audit" && p.Label == "Audit log" && p.Group == "Settings" {
			return
		}
	}
	t.Error("Audit log missing from the command palette")
}

// The page shows each entry's host and stack, a deploy's revision under its
// stack (short, with the whole one on hover), and options as tags by the action.
func TestAuditPageShowsHostStackRevisionAndOptions(t *testing.T) {
	store := audit.Open(t.TempDir(), 1<<20)
	revision := "sha256:" + strings.Repeat("ab", 32)
	store.Record(audit.Entry{Time: time.Now(), Actor: "admin", Via: "bearer", Action: "container.stop", Object: "h1/abc", Host: "h1", Options: []string{"emergency"}, Result: audit.ResultAccepted, Status: 200})
	store.Record(audit.Entry{Time: time.Now(), Actor: "admin", Via: "cookie", Action: "stack.deploy", Object: "web", Host: "local", Stack: "web", Revision: revision, Result: audit.ResultAccepted, Status: 200})
	body := auditGet(auditPageRouter(t, store, false), "/settings/audit", true).Body.String()
	for _, want := range []string{
		`<th scope="col">Host</th><th scope="col">Stack</th>`,
		`container.stop <span class="ui-badge ui-badge-warn ui-badge-plain">emergency</span>`,
		`<td data-l="Host"><bdi class="audit-host">h1</bdi></td>`, `<td data-l="Host"><bdi class="audit-host">local</bdi></td>`,
		`<bdi>web</bdi><div class="ui-cell-sub ui-mono" title="` + revision + `">abababababab</div>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	// The filter finds an entry by its host or stack.
	if got := auditGet(auditPageRouter(t, store, false), "/settings/audit?q=h1", true).Body.String(); !strings.Contains(got, "container.stop") || strings.Contains(got, "stack.deploy") {
		t.Error("the filter does not search the host")
	}
}
