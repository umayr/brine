package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/remoteui"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/targetregistry"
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
	return strings.HasSuffix(key, " /member/recovery") || strings.HasPrefix(key, "POST /remote/")
}

// A new state-changing route that is not in the audit table must fail here, so
// auditing cannot be skipped by accident.
func TestEveryMutatingRouteIsAudited(t *testing.T) {
	s := auditServer(t)
	seen := map[string]bool{}
	err := chi.Walk(s.mux.(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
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
	// Every state-changing /remote path is mapped by its own literal entry, not by
	// the generic fallback.
	for _, path := range remoteui.MutatingPaths {
		rule, ok := audit.Routes["POST "+path]
		if !ok || rule.Action == "" {
			t.Errorf("remote path %q has no entry in audit.Routes", path)
		}
	}
	// Entries for routes that no longer exist are stale.
	for key := range audit.Routes {
		if !seen[key] && !literalRoute(key) && key != "POST /web/containers/{id}/console" && key != "POST /web/hosts/{host}/containers/{id}/console" && !strings.HasPrefix(key, "POST /login") && !strings.HasPrefix(key, "POST /logout") &&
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
	if err != nil || len(page.Entries) != 4 {
		t.Fatalf("entries %d err %v:\n%s", len(page.Entries), err, log)
	}
	// Newest first: the authenticated stop request.
	got := page.Entries[0]
	if got.Action != "stack.stop" || got.Object != "web" || got.Actor == audit.Anonymous || got.Via != "bearer" || got.RequestID != "req-42" || got.Remote != "192.0.2.7" {
		t.Fatalf("authenticated entry: %+v", got)
	}
	if e := page.Entries[2]; e.Action != "stack.delete" || e.Result != audit.ResultRefused || e.Status != 401 || e.Actor != audit.Anonymous {
		t.Fatalf("bad token entry: %+v", e)
	}
	if e := page.Entries[3]; e.Action != "stack.deploy" || e.Result != audit.ResultRefused || e.Object != "web" {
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
	// A verified sign-in is attributed to the account.
	if e := page.Entries[1]; e.Action != "auth.login" || e.Actor != "admin" || e.Result != audit.ResultAccepted {
		t.Fatalf("login entry: %+v", e)
	}
	// A failed sign-in is anonymous and never records the submitted account name.
	request(s, http.MethodPost, "/login", "user=someone-typo&password=wrong-password", map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	page, _ = s.audit.Read("", 0, 10)
	if e := page.Entries[0]; e.Action != "auth.login" || e.Actor != audit.Anonymous || e.Result != audit.ResultRefused || strings.Contains(auditFile(t, s), "someone-typo") {
		t.Fatalf("failed login entry: %+v", e)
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

func remoteAuditServer(t *testing.T) *Server {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.RemoteEnabled = true
	cfg.RemoteRegistryDir = privateTestDir(t)
	cfg.RemoteTimeout = time.Second
	if err := targetregistry.Init(cfg.RemoteRegistryDir); err != nil {
		t.Fatal(err)
	}
	reg, err := targetregistry.OpenExisting(cfg.RemoteRegistryDir)
	if err != nil {
		t.Fatal(err)
	}
	authn, err := auth.New(auth.Config{User: "admin", Password: "synthetic-password", APIToken: auditToken, SessionTTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	s := New(cfg, agent.NewLocalAgent(nil, dill.New("dill")), nil, nil, nil, authn)
	if err := s.prepareRemote(testLease{reg}); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAuditRecordsRemoteRequestsWithTheirOwnActions(t *testing.T) {
	s := remoteAuditServer(t)
	const secret = "synthetic-remote-secret-xyz"
	form := "host=example&password=" + secret
	ct := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
	if w := request(s, http.MethodPost, "/remote/deployment/create", form, ct); w.Code == http.StatusOK {
		t.Fatalf("unauthenticated remote write served: %d", w.Code)
	}
	login := request(s, http.MethodPost, "/login", "user=admin&password=synthetic-password", ct)
	var cookie string
	for _, c := range login.Result().Cookies() {
		cookie = c.Name + "=" + c.Value
	}
	request(s, http.MethodPost, "/remote/forget", form, map[string]string{"Content-Type": ct["Content-Type"], "Cookie": cookie})
	page, err := s.audit.Read("", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	byAction := map[string]audit.Entry{}
	for _, e := range page.Entries {
		byAction[e.Action] = e
	}
	if e := byAction["target.deploy.create"]; e.Actor != audit.Anonymous || e.Result != audit.ResultRefused {
		t.Fatalf("unauthenticated remote write: %+v (all: %+v)", e, page.Entries)
	}
	if e := byAction["target.forget"]; e.Actor != "admin" || e.Via != "cookie" || e.Result == "" {
		t.Fatalf("authenticated remote write: %+v (all: %+v)", e, page.Entries)
	}
	if b := auditFile(t, s); strings.Contains(b, secret) || strings.Contains(b, "password") {
		t.Fatalf("remote form values recorded: %s", b)
	}
	// Ordinary routes are still recorded exactly once.
	request(s, http.MethodPost, "/api/stacks/web/stop", "", map[string]string{"Authorization": "Bearer " + auditToken})
	n := 0
	for _, e := range func() []audit.Entry { p, _ := s.audit.Read("stack.stop", 0, 10); return p.Entries }() {
		if e.Result != audit.ResultStarted {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("stack.stop result entries: %d", n)
	}
}

func TestAuditWritesStartedBeforeOperationsAndResultAfter(t *testing.T) {
	s := auditServer(t)
	request(s, http.MethodPost, "/api/stacks/web/up", "", map[string]string{"Authorization": "Bearer " + auditToken})
	request(s, http.MethodPost, "/api/stacks/web/up", "", nil) // refused before admission: no started entry
	page, _ := s.audit.Read("", 0, 10)
	if len(page.Entries) != 3 {
		t.Fatalf("%+v", page.Entries)
	}
	result, started := page.Entries[1], page.Entries[2]
	if started.Result != audit.ResultStarted || started.Op == "" || result.Op != started.Op || result.Result == audit.ResultStarted || started.Action != "stack.deploy" || started.Actor == audit.Anonymous {
		t.Fatalf("started %+v result %+v", started, result)
	}
	if page.Entries[0].Op != "" || page.Entries[0].Result != audit.ResultRefused {
		t.Fatalf("refused request: %+v", page.Entries[0])
	}
}

func TestAuditRecordsUnverifiedWebhookIngressAsAnonymousRefusedWithoutPayload(t *testing.T) {
	s := auditServer(t)
	id := "trg_" + strings.Repeat("a", 32)
	const payload = `{"secret":"synthetic-hook-payload"}`
	request(s, http.MethodPost, "/hooks/"+id, payload, map[string]string{"Content-Type": "application/json", "Brine-Signature": "v1=synthetic-signature", "Brine-Timestamp": "1"})
	b := auditFile(t, s)
	if strings.Contains(b, "synthetic-hook-payload") || strings.Contains(b, "synthetic-signature") {
		t.Fatalf("payload or signature recorded: %s", b)
	}
	page, _ := s.audit.Read("", 0, 5)
	if len(page.Entries) != 1 || page.Entries[0].Action != "webhook.ingress" || page.Entries[0].Object != id || page.Entries[0].Actor != audit.Anonymous || page.Entries[0].Via != "" || page.Entries[0].Result != audit.ResultRefused {
		t.Fatalf("%+v", page.Entries)
	}
}

func TestAuditRecordsExport(t *testing.T) {
	s := auditServer(t)
	request(s, http.MethodGet, "/settings/audit/export", "", map[string]string{"Authorization": "Bearer " + auditToken})
	request(s, http.MethodGet, "/settings/audit/export", "", nil)
	page, _ := s.audit.Read("audit.export", 0, 5)
	if len(page.Entries) != 2 || page.Entries[0].Result != audit.ResultRefused || page.Entries[1].Result != audit.ResultAccepted || page.Entries[1].Actor == audit.Anonymous {
		t.Fatalf("%+v", page.Entries)
	}
}

// variants spells a path the ways a client can send it that chi's CleanPath
// treats as the same route.
func variants(p string) []string {
	i := strings.LastIndex(p, "/")
	dir, base := p[:i], p[i+1:]
	return []string{"/" + p, dir + "//" + base, dir + "/./" + base, p + "/", "/static/.." + p, dir + "/x/../" + base}
}

func rawRequest(s *Server, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://example.test/", strings.NewReader(body))
	req.URL.Path = path
	req.RemoteAddr = "192.0.2.7:4242"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	return w
}

func TestNonCanonicalSpellingsAreAuditedLikeTheCanonicalRoute(t *testing.T) {
	s := auditServer(t)
	bearer := map[string]string{"Authorization": "Bearer " + auditToken}
	for _, p := range variants("/api/backup") {
		rawRequest(s, http.MethodPost, p, "", bearer)
	}
	for _, p := range variants("/settings/audit/export") {
		rawRequest(s, http.MethodGet, p, "", bearer)
	}
	for action, want := range map[string]int{"backup.run": 12, "audit.export": 6} { // backup.run writes a started and a result entry
		page, _ := s.audit.Read(action, 0, 100)
		if page.Total != want {
			t.Errorf("%s: %d entries, want %d", action, page.Total, want)
		}
	}
	if page, _ := s.audit.Read("request.", 0, 10); page.Total != 0 {
		t.Errorf("requests recorded as unmatched or unmapped: %+v", page.Entries)
	}
}

// Probe: the raw path differs from the one chi routes. None of these spellings
// may skip authentication, CSRF or the remote wrapper's checks.
func TestNonCanonicalSpellingsNeverBypassAuthentication(t *testing.T) {
	s := remoteAuditServer(t)
	ct := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
	login := request(s, http.MethodPost, "/login", "user=admin&password=synthetic-password", ct)
	var cookie string
	for _, c := range login.Result().Cookies() {
		cookie = c.Name + "=" + c.Value
	}
	paths := []string{"/api/stacks/web/up", "/api/backup", "/web/stacks", "/settings/general", "/variables", "/remote/forget", "/remote/deployment/create", "/remote/pair", "/remote/session"}
	for _, base := range paths {
		for _, p := range variants(base) {
			for name, headers := range map[string]map[string]string{
				"anonymous":           nil,
				"bearer on remote":    {"Authorization": "Bearer " + auditToken},
				"cookie, no CSRF":     {"Cookie": cookie},
				"forged login prefix": nil,
			} {
				// A spelling may never be admitted where the canonical route refuses.
				if canonical := rawRequest(s, http.MethodPost, base, "", headers); canonical.Code/100 == 2 {
					continue
				}
				target := p
				if name == "forged login prefix" {
					target = "/login/.." + base
				}
				w := rawRequest(s, http.MethodPost, target, "", headers)
				if w.Code/100 == 2 {
					t.Errorf("%s POST %s served (%d)", name, target, w.Code)
				}
			}
		}
	}
	// Static assets are public only in their canonical spelling.
	for _, p := range []string{"/static/../api/stacks", "/static/../settings/general", "/static/..%2fapi/stacks"} {
		if w := rawRequest(s, http.MethodGet, p, "", nil); w.Code == http.StatusOK && strings.Contains(w.Body.String(), "stacks") {
			t.Errorf("GET %s served without authentication", p)
		}
	}
}

// An API change on a paired host records the host with the object, as the host
// pages do. Nothing else in the query is recorded.
func TestAuditRecordsThePairedHostOfAnAPIChange(t *testing.T) {
	s := auditServer(t)
	owner := map[string]string{"Authorization": "Bearer " + auditToken}
	request(s, http.MethodPost, "/api/containers/abc/stop?host=h1&emergency=true&note=synthetic-private", "", owner)
	request(s, http.MethodDelete, "/api/images/sha256:def?host=h1", "", owner)
	request(s, http.MethodPost, "/api/images/pull?host=h1", `{"ref":"nginx:1"}`, owner)
	request(s, http.MethodPost, "/api/containers/abc/restart", "", nil) // refused, on this host
	page, err := s.audit.Read("", 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	// Changes to containers are recorded when they start and when they end.
	got := map[string]bool{}
	for _, e := range page.Entries {
		got[e.Action+" "+e.Object+" "+e.Via] = true
	}
	for _, w := range []string{"container.stop h1/abc bearer", "image.remove h1/sha256:def bearer", "image.pull h1 bearer", "container.restart abc "} {
		if !got[w] {
			t.Errorf("no entry %q in %v", w, got)
		}
	}
	if len(got) != 4 {
		t.Errorf("entries: %v", got)
	}
	if log := auditFile(t, s); strings.Contains(log, "synthetic-private") || strings.Contains(log, "emergency") {
		t.Fatalf("the audit log holds more of the query than the host:\n%s", log)
	}
}
