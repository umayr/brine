//go:build linux || darwin

package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/dill"
)

// Who the server admits on each route. Every route must be listed: a new route
// without an entry fails TestEveryRouteIsClassified.
//
//   - public: no sign-in.
//   - owner: the owner's browser session, with a CSRF token on a change, or the
//     owner's API token. Every route that is not public admits the owner, so
//     the classes below only add to it.
//   - member-read: a signed-in member of any role with a grant on the stack.
//   - member-operate: an operator or admin member with a grant on the stack.
//   - member-admin: an admin member.
//   - member-any: any signed-in member.
//   - key:<scope>: a scoped API key with that scope. A member key
//     (containers:list) is bound to one member and one stack.
//
// The decisions are made in auth.Middleware, before any handler. Some owner
// routes also refuse the API token in their handler (credentials, backups,
// source history, secret bindings, pairing, console, host deploy writes,
// webhook changes): that narrows the owner class, and each handler's own tests
// cover it. docs/security.md lists them.
var routeClasses = map[string]string{
	"GET /accept-invitation":  "public",
	"POST /accept-invitation": "public",
	"GET /login":              "public",
	"POST /login":             "public",
	"GET /recover-member":     "public",
	"POST /recover-member":    "public",
	"GET /api/health":         "public",
	"POST /logout":            "owner member-any",

	"GET /api/stacks/":                  "owner member-admin key:stacks:list",
	"GET /api/recipes/":                 "owner key:recipes:list",
	"GET /metrics":                      "owner key:metrics:read",
	"GET /api/stacks/{name}/containers": "owner member-read key:containers:list",
	"POST /api/stacks/{name}/start":     "owner member-operate",
	"POST /api/stacks/{name}/stop":      "owner member-operate",
	"POST /api/stacks/{name}/restart":   "owner member-operate",

	"DELETE /api/images/{id}":                     "owner",
	"DELETE /api/recipes/{slug}/":                 "owner",
	"DELETE /api/stacks/{name}/":                  "owner",
	"DELETE /api/stacks/{name}/files/{filename}/": "owner",
	"DELETE /api/webhooks/endpoints/{id}":         "owner",
	"DELETE /api/webhooks/triggers/{id}":          "owner",
	"DELETE /web/recipes/{slug}":                  "owner",
	"DELETE /web/stacks/{name}/files/{filename}":  "owner",
	"GET /":                                           "owner",
	"GET /activity":                                   "owner",
	"GET /activity/{id}":                              "owner",
	"GET /api/backup":                                 "owner",
	"GET /api/containers/":                            "owner",
	"GET /api/containers/{id}/":                       "owner",
	"GET /api/containers/{id}/logs":                   "owner",
	"GET /api/images/":                                "owner",
	"GET /api/recipes/{slug}/":                        "owner",
	"GET /api/stacks/{name}/":                         "owner",
	"GET /api/stacks/{name}/files":                    "owner",
	"GET /api/stacks/{name}/files/{filename}/":        "owner",
	"GET /api/stacks/{name}/git":                      "owner",
	"GET /api/stacks/{name}/plan":                     "owner",
	"GET /api/stacks/{name}/secret-bindings":          "owner",
	"GET /api/stacks/{name}/secret-bindings/status":   "owner",
	"GET /api/stacks/{name}/validate":                 "owner",
	"GET /api/webhooks/":                              "owner",
	"GET /api/webhooks/deliveries/{id}/attempts":      "owner",
	"GET /api/webhooks/requests":                      "owner",
	"GET /attention":                                  "owner",
	"GET /containers":                                 "owner",
	"GET /containers/{id}":                            "owner",
	"GET /hosts":                                      "owner",
	"GET /hosts/{id}":                                 "owner",
	"GET /hosts/{id}/containers/{cid}":                "owner",
	"GET /images":                                     "owner",
	"GET /recipe-stacks/{id}":                         "owner",
	"GET /recipes":                                    "owner",
	"GET /recipes/new":                                "owner",
	"GET /recipes/{slug}/edit":                        "owner",
	"GET /resources":                                  "owner",
	"GET /settings":                                   "owner",
	"GET /settings/audit":                             "owner",
	"GET /settings/audit/export":                      "owner",
	"GET /settings/backup":                            "owner",
	"GET /settings/general":                           "owner",
	"GET /settings/live-updates":                      "owner",
	"GET /settings/metrics-history":                   "owner",
	"GET /settings/metrics-history/clear":             "owner",
	"GET /api/metrics-history/clear":                  "owner",
	"GET /settings/secrets":                           "owner",
	"GET /settings/source-history":                    "owner",
	"GET /settings/variables":                         "owner",
	"GET /settings/webhooks":                          "owner",
	"GET /stacks":                                     "owner",
	"GET /stacks/new":                                 "owner",
	"GET /stacks/{name}":                              "owner",
	"GET /stacks/{name}/edit":                         "owner",
	"GET /stacks/{name}/variables":                    "owner",
	"GET /targets":                                    "owner",
	"GET /variables":                                  "owner",
	"GET /web/attention/count":                        "owner",
	"GET /web/containers":                             "owner",
	"GET /web/containers/{id}/console":                "owner",
	"GET /web/containers/{id}/logs":                   "owner",
	"GET /web/containers/{id}/metrics":                "owner",
	"GET /web/dashboard/hosts":                        "owner",
	"GET /web/attention/hosts":                        "owner",
	"GET /web/host-groups/{host}":                     "owner",
	"GET /web/hosts/stream":                           "owner",
	"GET /web/hosts/{host}/containers/{id}/console":   "owner",
	"GET /web/hosts/{host}/containers/{id}/logs":      "owner",
	"GET /web/hosts/{host}/containers/{id}/metrics":   "owner",
	"GET /web/hosts/{host}/history":                   "owner",
	"GET /web/hosts/{host}/summary":                   "owner",
	"GET /web/images":                                 "owner",
	"GET /web/palette":                                "owner",
	"GET /web/recipes":                                "owner",
	"GET /web/stacks":                                 "owner",
	"GET /web/stacks/{name}/broker-migration":         "owner",
	"GET /web/stacks/{name}/containers":               "owner",
	"GET /web/stacks/{name}/history":                  "owner",
	"GET /web/stacks/{name}/drift":                    "owner",
	"GET /web/stacks/{name}/host/history":             "owner",
	"GET /web/stacks/{name}/host/snapshots":           "owner",
	"GET /web/stacks/{name}/host/output":              "owner",
	"GET /web/stacks/{name}/host/status":              "owner",
	"GET /web/stacks/{name}/managed-secrets":          "owner",
	"GET /web/stacks/{name}/project-preview":          "owner",
	"PATCH /api/recipes/{slug}/":                      "owner",
	"PATCH /api/stacks/{name}/git":                    "owner",
	"POST /web/stacks/{name}/auto-rollback":           "owner",
	"PUT /api/stacks/{name}/auto-rollback":            "owner",
	"POST /api/backup":                                "owner",
	"POST /api/containers/{id}/restart":               "owner",
	"POST /api/containers/{id}/start":                 "owner",
	"POST /api/containers/{id}/stop":                  "owner",
	"POST /api/images/pull":                           "owner",
	"POST /api/recipes/":                              "owner",
	"POST /api/stacks/":                               "owner",
	"POST /api/stacks/git":                            "owner",
	"POST /api/stacks/{name}/down":                    "owner",
	"POST /api/stacks/{name}/entrypoint":              "owner",
	"POST /api/stacks/{name}/git/pull":                "owner",
	"POST /api/stacks/{name}/git/push":                "owner",
	"POST /api/stacks/{name}/secret-bindings/confirm": "owner",
	"POST /api/stacks/{name}/secret-bindings/preview": "owner",
	"POST /api/stacks/{name}/secret-bindings/status":  "owner",
	"POST /api/stacks/{name}/teardown":                "owner",
	"POST /api/stacks/{name}/restore-data":            "owner",
	"POST /api/stacks/{name}/accept-data":             "owner",
	"GET /api/stacks/{name}/snapshots":                "owner",
	"POST /api/stacks/{name}/recover":                 "owner",
	"POST /api/stacks/{name}/goback":                  "owner",
	"POST /api/stacks/{name}/update/pull":             "owner",
	"POST /api/stacks/{name}/up":                      "owner",
	"POST /api/stacks/{name}/job":                     "owner",
	"GET /api/stacks/{name}/backup":                   "owner",
	"POST /api/stacks/{name}/backup":                  "owner",
	"GET /web/stacks/{name}/backups":                  "owner",
	"POST /web/stacks/{name}/backups":                 "owner",
	"POST /web/stacks/{name}/backups/run":             "owner",
	"POST /web/stacks/{name}/backups/remove":          "owner",
	"POST /api/stacks/{name}/update":                  "owner",
	"POST /api/webhooks/deliveries/{id}/redeliver":    "owner",
	"POST /api/webhooks/endpoints":                    "owner",
	"POST /api/webhooks/endpoints/{id}/rotate":        "owner",
	"POST /api/webhooks/endpoints/{id}/test":          "owner",
	"POST /api/webhooks/requests/{id}/resolve":        "owner",
	"POST /api/webhooks/triggers":                     "owner",
	"POST /api/webhooks/triggers/{id}/rotate":         "owner",
	"POST /hosts/join":                                "owner",
	"POST /hosts/{id}/revoke":                         "owner",
	"POST /settings/backup/run":                       "owner",
	"POST /settings/metrics-history/clear":            "owner",
	"POST /api/metrics-history/clear":                 "owner",
	"POST /settings/general":                          "owner",
	"POST /settings/source-history":                   "owner",
	"POST /settings/variables":                        "owner",
	"POST /stacks/{name}/managed-secrets":             "owner",
	"POST /stacks/{name}/variables":                   "owner",
	"POST /variables":                                 "owner",
	"POST /web/containers/{id}/console":               "owner",
	"POST /web/containers/{id}/restart":               "owner",
	"POST /web/containers/{id}/start":                 "owner",
	"POST /web/containers/{id}/stop":                  "owner",
	"POST /web/hosts/{host}/containers/{id}/console":  "owner",
	"POST /web/hosts/{host}/containers/{id}/restart":  "owner",
	"POST /web/hosts/{host}/containers/{id}/start":    "owner",
	"POST /web/hosts/{host}/containers/{id}/stop":     "owner",
	"POST /web/hosts/{host}/images/pull":              "owner",
	"POST /web/hosts/{host}/images/{id}/remove":       "owner",
	"POST /web/images/pull":                           "owner",
	"POST /web/recipe-stacks/{id}":                    "owner",
	"POST /web/recipes":                               "owner",
	"POST /web/stacks":                                "owner",
	"POST /web/stacks/git":                            "owner",
	"POST /web/stacks/{name}/broker/migrate":          "owner",
	"POST /web/stacks/{name}/broker/remove":           "owner",
	"POST /web/stacks/{name}/entrypoint":              "owner",
	"POST /web/stacks/{name}/files":                   "owner",
	"POST /web/stacks/{name}/files/upload":            "owner",
	"GET /web/stacks/{name}/download":                 "owner",
	"POST /web/stacks/{name}/fmt":                     "owner",
	"POST /web/stacks/{name}/git/pull":                "owner",
	"POST /web/stacks/{name}/history/auto-checkpoint": "owner",
	"POST /web/stacks/{name}/history/confirm":         "owner",
	"POST /web/stacks/{name}/history/review":          "owner",
	"POST /web/stacks/{name}/host":                    "owner",
	"POST /web/stacks/{name}/host/acknowledge":        "owner",
	"POST /web/stacks/{name}/host/apply":              "owner",
	"POST /web/stacks/{name}/host/update-pull":        "owner",
	"POST /web/stacks/{name}/host/cancel":             "owner",
	"POST /web/stacks/{name}/host/discard":            "owner",
	"POST /web/stacks/{name}/host/fence":              "owner",
	"POST /web/stacks/{name}/host/plan":               "owner",
	"POST /web/stacks/{name}/retired-target/release":  "owner",
	"POST /web/stacks/{name}/staging/confirm":         "owner",
	"POST /web/stacks/{name}/staging/prepare":         "owner",
	"POST /web/stacks/{name}/validate":                "owner",
	"PUT /api/recipes/{slug}/":                        "owner",
	"PUT /api/stacks/{name}/":                         "owner",
	"PUT /api/stacks/{name}/files/{filename}/":        "owner",
	"PUT /api/stacks/{name}/secret-bindings":          "owner",
	"PUT /api/webhooks/endpoints/{id}":                "owner",
	"PUT /api/webhooks/triggers/{id}":                 "owner",
	"PUT /web/recipes/{slug}":                         "owner",
	"PUT /web/stacks/{name}":                          "owner",
	"PUT /web/stacks/{name}/files/{filename}":         "owner",
	"PUT /web/stacks/{name}/git":                      "owner",
}

