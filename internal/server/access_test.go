//go:build linux || darwin

package server

// What roles, personal tokens and sign-in through a provider hold against.

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

const (
	globalSentinel = "SENTINEL-global-variable-of-another-stack"
	labelSentinel  = "SENTINEL-label-value"
)

// labelEngine is quietEngine whose container carries a label with a value, as
// a reverse proxy's password hash or a dashboard's API key are carried.
type labelEngine struct{ quietEngine }

func (labelEngine) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	return []engine.ContainerInfo{{ID: "c1", Name: "web-app-1", Stack: "web", State: "running",
		Labels: map[string]string{"dill.stack": "web", "traefik.http.middlewares.auth.basicauth.users": labelSentinel}}}, nil
}

func (e labelEngine) InspectContainer(ctx context.Context, _ string) (*engine.ContainerInfo, error) {
	list, _ := e.ListContainers(ctx)
	return &list[0], nil
}

// withRealPkl is withStack whose validation runs the real pkl, as Brine does.
func withRealPkl(t *testing.T) *classFixture {
	t.Helper()
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		t.Skip("pkl is not installed")
	}
	f := newClassFixture(t)
	dataDir := t.TempDir()
	stacks := testutil.Stacks(t, dataDir)
	testutil.Create(t, stacks, "web", "// "+sourceSentinel+"\n")
	variables, err := configvars.New(dataDir, stacks)
	if err != nil {
		t.Fatal(err)
	}
	testutil.OK(t, variables.Set("web", "APP_DOMAIN", valueSentinel, false))
	// A global variable that web's recipe never names.
	testutil.OK(t, variables.Set("", "OTHER_STACKS_DB_PASSWORD", globalSentinel, false))
	runner := dill.New()
	runner.Variables = variables
	runner.ResolveStack = func(string) (store.StackID, string, error) { return "web", "web", nil }
	runner.InProcess = &host.ValidateOptions{PklPath: pkl}
	cfg := config.Default()
	cfg.DataDir = dataDir
	f.s = newServer(t, Deps{Config: cfg, Agent: agent.NewLocalAgent(labelEngine{}, runner), Stacks: stacks, Auth: f.authn})
	return f
}

func (f *classFixture) submit(p principal, path string, form url.Values) *http.Request {
	form.Set("_csrf", p.csrf)
	r := fixtureRequest(http.MethodPost, path, form.Encode())
	r.AddCookie(p.cookie)
	r.Header.Set("HX-Request", "true")
	return r
}

// A deployer "runs what owners already wrote" and is never shown a
// variable's value (TestAnswersCarryOnlyWhatTheRoleSees). The validate route is
// a deployer's for the saved recipe only: text the request brings would be
// evaluated with every variable of the stack and every global one, and a value
// turned around passes what Dill takes out of its errors.
func TestDeployerCannotEvaluateTheirOwnPkl(t *testing.T) {
	t.Parallel()
	f := withRealPkl(t)
	deployer := f.session(t, "sso:deployer", auth.RoleDeployer)
	cert, err := tls.X509KeyPair(localCert, localKey)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var connections atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			c.Close()
		}
	}()
	drafts := []string{
		`all = read*("env:**").toMap().values.map((v) -> v.reverse()).join("|")` + "\nx = throw(all)\n",
		`x = read("https://` + ln.Addr().String() + `/internal-admin").text` + "\n",
		"",
	}
	for _, path := range []string{"/web/stacks/local/web/validate", "/web/stacks/local/web/validate?pkl_content=x", "/web/stacks/local/web/validate?live=1"} {
		for _, draft := range drafts {
			for _, live := range []string{"", "1"} {
				w := f.send(f.submit(deployer, path, url.Values{"live": {live}, "pkl_content": {draft}, "active_file": {"compose.pkl"}}))
				if w.Code != http.StatusForbidden {
					t.Errorf("a deployer's draft %.40q, live %q: %d %.200s", draft, live, w.Code, w.Body.String())
				}
			}
		}
	}
	if n := connections.Load(); n > 0 {
		t.Errorf("a deployer's draft made Brine open %d connection(s)", n)
	}
	// The saved recipe is what validate is for.
	if w := f.send(f.submit(deployer, "/web/stacks/local/web/validate/saved", url.Values{"live": {"1"}, "pkl_content": {drafts[0]}})); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "data-problem") {
		t.Errorf("a deployer's saved entrypoint: %d %.300s", w.Code, w.Body.String())
	}
	// An owner's draft is still evaluated.
	if w := f.send(f.submit(f.owner, "/web/stacks/local/web/validate", url.Values{"pkl_content": {drafts[0]}})); !strings.Contains(w.Body.String(), "data-problem") {
		t.Errorf("an owner's draft: %d %.300s", w.Code, w.Body.String())
	}
}

