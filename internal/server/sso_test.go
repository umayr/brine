package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/auth/oidctest"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/testutil"
)

var providerRoutes = []string{
	"GET /login/oidc", "GET /login/oidc/callback", "GET /settings/people/access",
	"POST /settings/people/access", "POST /settings/people/disable", "POST /settings/people/enable", "POST /settings/people/remove", "POST /settings/people/remove-waiting", "POST /settings/people/role",
}

type ssoServer struct {
	*classFixture
	p *oidctest.Provider
}

func newSSOServer(t *testing.T, with ...func(*config.Config)) *ssoServer {
	t.Helper()
	return ssoServerOf(t, auth.OIDCConfig{OwnerGroup: "owners", ViewerGroup: "viewers"}, with...)
}

// ssoServerOf is newSSOServer with the groups of cfg, or none for roles given in
// People.
func ssoServerOf(t *testing.T, oidc auth.OIDCConfig, with ...func(*config.Config)) *ssoServer {
	t.Helper()
	root := backupTestRoot(t)
	dataDir := filepath.Join(root, "data")
	testutil.OK(t, os.Mkdir(dataDir, 0700))
	authn, creds, _, err := auth.NewWithCredentials(auth.Config{}, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	testutil.OK(t, authn.EnablePeople(dataDir))
	p := oidctest.New(t)
	secret := filepath.Join(root, "client-secret")
	testutil.Write(t, secret, oidctest.ClientSecret)
	oidc.PublicURL, oidc.Issuer, oidc.ClientID, oidc.ClientSecretFile = "http://127.0.0.1:8080", p.URL, oidctest.ClientID, secret
	if err := authn.EnableOIDC(oidc); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.DataDir, cfg.BackupDir = dataDir, filepath.Join(root, "backups")
	for _, set := range with {
		set(cfg)
	}
	f := &classFixture{authn: authn, ownerToken: creds.APIToken, password: creds.Password}
	f.s = newServer(t, Deps{Config: cfg, Agent: agent.NewLocalAgent(quietEngine{}, nil), Auth: authn})
	f.owner = f.signIn(t, creds.User, creds.Password)
	return &ssoServer{f, p}
}

func (f *ssoServer) do(r *http.Request, as *principal) *httptest.ResponseRecorder {
	if as != nil {
		r.AddCookie(as.cookie)
		r.Header.Set("X-CSRF-Token", as.csrf)
	}
	w := httptest.NewRecorder()
	f.s.router.ServeHTTP(w, r)
	return w
}

func (f *ssoServer) get(path string, as *principal) *httptest.ResponseRecorder {
	return f.do(fixtureRequest(http.MethodGet, path, ""), as)
}

func (f *ssoServer) post(path string, form url.Values, as *principal) *httptest.ResponseRecorder {
	return f.do(fixtureRequest(http.MethodPost, path, form.Encode()), as)
}

// sso signs a person in through the provider.
func (f *ssoServer) sso(t *testing.T, sub, name, group string) (principal, *httptest.ResponseRecorder) {
	t.Helper()
	f.p.Claims = func(c map[string]any) { c["sub"] = sub }
	f.p.UserInfo = map[string]any{"sub": sub, "preferred_username": name, "name": `<script>alert("` + name + `")</script>`, "groups": []string{group}}
	start := f.get("/login/oidc", nil)
	if start.Code != http.StatusSeeOther {
		t.Fatal("start:", start.Code, start.Body)
	}
	r := fixtureRequest(http.MethodGet, "/login/oidc/callback?"+f.p.Authorize(start.Header().Get("Location")).Encode(), "")
	for _, c := range start.Result().Cookies() {
		r.AddCookie(c)
	}
	w := f.do(r, nil)
	var p principal
	for _, c := range w.Result().Cookies() {
		if c.Name == auth.SessionCookie {
			p.cookie = c
		}
	}
	if p.cookie != nil {
		page := fixtureRequest(http.MethodGet, "/settings", "")
		page.AddCookie(p.cookie)
		found := regexp.MustCompile(`name="_csrf" value="([^"]+)"|"X-CSRF-Token": ?"([^"]+)"|csrf-token" content="([^"]+)"`).FindStringSubmatch(f.do(page, nil).Body.String())
		for _, v := range found[min(1, len(found)):] {
			p.csrf += v
		}
		if p.csrf == "" {
			t.Fatal("no CSRF token on the page")
		}
	}
	return p, w
}

func (f *ssoServer) entries(t *testing.T) []audit.Entry {
	t.Helper()
	page, err := f.s.audit.Read("", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	return page.Entries
}

func TestProviderRoutesExistOnlyWithAProvider(t *testing.T) {
	t.Parallel()
	plain := newClassFixture(t)
	without := walkRoutes(t, plain.s)
	f := newSSOServer(t)
	var added []string
	for _, route := range walkRoutes(t, f.s) {
		if !slices.Contains(without, route) {
			added = append(added, route)
		}
	}
	slices.Sort(added)
	for _, route := range added {
		if _, ok := audit.Routes[route]; strings.HasPrefix(route, "POST ") && !ok {
			t.Error("not audited:", route)
		}
	}
	if !slices.Equal(added, providerRoutes) {
		t.Fatal("a provider adds", added)
	}
	// Without one, those addresses are like any other that is not there.
	for _, path := range []string{"/login/oidc", "/login/oidc/callback?code=x"} {
		w := httptest.NewRecorder()
		plain.s.router.ServeHTTP(w, fixtureRequest(http.MethodGet, path, ""))
		if w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/login?next=") {
			t.Fatal(path, w.Code)
		}
	}
	if page, err := plain.s.audit.Read("", 0, 10); err != nil || slices.ContainsFunc(page.Entries, func(e audit.Entry) bool { return e.Action == "auth.sso" }) {
		t.Fatal("a sign-in was recorded without a provider", err)
	}
	w := httptest.NewRecorder()
	plain.s.router.ServeHTTP(w, fixtureRequest(http.MethodGet, "/login", ""))
	if strings.Contains(w.Body.String(), "/login/oidc") {
		t.Fatal("a provider button without a provider")
	}
	// People then lists the owner, and says how others get in.
	r := fixtureRequest(http.MethodGet, "/settings/people", "")
	r.AddCookie(plain.owner.cookie)
	w = httptest.NewRecorder()
	plain.s.router.ServeHTTP(w, r)
	page := w.Body.String()
	for _, want := range []string{"Local password", `aria-controls="let-in"`, "--oidc-issuer"} {
		if w.Code != http.StatusOK || !strings.Contains(page, want) {
			t.Error(w.Code, "People lacks", want)
		}
	}
	if strings.Contains(page, "not readable") || strings.Contains(page, `action="/settings/people/`) {
		t.Error("without a provider People is unreadable, or offers a change")
	}
}

func TestPeopleAreOnlyTheOwners(t *testing.T) {
	t.Parallel()
	f := newSSOServer(t)
	person, _ := f.sso(t, "u-v", "vic", "viewers")
	viewer, deployer := f.session(t, "sso:x", auth.RoleViewer), f.session(t, "sso:y", auth.RoleDeployer)
	for name, as := range map[string]*principal{"viewer": &viewer, "deployer": &deployer, "person": &person} {
		if code := f.get("/settings/people", as).Code; code != http.StatusForbidden {
			t.Error(name, "reads People:", code)
		}
		if code := f.post("/settings/people/disable", url.Values{"handle": {"sso:vic"}}, as).Code; code != http.StatusForbidden {
			t.Error(name, "changes People:", code)
		}
	}
	r := fixtureRequest(http.MethodGet, "/settings/people", "")
	r.Header.Set("Authorization", "Bearer "+f.ownerToken)
	if body := f.do(r, nil).Body.String(); strings.Contains(body, "sso:vic") {
		t.Error("a token sees who signed in")
	}
	r = fixtureRequest(http.MethodPost, "/settings/people/disable", "handle=sso:vic")
	r.Header.Set("Authorization", "Bearer "+f.ownerToken)
	if code := f.do(r, nil).Code; code != http.StatusForbidden {
		t.Error("a token changes People:", code)
	}
	if code := f.do(fixtureRequest(http.MethodPost, "/settings/people/disable", "handle=sso:vic"), &principal{cookie: f.owner.cookie, csrf: "wrong"}).Code; code != http.StatusForbidden {
		t.Error("without the CSRF token:", code)
	}
}

func TestOnlyOwnersLearnOfWhoWaits(t *testing.T) {
	t.Parallel()
	f := ssoServerOf(t, auth.OIDCConfig{})
	f.sso(t, "u-a", "alice", "")
	viewer, deployer := f.session(t, "sso:x", auth.RoleViewer), f.session(t, "sso:y", auth.RoleDeployer)
	for _, path := range []string{"/", "/attention"} {
		if body := f.get(path, &f.owner).Body.String(); !strings.Contains(body, "alice waits for access") {
			t.Error("the owner is not told on", path)
		}
		for name, as := range map[string]*principal{"viewer": &viewer, "deployer": &deployer} {
			w := f.get(path, as)
			if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "alice") {
				t.Error(name, "learns of who waits on", path, w.Code)
			}
		}
	}
	f.sso(t, "u-b", "bob", "")
	if body := f.get("/attention", &f.owner).Body.String(); !strings.Contains(body, "2 people wait for access") {
		t.Error("two who wait are not counted")
	}
}