// Requests answered before chi routing. They are not in the router, so the
// walk cannot see them; each is checked in its own test.
//
//   - POST /hooks/trg_<id>: signed webhook delivery (TestWebhookIngressBypassesOnlyItsPath).
//   - GET /agent/connect: an agent proves its key inside the connection (TestAgentLinkBypassesOnlyItsPath).
//   - GET / and POST /member/recovery for a signed-in member: served by auth.Middleware itself.

// routePath fills a route's parameters for a request. Stack routes use the stack
// a member is granted, so a refusal is about the role or the route.
func routePath(pattern, stack string) string {
	path := regexp.MustCompile(`\{[^}]+\}`).ReplaceAllStringFunc(pattern, func(p string) string {
		if p == "{name}" {
			return stack
		}
		return "example"
	})
	path = strings.ReplaceAll(path, "*", "example")
	if path != "/" {
		path = strings.TrimSuffix(path, "/")
	}
	return path
}

func mutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

type classFixture struct {
	s          *Server
	authn      *auth.Authenticator
	owner      principal
	ownerToken string
	members    map[string]principal // by role
	listKey    string               // stacks:list and recipes:list
	memberKey  string               // containers:list for the viewer on "demo"
	metricsKey string               // metrics:read
}

type principal struct {
	cookie *http.Cookie
	csrf   string
}