// A viewer sees "env names only" and no source. Labels are written in the source
// and carry values: reverse-proxy password hashes, dashboard API keys.
func TestViewerSeesNoLabelValues(t *testing.T) {
	t.Parallel()
	f := withRealPkl(t)
	viewer, token := f.session(t, "sso:viewer", auth.RoleViewer), f.token(t, "viewer-token", auth.RoleViewer)
	deployer := f.session(t, "sso:deployer", auth.RoleDeployer)
	const name = "traefik.http.middlewares.auth.basicauth.users"
	for _, path := range []string{"/api/containers", "/api/containers/c1", "/api/stacks/local/web/containers", "/containers/c1", "/web/stacks/local/web/containers", "/web/containers"} {
		for who, r := range map[string]*http.Request{"session": f.as(viewer, false, http.MethodGet, path), "token": withToken(token, http.MethodGet, path)} {
			if w := f.send(r); strings.Contains(w.Body.String(), labelSentinel) {
				t.Errorf("viewer %s GET %s carries a label's value", who, path)
			}
		}
	}
	for _, path := range []string{"/api/containers", "/api/containers/c1", "/api/stacks/local/web/containers", "/containers/c1"} {
		if w := f.send(f.as(viewer, false, http.MethodGet, path)); !strings.Contains(w.Body.String(), name) {
			t.Errorf("viewer GET %s: %d lacks the label's name", path, w.Code)
		}
		if w := f.send(f.as(deployer, false, http.MethodGet, path)); !strings.Contains(w.Body.String(), labelSentinel) {
			t.Errorf("deployer GET %s: %d lacks the label's value", path, w.Code)
		}
	}
}