func TestSignInThroughProviderOnTheServer(t *testing.T) {
	t.Parallel()
	f := newSSOServer(t)
	person, w := f.sso(t, "u-v", "vic", "viewers")
	if w.Code != http.StatusSeeOther || person.cookie == nil {
		t.Fatal(w.Code, w.Header())
	}
	entry := f.entries(t)[0]
	if entry.Action != "auth.sso" || entry.Actor != "sso:vic" || entry.Result != audit.ResultAccepted {
		t.Fatalf("sign-in entry: %+v", entry)
	}
	if _, w := f.sso(t, "u-c", "carol", "staff"); w.Header().Get("Location") != "/login?sso=nogroup" {
		t.Fatal(w.Header().Get("Location"))
	}
	entry = f.entries(t)[0]
	if entry.Action != "auth.sso" || entry.Actor != audit.Anonymous || entry.Result != audit.ResultRefused || entry.Object != "no matching group" {
		t.Fatalf("refused entry: %+v", entry)
	}

	// A viewer makes and revokes their own tokens, and sees nothing of People.
	page := f.get("/settings/tokens", &person).Body.String()
	if !strings.Contains(page, `href="/settings/tokens"`) || !strings.Contains(page, "New token") || strings.Contains(page, "/settings/people") ||
		strings.Contains(page, `value="owner"`) || strings.Contains(page, `name="password"`) {
		t.Fatal("a person's token page:", page)
	}
	made := f.post("/settings/tokens", url.Values{"name": {"vics"}, "role": {"viewer"}, "days": {"30"}}, &person)
	if made.Code != http.StatusOK || !strings.Contains(made.Body.String(), auth.TokenPrefix) {
		t.Fatal(made.Code, made.Body)
	}
	if code := f.post("/settings/general", url.Values{}, &person).Code; code != http.StatusForbidden {
		t.Fatal("general settings:", code)
	}
	palette := f.get("/web/palette", &person).Body.String()
	if !strings.Contains(palette, "/settings/tokens") || strings.Contains(palette, "/settings/people") {
		t.Fatal(palette)
	}
	// What may be typed follows the person: a viewer is offered nothing that changes.
	if !strings.Contains(palette, `"actions":["logs"]`) {
		t.Fatal("a viewer is offered actions", palette)
	}

	// The owner sees who is listed; what the provider sent is text.
	page = f.get("/settings/people", &f.owner).Body.String()
	theirs := f.get("/settings/people/access?handle=sso%3Avic", &f.owner).Body.String()
	for on, wants := range map[string][]string{
		page:   {`href="/settings/people/access?handle=sso%3Avic"`, "View · all stacks", "&lt;script&gt;", "Local password", `href="/settings/people"`},
		theirs: {"&lt;script&gt;", "u-v", `aria-label="Disable vic"`, "from the provider's groups"},
	} {
		for _, want := range wants {
			if !strings.Contains(on, want) {
				t.Error("People lacks", want)
			}
		}
		// The provider's groups give the roles, so nothing here offers to.
		for _, not := range []string{`<script>alert`, "carol", `name="role"`, "data-access"} {
			if strings.Contains(on, not) {
				t.Error("People shows", not)
			}
		}
	}
	if owner := f.get("/web/palette", &f.owner).Body.String(); !strings.Contains(owner, `"actions":["logs","plan","update","restart","stop","start","down","emergency stop","teardown","delete"`) {
		t.Error("the owner is not offered the actions", owner)
	}
	if !strings.Contains(f.get("/web/palette", &f.owner).Body.String(), "/settings/people") {
		t.Error("the palette lacks People")
	}
	if w := f.post("/settings/people/disable", url.Values{"handle": {"sso:vic"}}, &f.owner); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "View · all stacks · disabled") {
		t.Fatal(w.Code, w.Body)
	}
	if entry = f.entries(t)[0]; entry.Action != "person.disable" || entry.Result != audit.ResultAccepted {
		t.Fatalf("disable entry: %+v", entry)
	}
	if code := f.get("/settings", &person).Code; code == http.StatusOK {
		t.Fatal("the disabled person's session still works")
	}

	log, err := os.ReadFile(f.s.audit.Path())
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range f.p.Secrets {
		if strings.Contains(string(log), secret) {
			t.Fatal("the audit log holds a code or token")
		}
	}
}