type nopSender struct{}

func (nopSender) Send(context.Context, string, string) error { return nil }

var fixtureAddr atomic.Int64

// fixtureRequest gives each request its own address, so sign-in rate limits
// don't decide the test.
func fixtureRequest(method, target string, body string) *http.Request {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.RemoteAddr = fmt.Sprintf("192.0.2.%d:1234", fixtureAddr.Add(1)%250+1)
	if body != "" {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	return r
}

func newClassFixture(t *testing.T) *classFixture {
	t.Helper()
	root := backupTestRoot(t)
	dataDir := filepath.Join(root, "data")
	if err := os.Mkdir(dataDir, 0700); err != nil {
		t.Fatal(err)
	}
	authn, _, _, err := auth.NewWithCredentials(auth.Config{}, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := authn.EnableRecovery(nopSender{}); err != nil {
		t.Fatal(err)
	}
	creds, _, _, err := auth.LoadOrCreate(dataDir, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.DataDir = dataDir
	cfg.BackupDir = filepath.Join(root, "backups")
	cfg.LocalConsoleOrigin = "https://brine.example"
	f := &classFixture{authn: authn, ownerToken: creds.APIToken, members: map[string]principal{}}
	f.s = New(cfg, agent.NewLocalAgent(nil, dill.New()), nil, nil, nil, authn)
	f.owner = f.signIn(t, creds.User, creds.Password)

	manage := func(change auth.CredentialChange) auth.CredentialResult {
		t.Helper()
		change.CurrentPassword = creds.Password
		var result auth.CredentialResult
		var mErr error
		h := authn.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			result, mErr = authn.ManageCredentials(r, change)
		}))
		r := fixtureRequest(http.MethodPost, "/settings/general", "")
		r.AddCookie(f.owner.cookie)
		r.Header.Set("X-CSRF-Token", f.owner.csrf)
		h.ServeHTTP(httptest.NewRecorder(), r)
		if mErr != nil {
			t.Fatalf("%s: %v", change.Action, mErr)
		}
		return result
	}
	const password = "synthetic member password"
	for _, grant := range []auth.MemberGrant{{Login: "vic", Role: "viewer", Stacks: []string{"demo"}}, {Login: "oli", Role: "operator", Stacks: []string{"demo"}}, {Login: "ada", Role: "admin"}} {
		invite := manage(auth.CredentialChange{Action: "invite_member", Member: &grant})
		form := url.Values{"login": {grant.Login}, "code": {invite.InviteToken}, "password": {password}}
		w := httptest.NewRecorder()
		authn.HandleMemberInvite(w, fixtureRequest(http.MethodPost, "/accept-invitation", form.Encode()))
		if w.Code >= 400 {
			t.Fatalf("accept %s: %d %s", grant.Login, w.Code, w.Body)
		}
		f.members[grant.Role] = f.signIn(t, grant.Login, password)
	}
	members := manage(auth.CredentialChange{Action: "list_members"})
	var viewerID string
	for _, m := range *members.Members {
		if m.Role == "viewer" {
			viewerID = m.ID
		}
	}
	f.listKey = manage(auth.CredentialChange{Action: auth.CreateScopedKey, Scopes: []string{"stacks:list", "recipes:list"}, TTLDays: 1}).Token
	f.memberKey = manage(auth.CredentialChange{Action: auth.CreateScopedKey, Subject: &auth.MemberKeySubject{MemberID: viewerID, Stack: "demo"}, Scopes: []string{"containers:list"}, TTLDays: 1}).Token
	f.metricsKey = manage(auth.CredentialChange{Action: auth.CreateScopedKey, Scopes: []string{"metrics:read"}, TTLDays: 1}).Token
	if f.listKey == "" || f.memberKey == "" || f.metricsKey == "" {
		t.Fatal("scoped keys were not created")
	}
	return f
}