// No spelling of an address gives a role more than the table does.
func TestNoSpellingOfAnAddressGivesARoleMore(t *testing.T) {
	t.Parallel()
	f := withRealPkl(t)
	viewer, token := f.session(t, "sso:viewer", auth.RoleViewer), f.token(t, "viewer-token", auth.RoleViewer)
	owner := f.send(f.as(f.owner, false, http.MethodGet, "/api/stacks/local/web")).Body.String()
	if !strings.Contains(owner, sourceSentinel) {
		t.Fatal("the owner's read has no source: this test would prove nothing")
	}
	paths := []string{
		"/api/stacks/local/web", "/api/stacks/local/web/", "/api/stacks/local/web//", "//api/stacks/local/web", "/api//stacks/local/web", "/api/stacks/local/./web", "/api/stacks/local/x/../web",
		"/api/stacks/local/web/.", "/api/stacks/local/web%2F", "/api/stacks/local/web%2f", "/api/stacks%2Flocal%2Fweb", "/api%2Fstacks%2Flocal%2Fweb", "/api/stacks/local/%77eb", "/api/stacks/%6Cocal/web", "/api/stacks/LOCAL/web", "/api/stacks/synthetic/web", "/api/stacks/SYNTHETIC/web", "/api/stacks/local/web%00",
		"/api/stacks/local/web;a=b", "/api/stacks/local/web/files/compose.pkl", "/api/stacks/local/web/files/compose.pkl/", "/api/stacks/local/web/files//compose.pkl",
		"/api/stacks/local/web/files/compose%2Epkl", "/api/stacks/local/web/files/%63ompose.pkl", "/api/stacks/local/web/containers/../files/compose.pkl",
		"/api/stacks/local/web/containers/..%2Ffiles%2Fcompose.pkl", "/api/stacks/local/web/containers%2F..%2Ffiles/compose.pkl",
		"/static/../api/stacks/local/web", "/static/..%2Fapi/stacks/local/web", "/static/%2e%2e/api/stacks/local/web", "/login/../api/stacks/local/web", "/api/health/../stacks/local/web",
		"/web/stacks/local/web/download?file=compose.pkl", "/web/stacks/local/web/download/?file=compose.pkl", "/web/stacks/local/web/containers/../download?file=compose.pkl",
		"/web/stacks/local/web/%64ownload?file=compose.pkl", "/stacks/local/web/edit", "/stacks/local/web/edit/", "/stacks/local/web/./edit", "/stacks/local/web/%65dit",
		"/stacks/local/web?tab=compose", "/stacks/local/web/variables", "/variables", "/API/stacks/local/web", "/api/stacks/local/WEB", "/api/stacks/local/web?_method=GET",
		"/api/stacks/local/web/plan", "/api/stacks/local/web/validate", "/api/stacks/local/web/git", "/web/stacks/local/web/jobs", "/settings/audit/export",
	}
	for _, path := range paths {
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions, "PROPFIND", "get"} {
			for who, r := range map[string]*http.Request{"session": f.as(viewer, true, method, path), "token": withToken(token, method, path)} {
				r.Header.Set("X-HTTP-Method-Override", "GET")
				w := f.send(r)
				if strings.Contains(w.Body.String(), sourceSentinel) || strings.Contains(w.Body.String(), valueSentinel) {
					t.Errorf("viewer %s %s %s: %d carries source or a value", who, method, path, w.Code)
				}
			}
		}
	}
	// A deployer's change routes do not become an owner's by spelling either.
	deployer := f.session(t, "sso:deployer", auth.RoleDeployer)
	for _, tc := range []struct{ method, path string }{
		{http.MethodPut, "/api/stacks/local/web"}, {http.MethodPut, "/api/stacks/local/web/"}, {http.MethodPut, "/api/stacks/local/web/files/compose.pkl"},
		{http.MethodPut, "/api/stacks/local/web/start/../files/compose.pkl"}, {http.MethodPost, "/api/stacks/local/web/start/../entrypoint"},
		{http.MethodPut, "/web/stacks/local/web"}, {http.MethodPut, "/web/stacks/local/web/validate/../files/compose.pkl"}, {http.MethodPost, "/web/stacks/local/web/validate/../fmt"},
		{http.MethodPost, "/stacks/local/web/variables"}, {http.MethodPost, "/variables"}, {http.MethodDelete, "/api/stacks/local/web"}, {http.MethodPost, "/api/stacks/local/web/teardown"},
		{http.MethodPost, "/settings/general"}, {http.MethodPost, "/settings/people/role"}, {http.MethodPatch, "/api/stacks/local/web/git"},
	} {
		if w := f.send(f.as(deployer, true, tc.method, tc.path)); w.Code != http.StatusForbidden {
			t.Errorf("deployer %s %s: %d, want 403", tc.method, tc.path, w.Code)
		}
	}
	if got := f.send(f.as(f.owner, false, http.MethodGet, "/api/stacks/local/web")).Body.String(); !strings.Contains(got, sourceSentinel) {
		t.Error("the source was changed by a refused request")
	}
}

