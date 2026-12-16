package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
)

const auditToken = "synthetic-audit-token"

func auditServer(t *testing.T) *Server {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.BackupDir = t.TempDir()
	st, err := store.NewFSStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	authn, err := auth.New(auth.Config{User: "admin", Password: "synthetic-password", APIToken: auditToken})
	if err != nil {
		t.Fatal(err)
	}
	return New(cfg, agent.NewLocalAgent(nil, dill.New("dill")), st, nil, nil, authn)
}

// literalRoutes are audited by literal path because they are served before chi routing.
func literalRoute(key string) bool {
	return strings.Contains(key, " /remote/") || strings.HasSuffix(key, " /member/recovery")
}

// A new state-changing route that is not in the audit table must fail here, so
// auditing cannot be skipped by accident.
func TestEveryMutatingRouteIsAudited(t *testing.T) {
	s := auditServer(t)
	seen := map[string]bool{}
	err := chi.Walk(s.router.(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		switch method {
		case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodConnect, http.MethodTrace:
			return nil
		}
		key := method + " " + strings.TrimSuffix(route, "/")
		seen[key] = true
		if strings.HasPrefix(route, "/static/") {
			return nil // static assets are not audited
		}
		if _, ok := audit.Routes[key]; !ok {
			t.Errorf("state-changing route %q has no entry in audit.Routes", key)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Entries for routes that no longer exist are stale.
	for key := range audit.Routes {
		if !seen[key] && !literalRoute(key) && key != "POST /web/containers/{id}/console" && !strings.HasPrefix(key, "POST /login") && !strings.HasPrefix(key, "POST /logout") &&
			!strings.HasPrefix(key, "POST /recover-member") && !strings.HasPrefix(key, "POST /accept-invitation") {
			t.Errorf("audit.Routes entry %q matches no registered route", key)
		}
	}
}

func request(s *Server, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "192.0.2.7:4242"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	return w
}

func auditFile(t *testing.T, s *Server) string {
	t.Helper()
	b, err := os.ReadFile(s.audit.Path())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAuditRecordsRefusalsAndNeverSecrets(t *testing.T) {
	s := auditServer(t)
	const secret = "synthetic-secret-value-123"
	// Unauthenticated, bad token, and an authenticated request carrying secrets.
	request(s, http.MethodPost, "/api/stacks/web/up?token="+secret, `{"password":"`+secret+`"}`, nil)
	request(s, http.MethodDelete, "/api/stacks/web", secret, map[string]string{"Authorization": "Bearer wrong-" + secret})
	request(s, http.MethodPost, "/api/stacks/web/stop", `{"value":"`+secret+`"}`, map[string]string{"Authorization": "Bearer " + auditToken, "X-Request-Id": "req-42"})
	request(s, http.MethodGet, "/api/stacks", "", map[string]string{"Authorization": "Bearer " + auditToken})
	log := auditFile(t, s)
	if strings.Contains(log, secret) || strings.Contains(log, auditToken) || strings.Contains(log, "wrong-") || strings.Contains(log, "password") {
		t.Fatalf("the audit log contains request data:\n%s", log)
	}
	page, err := s.audit.Read("", 0, 10)
	if err != nil || len(page.Entries) != 3 {
		t.Fatalf("entries %d err %v:\n%s", len(page.Entries), err, log)
	}
	// Newest first: the authenticated stop request.
	got := page.Entries[0]
	if got.Action != "stack.stop" || got.Object != "web" || got.Actor == audit.Anonymous || got.Via != "bearer" || got.RequestID != "req-42" || got.Remote != "192.0.2.7" {
		t.Fatalf("authenticated entry: %+v", got)
	}
	if e := page.Entries[1]; e.Action != "stack.delete" || e.Result != audit.ResultRefused || e.Status != 401 || e.Actor != audit.Anonymous {
		t.Fatalf("bad token entry: %+v", e)
	}
	if e := page.Entries[2]; e.Action != "stack.deploy" || e.Result != audit.ResultRefused || e.Object != "web" {
		t.Fatalf("anonymous entry: %+v", e)
	}
}

func TestAuditRecordsCSRFRefusalWithSessionActor(t *testing.T) {
	s := auditServer(t)
	login := request(s, http.MethodPost, "/login", "user=admin&password=synthetic-password", map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	var cookie string
	for _, c := range login.Result().Cookies() {
		if c.Name == auth.SessionCookie {
			cookie = c.Name + "=" + c.Value
		}
	}
	if cookie == "" {
		t.Fatalf("login failed: %d", login.Code)
	}
	w := request(s, http.MethodPost, "/web/stacks/web/validate", "", map[string]string{"Cookie": cookie})
	if w.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF accepted: %d", w.Code)
	}
	page, _ := s.audit.Read("", 0, 10)
	if len(page.Entries) != 2 {
		t.Fatalf("entries: %+v", page.Entries)
	}
	if e := page.Entries[0]; e.Actor != "admin" || e.Via != "cookie" || e.Action != "stack.validate" || e.Result != audit.ResultRefused {
		t.Fatalf("csrf entry: %+v", e)
	}
	if strings.Contains(auditFile(t, s), "synthetic-password") {
		t.Fatal("password recorded")
	}
	// The login attempt is anonymous and never records the submitted account name.
	if e := page.Entries[1]; e.Action != "auth.login" || e.Actor != audit.Anonymous {
		t.Fatalf("login entry: %+v", e)
	}
}

func TestAuditViewAndExportAreOwnerOnly(t *testing.T) {
	s := auditServer(t)
	request(s, http.MethodPost, "/api/stacks/web/stop", "", map[string]string{"Authorization": "Bearer " + auditToken})
	for _, path := range []string{"/settings/audit", "/settings/audit/export"} {
		if w := request(s, http.MethodGet, path, "", nil); w.Code == http.StatusOK || strings.Contains(w.Body.String(), "stack.stop") {
			t.Fatalf("%s served without authentication: %d", path, w.Code)
		}
		w := request(s, http.MethodGet, path, "", map[string]string{"Authorization": "Bearer " + auditToken})
		if w.Code != http.StatusOK {
			t.Fatalf("%s owner: %d %s", path, w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "stack.stop") {
			t.Fatalf("%s missing the entry: %s", path, w.Body.String())
		}
	}
	// A scoped key or member never reaches the page: auth admits them to API reads only.
	if w := request(s, http.MethodGet, "/settings/audit/export", "", map[string]string{"Authorization": "Bearer brine_sk_invalid"}); w.Code == http.StatusOK {
		t.Fatalf("invalid scoped key: %d", w.Code)
	}
}

func TestAuditBackupCapturesTheLog(t *testing.T) {
	s := auditServer(t)
	request(s, http.MethodPost, "/api/stacks/web/stop", "", map[string]string{"Authorization": "Bearer " + auditToken})
	dst := t.TempDir() + "/copy.jsonl"
	if err := s.audit.BackupTo(t.Context(), dst); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(dst)
	if string(b) != auditFile(t, s) {
		t.Fatal("backup copy differs from the log")
	}
	source := s.backupSource(nil)
	if _, ok := source.Databases[s.audit.Path()]; !ok {
		t.Fatal("audit log is not in the backup source")
	}
}