var csrfValue = regexp.MustCompile(`name="_csrf" value="([^"]+)"`)

func (f *classFixture) signIn(t *testing.T, user, password string) principal {
	t.Helper()
	w := httptest.NewRecorder()
	f.authn.HandleLogin(w, fixtureRequest(http.MethodPost, "/login", url.Values{"user": {user}, "password": {password}}.Encode()))
	var p principal
	for _, c := range w.Result().Cookies() {
		if c.Name == auth.SessionCookie {
			p.cookie = c
		}
	}
	if p.cookie == nil {
		t.Fatalf("sign-in as %s failed: %d", user, w.Code)
	}
	// The owner's token comes from a handler behind the middleware; a member's
	// from the page the middleware serves them.
	w = httptest.NewRecorder()
	r := fixtureRequest(http.MethodGet, "/", "")
	r.AddCookie(p.cookie)
	f.authn.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`name="_csrf" value="` + f.authn.CSRFFor(r) + `"`))
	})).ServeHTTP(w, r)
	m := csrfValue.FindStringSubmatch(w.Body.String())
	if m == nil || m[1] == "" {
		t.Fatalf("no CSRF token for %s", user)
	}
	p.csrf = m[1]
	return p
}

// admits reports whether auth.Middleware passes the request on to the router.
func (f *classFixture) admits(r *http.Request) bool {
	reached := false
	f.authn.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true })).ServeHTTP(httptest.NewRecorder(), r)
	return reached
}