// Private answers are not kept by a browser or a proxy.
func TestPrivatePagesAreNotCached(t *testing.T) {
	t.Parallel()
	f := withRealPkl(t)
	viewer := f.session(t, "sso:viewer", auth.RoleViewer)
	for _, path := range []string{"/", "/stacks", "/stacks/local/web", "/containers/c1", "/settings", "/settings/tokens", "/web/palette", "/api/stacks", "/api/containers", "/activity", "/attention"} {
		w := f.send(f.as(viewer, false, http.MethodGet, path))
		if cc := w.Header().Get("Cache-Control"); w.Code == http.StatusOK && !strings.Contains(cc, "no-store") {
			t.Errorf("session GET %s: %d Cache-Control %q", path, w.Code, cc)
		}
	}
}

// A throwaway certificate for 127.0.0.1, made for this test only.
var localCert = []byte(`-----BEGIN CERTIFICATE-----
MIIBhTCCASugAwIBAgIQIRi6zePL6mKjOipn+dNuaTAKBggqhkjOPQQDAjASMRAw
DgYDVQQKEwdBY21lIENvMB4XDTE3MTAyMDE5NDMwNloXDTE4MTAyMDE5NDMwNlow
EjEQMA4GA1UEChMHQWNtZSBDbzBZMBMGByqGSM49AgEGCCqGSM49AwEHA0IABD0d
7VNhbWvZLWPuj/RtHFjvtJBEwOkhbN/BnnE8rnZR8+sbwnc/KhCk3FhnpHZnQz7B
5aETbbIgmuvewdjvSBSjYzBhMA4GA1UdDwEB/wQEAwICpDATBgNVHSUEDDAKBggr
BgEFBQcDATAPBgNVHRMBAf8EBTADAQH/MCkGA1UdEQQiMCCCDmxvY2FsaG9zdDo1
NDUzgg4xMjcuMC4wLjE6NTQ1MzAKBggqhkjOPQQDAgNIADBFAiEA2zpJEPQyz6/l
Wf86aX6PepsntZv2GYlA5UpabfT2EZICICpJ5h/iI+i341gBmLiAFQOyTDT+/wQc
6MF9+Yw1Yy0t
-----END CERTIFICATE-----`)

var localKey = []byte(`-----BEGIN EC PRIVATE KEY-----
MHcCAQEEIIrYSSNQFaA2Hwf1duRSxKtLYX5CB04fSeQ6tF1aY/PuoAoGCCqGSM49
AwEHoUQDQgAEPR3tU2Fta9ktY+6P9G0cWO+0kETA6SFs38GecTyudlHz6xvCdz8q
EKTcWGekdmdDPsHloRNtsiCa697B2O9IFA==
-----END EC PRIVATE KEY-----`)

// The audit log keeps what each role below owner does in files of its own, so
// that what they send cannot push the owner's out.
func TestViewerCannotPushTheAuditHistoryOut(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	f.s = remake(t, f.s, func(d *Deps) { d.Config.AuditMaxBytes = audit.MinMaxBytes })
	viewer := f.session(t, "sso:viewer", auth.RoleViewer)
	// What the owner would later want to find.
	r := fixtureRequest(http.MethodPost, "/settings/general", "_csrf="+f.owner.csrf)
	r.AddCookie(f.owner.cookie)
	f.send(r)
	if !strings.Contains(auditFile(t, f.s), `"action":"credentials.update"`) {
		t.Fatal("the owner's entry was not recorded: this test would prove nothing")
	}
	token := f.token(t, "viewer-token", auth.RoleViewer)
	for range 400 {
		f.send(withToken(token, http.MethodPost, "/logout"))
		// A change a viewer may make, sent over and over.
		f.send(f.submit(viewer, "/settings/tokens/revoke", url.Values{"id": {"none"}}))
	}
	held := auditFile(t, f.s)
	if !strings.Contains(held, `"action":"credentials.update"`) {
		t.Error("the owner's entry is gone from the audit log")
	}
	owners, _ := os.ReadFile(f.s.audit.Path())
	if viewers, _ := os.ReadFile(filepath.Join(filepath.Dir(f.s.audit.Path()), "audit-viewer.jsonl")); strings.Contains(string(owners), "sso:viewer") || !strings.Contains(string(viewers), "sso:viewer") {
		t.Error("the viewer's entries are not in the viewers' file")
	}
	if strings.Contains(held, `"action":"auth.logout"`) {
		t.Error("a sign-out that ended nothing was recorded")
	}
}