func (f *classFixture) as(p principal, csrf bool, method, path string) *http.Request {
	r := fixtureRequest(method, path, "")
	r.AddCookie(p.cookie)
	if csrf {
		r.Header.Set("X-CSRF-Token", p.csrf)
	}
	return r
}

func withToken(token, method, path string) *http.Request {
	r := fixtureRequest(method, path, "")
	r.Header.Set("Authorization", "Bearer "+token)
	return r
}

func walkRoutes(t *testing.T, s *Server) []string {
	t.Helper()
	var routes []string
	err := chi.Walk(s.mux.(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if strings.HasPrefix(route, "/static/") {
			return nil // public files, any method; see TestStaticFilesArePublicOnly
		}
		routes = append(routes, method+" "+route)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(routes)
	return routes
}

func TestEveryRouteIsClassified(t *testing.T) {
	f := newClassFixture(t)
	routes := walkRoutes(t, f.s)
	var missing []string
	for _, route := range routes {
		if _, ok := routeClasses[route]; !ok {
			missing = append(missing, fmt.Sprintf("\t%q: \"owner\",", route))
		}
	}
	if len(missing) > 0 {
		t.Errorf("routes without a class in routeClasses (decide who may use each):\n%s", strings.Join(missing, "\n"))
	}
	for route := range routeClasses {
		if !slices.Contains(routes, route) {
			t.Errorf("routeClasses lists %s, which the router does not serve", route)
		}
	}

	for _, route := range routes {
		method, pattern, _ := strings.Cut(route, " ")
		classes := strings.Fields(routeClasses[route])
		has := func(c string) bool { return slices.Contains(classes, c) }
		public := has("public")
		if !public && !has("owner") {
			t.Errorf("%s: a route that is not public is the owner's", route)
		}
		switch method {
		case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		default:
			t.Errorf("%s: unexpected method", route)
		}
		path := routePath(pattern, "demo")
		check := func(who string, r *http.Request, want bool) {
			t.Helper()
			if got := f.admits(r); got != want {
				t.Errorf("%s %s: admitted %v, want %v", who, route, got, want)
			}
		}

		// The whole server, not only the middleware, refuses a stranger.
		anon := fixtureRequest(method, path, "")
		anon.Header.Set("Accept", "application/json")
		w := httptest.NewRecorder()
		f.s.router.ServeHTTP(w, anon)
		if !public && w.Code != http.StatusUnauthorized {
			t.Errorf("anonymous %s: %d, want 401", route, w.Code)
		}
		check("anonymous", fixtureRequest(method, path, ""), public)
		if public {
			continue
		}

		// A change needs the session's CSRF token or a key.
		check("owner session", f.as(f.owner, true, method, path), true)
		check("owner session without CSRF", f.as(f.owner, false, method, path), !mutatingMethod(method))
		check("owner token", withToken(f.ownerToken, method, path), true)
		check("invalid token", withToken("not-a-token", method, path), false)

		grantedStack := strings.Contains(pattern, "{name}")
		memberAdmits := map[string]bool{
			"viewer":   has("member-any") || has("member-read"),
			"operator": has("member-any") || has("member-read") || has("member-operate"),
			"admin":    has("member-any") || has("member-read") || has("member-operate") || has("member-admin"),
		}
		for role, want := range memberAdmits {
			m := f.members[role]
			check(role, f.as(m, true, method, path), want)
			if want && mutatingMethod(method) {
				check(role+" without CSRF", f.as(m, false, method, path), false)
			}
			if grantedStack && role != "admin" {
				check(role+" on a stack without a grant", f.as(m, true, method, routePath(pattern, "other")), false)
			}
		}

		check("list key", withToken(f.listKey, method, path), has("key:stacks:list") || has("key:recipes:list"))
		check("member key", withToken(f.memberKey, method, path), has("key:containers:list"))
		check("metrics key", withToken(f.metricsKey, method, path), has("key:metrics:read"))
		if grantedStack && has("key:containers:list") {
			check("member key on another stack", withToken(f.memberKey, method, routePath(pattern, "other")), false)
		}
	}
}

// An emergency stop and a forced image removal are the owner's: no member and
// no scoped key reaches them, on any route, even the stop a member may use.
// The owner's API token does, as the owner's credential for automation.
func TestOnlyTheOwnerReachesEmergencyAndForce(t *testing.T) {
	f := newClassFixture(t)
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/containers/abc/stop?emergency=true"},
		{http.MethodPost, "/api/containers/abc/stop?host=h1&emergency=true"},
		{http.MethodDelete, "/api/images/sha256:def?force=true"},
		{http.MethodDelete, "/api/images/sha256:def?host=h1&force=true"},
		{http.MethodPost, "/api/stacks/demo/stop?emergency=true"},
	} {
		for role, m := range f.members {
			if f.admits(f.as(m, true, tc.method, tc.path)) {
				t.Errorf("%s member reached %s %s", role, tc.method, tc.path)
			}
		}
		for name, key := range map[string]string{"list key": f.listKey, "member key": f.memberKey} {
			if f.admits(withToken(key, tc.method, tc.path)) {
				t.Errorf("%s reached %s %s", name, tc.method, tc.path)
			}
		}
		if !f.admits(withToken(f.ownerToken, tc.method, tc.path)) {
			t.Errorf("the owner's token was refused %s %s", tc.method, tc.path)
		}
	}
}

// Going back is a deploy, so no one but the owner may: not over the API and not
// on the page, whose review and apply routes carry it.
func TestOnlyTheOwnerGoesBack(t *testing.T) {
	f := newClassFixture(t)
	for _, path := range []string{"/api/stacks/demo/goback", "/web/stacks/demo/host/plan", "/web/stacks/demo/host/apply"} {
		for role, m := range f.members {
			r := f.as(m, true, http.MethodPost, path)
			r.Header.Set("Accept", "application/json")
			w := httptest.NewRecorder()
			f.s.router.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden {
				t.Errorf("%s member POST %s: %d, want 403", role, path, w.Code)
			}
		}
		if !f.admits(f.as(f.owner, true, http.MethodPost, path)) {
			t.Errorf("the owner was refused %s", path)
		}
	}
}

// Static files are public and carry nothing private; no other path under
// /static/ reaches a handler that needs a sign-in.
func TestStaticFilesArePublicOnly(t *testing.T) {
	f := newClassFixture(t)
	if !f.admits(fixtureRequest(http.MethodGet, "/static/app.css", "")) {
		t.Fatal("static files need no sign-in")
	}
	for _, path := range []string{"/static/../api/stacks", "/static//../settings", "/static/%2e%2e/api/stacks"} {
		w := httptest.NewRecorder()
		r := fixtureRequest(http.MethodGet, path, "")
		r.Header.Set("Accept", "application/json")
		f.s.router.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d, want 401", path, w.Code)
		}
	}
}

// The webhook ingress is the only POST that skips sign-in, and only for the
// exact trigger path.
func TestWebhookIngressBypassesOnlyItsPath(t *testing.T) {
	id := strings.Repeat("a", 32)
	for path, want := range map[string]bool{
		"/hooks/trg_" + id:                      true,
		"/hooks/trg_" + id + "/":                false,
		"/hooks/trg_" + id[:31]:                 false,
		"/hooks/trg_" + id + "?x=1":             false,
		"/hooks//trg_" + id:                     false,
		"/hooks/trg_" + strings.Repeat("A", 32): false,
	} {
		r := fixtureRequest(http.MethodPost, path, "")
		if got := webhookIngressPath(r); got != want {
			t.Errorf("%s: ingress %v, want %v", path, got, want)
		}
	}
	if webhookIngressPath(fixtureRequest(http.MethodGet, "/hooks/trg_"+id, "")) {
		t.Error("a GET is not a delivery")
	}
}

// The agent link skips sign-in for its one GET; any other method or path goes
// to the router and its sign-in.
func TestAgentLinkBypassesOnlyItsPath(t *testing.T) {
	f := newClassFixture(t)
	var reached atomic.Int32
	f.s.AcceptAgents(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		w.WriteHeader(http.StatusTeapot)
	}))
	for _, tc := range []struct {
		method, path string
		agent        bool
	}{
		{http.MethodGet, agentlink.Path, true},
		{http.MethodPost, agentlink.Path, false},
		{http.MethodGet, agentlink.Path + "/", false},
		{http.MethodGet, agentlink.Path + "/x", false},
	} {
		before := reached.Load()
		r := fixtureRequest(tc.method, tc.path, "")
		r.Header.Set("Accept", "application/json")
		w := httptest.NewRecorder()
		f.s.router.ServeHTTP(w, r)
		if got := reached.Load() != before; got != tc.agent {
			t.Errorf("%s %s: reached the agent handler %v, want %v", tc.method, tc.path, got, tc.agent)
		}
		if !tc.agent && w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: %d, want 401", tc.method, tc.path, w.Code)
		}
	}
}