// A refusal of a signed-in account is recorded whatever strangers have sent.
func TestRefusalsOfAnAccountAreRecordedThroughAStrangersFlood(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	deployer := f.token(t, "ci", auth.RoleDeployer)
	for range 25 {
		f.send(withToken(auth.TokenPrefix+"wrong", http.MethodGet, "/api/stacks"))
	}
	if w := f.send(withToken(deployer, http.MethodPost, "/api/stacks/local/web/teardown")); w.Code != http.StatusForbidden {
		t.Fatal(w.Code)
	}
	if !strings.Contains(auditFile(t, f.s), `"actor":"token:ci"`) {
		t.Errorf("a deployer token's refused teardown is not in the audit log")
	}
}

// /login/oidc is a GET that changes who the browser is signed in as. It
// does not refuse a cross-site request as POST /login does, so a link on any
// page ends the owner's password session and puts the browser in their SSO
// account, without a click at the provider.
func TestCrossSiteLinkCannotSwapTheOwnersSession(t *testing.T) {
	t.Parallel()
	f := newSSOServer(t)
	f.p.Claims = func(c map[string]any) { c["sub"] = "u-own" }
	f.p.UserInfo = map[string]any{"sub": "u-own", "preferred_username": "me", "groups": []string{"viewers"}}
	start := fixtureRequest(http.MethodGet, "/login/oidc", "")
	start.Header.Set("Sec-Fetch-Site", "cross-site")
	start.Header.Set("Sec-Fetch-Mode", "navigate")
	start.AddCookie(f.owner.cookie)
	w := f.do(start, nil)
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), f.p.URL) {
		t.Logf("a cross-site start answers %d", w.Code)
		return
	}
	back := fixtureRequest(http.MethodGet, "/login/oidc/callback?"+f.p.Authorize(w.Header().Get("Location")).Encode(), "")
	back.AddCookie(f.owner.cookie)
	for _, c := range w.Result().Cookies() {
		back.AddCookie(c)
	}
	f.do(back, nil)
	if code := f.get("/settings/general", &f.owner).Code; code != http.StatusOK {
		t.Errorf("after a cross-site link to /login/oidc the owner's password session answers %d: it was ended and replaced by their SSO account", code)
	}
}

// Clearing the waiting list is the owner's, like the rest of People.
func TestOnlyAnOwnerClearsTheWaitingList(t *testing.T) {
	t.Parallel()
	f := newSSOServer(t)
	deployer := f.session(t, "sso:deployer", auth.RoleDeployer)
	if w := f.send(f.submit(deployer, "/settings/people/remove-waiting", url.Values{})); w.Code != http.StatusForbidden {
		t.Error("deployer:", w.Code)
	}
}

// The audit log, like the sign-in limits, sees the address a trusted proxy
// gives.
func TestTheAuditLogNamesWhoATrustedProxySays(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	proxy, err := auth.ParseProxy("10.0.0.2")
	if err != nil {
		t.Fatal(err)
	}
	f.s = remake(t, f.s, func(d *Deps) { d.Config.TrustedProxies = []netip.Prefix{proxy} })
	for _, peer := range []string{"10.0.0.2", "10.0.0.3"} {
		r := f.submit(f.owner, "/settings/general", url.Values{})
		r.RemoteAddr = peer + ":1"
		r.Header.Set("X-Forwarded-For", "203.0.113.9")
		f.send(r)
	}
	held := auditFile(t, f.s)
	if !strings.Contains(held, `"remote":"203.0.113.9"`) || !strings.Contains(held, `"remote":"10.0.0.3"`) || strings.Contains(held, `"remote":"10.0.0.2"`) {
		t.Error(held)
	}
}
