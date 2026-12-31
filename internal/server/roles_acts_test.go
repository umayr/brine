package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/testutil"
)

const (
	sourceSentinel = "SENTINEL-source-text"
	valueSentinel  = "SENTINEL-variable-value"
)

// quietEngine answers the inventory with one stack container. Anything else it
// is asked panics, which the router turns into a 500.
type quietEngine struct{ engine.Engine }

func (quietEngine) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	return []engine.ContainerInfo{{ID: "c1", Name: "web-app-1", Stack: "web", State: "running", Labels: map[string]string{"dill.stack": "web"}}}, nil
}

func (quietEngine) InspectContainer(ctx context.Context, _ string) (*engine.ContainerInfo, error) {
	list, _ := quietEngine{}.ListContainers(ctx)
	return &list[0], nil
}

func (quietEngine) ContainerLogs(context.Context, string, bool, int) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}

func (quietEngine) ListImages(context.Context) ([]engine.ImageInfo, error) { return nil, nil }

// withStack is the class fixture with a stack that holds source and a variable.
func withStack(t *testing.T) *classFixture {
	t.Helper()
	f := newClassFixture(t)
	dataDir := t.TempDir()
	stacks := testutil.Stacks(t, dataDir)
	testutil.Create(t, stacks, "web", "// "+sourceSentinel+"\n")
	variables, err := configvars.New(dataDir, stacks)
	if err != nil {
		t.Fatal(err)
	}
	testutil.OK(t, variables.Set("web", "APP_DOMAIN", valueSentinel, false))
	runner := dill.New()
	runner.Variables = variables
	cfg := config.Default()
	cfg.DataDir = dataDir
	f.s = newServer(t, Deps{Config: cfg, Agent: agent.NewLocalAgent(quietEngine{}, runner), Stacks: stacks, Auth: f.authn})
	return f
}

func (f *classFixture) send(r *http.Request) *httptest.ResponseRecorder {
	// Only so that an answer without an end fails the test: a repository's git
	// commands take seconds on a busy machine.
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	w := httptest.NewRecorder()
	f.s.router.ServeHTTP(w, r.WithContext(ctx))
	return w
}

// What a page hides, no answer to that account carries: every page, partial and
// API read a viewer reaches is free of the stack's source and values, and a
// deployer's of its values.
func TestAnswersCarryOnlyWhatTheRoleSees(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	accounts := map[auth.Role][]func(path string) *http.Request{}
	for _, role := range []auth.Role{auth.RoleViewer, auth.RoleDeployer, auth.RoleOwner} {
		p, token := f.session(t, "sso:"+role.String(), role), f.token(t, role.String()+"-token", role)
		accounts[role] = []func(string) *http.Request{
			func(path string) *http.Request { return f.as(p, false, http.MethodGet, path) },
			func(path string) *http.Request { return withToken(token, http.MethodGet, path) },
		}
	}
	page := f.send(accounts[auth.RoleOwner][0]("/stacks/local/web")).Body.String()
	values := f.send(accounts[auth.RoleOwner][0]("/web/stacks/local/web/variables")).Body.String()
	if !strings.Contains(page, sourceSentinel) || !strings.Contains(values, valueSentinel) {
		t.Fatal("the owner is shown neither: this test would prove nothing")
	}
	var paths []string
	for _, route := range walkRoutes(t, f.s) {
		method, pattern, _ := strings.Cut(route, " ")
		if method != http.MethodGet || classRank[routeClasses[route]] == 0 {
			continue
		}
		path := strings.NewReplacer("{name}", "web", "{filename}", "compose.pkl", "{id}", "c1").Replace(pattern)
		paths = append(paths, routePath(path))
	}
	for _, path := range append(paths, "/stacks/local/web?tab=compose", "/stacks/local/web?tab=variables") {
		for role, forbidden := range map[auth.Role][]string{auth.RoleViewer: {sourceSentinel, valueSentinel}, auth.RoleDeployer: {valueSentinel}} {
			for _, as := range accounts[role] {
				body := f.send(as(path)).Body.String()
				for _, secret := range forbidden {
					if strings.Contains(body, secret) {
						t.Errorf("%s GET %s carries %s", role, path, secret)
					}
				}
			}
		}
	}
	// The page a viewer gets offers nothing it may not do.
	viewer := f.send(accounts[auth.RoleViewer][0]("/stacks/local/web")).Body.String()
	for _, control := range []string{`id="host-plan-button"`, `id="stack-delete-button"`, "panel-Compose", "panel-Variables", "/stacks/local/web/edit"} {
		if strings.Contains(viewer, control) {
			t.Errorf("viewer's stack page has %s", control)
		}
	}
	deployer := f.send(accounts[auth.RoleDeployer][0]("/stacks/local/web")).Body.String()
	if !strings.Contains(deployer, `id="host-plan-button"`) || !strings.Contains(deployer, "panel-Compose") {
		t.Error("deployer's stack page lacks Plan or Compose")
	}
	for _, control := range []string{`id="stack-delete-button"`, "panel-Variables", "/stacks/local/web/edit"} {
		if strings.Contains(deployer, control) {
			t.Errorf("deployer's stack page has %s", control)
		}
	}
}

// The Variables tab reads its values when it is opened, from an address that is
// the owner's, as the tab is. A save that fails answers with the page that says
// why, the values on it.
func TestTheVariablesTabIsReadByTheOwnerAlone(t *testing.T) {
	logs := captureLog(t)
	f := withStack(t)
	const address = "/web/stacks/local/web/variables"
	page := f.send(f.as(f.owner, false, http.MethodGet, "/stacks/local/web")).Body.String()
	if !strings.Contains(page, `hx-get="`+address+`"`) || strings.Contains(page, valueSentinel) {
		t.Fatal("the page does not leave the values for the tab to read")
	}

	anonymous := fixtureRequest(http.MethodGet, address, "")
	anonymous.Header.Set("Accept", "application/json")
	refused := map[string]*http.Request{
		"propose token":                   withToken(f.proposeToken(t, "agent", "web"), http.MethodGet, address),
		"propose token for another stack": withToken(f.proposeToken(t, "another-agent", "other"), http.MethodGet, address),
	}
	for _, role := range []auth.Role{auth.RoleViewer, auth.RoleDeployer} {
		refused[role.String()+" session"] = f.as(f.session(t, "sso:"+role.String(), role), false, http.MethodGet, address)
		refused[role.String()+" token"] = withToken(f.token(t, role.String()+"-token", role), http.MethodGet, address)
	}
	for who, r := range refused {
		if w := f.send(r); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), valueSentinel) {
			t.Errorf("%s: %d %s", who, w.Code, w.Body.String())
		}
	}
	if w := f.send(anonymous); w.Code != http.StatusUnauthorized || strings.Contains(w.Body.String(), valueSentinel) {
		t.Errorf("signed out: %d %s", w.Code, w.Body.String())
	}

	w := f.send(f.as(f.owner, false, http.MethodGet, address))
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), valueSentinel) || !strings.Contains(w.Body.String(), `value="`+f.owner.csrf+`"`) {
		t.Errorf("owner: %d %v %s", w.Code, w.Header(), w.Body.String())
	}
	if w := f.send(f.as(f.owner, false, http.MethodGet, "/web/stacks/local/gone/variables")); w.Code != http.StatusNotFound {
		t.Errorf("a stack that is not there: %d", w.Code)
	}

	save := f.as(f.owner, true, http.MethodPost, "/stacks/local/web/variables")
	form := url.Values{"name": {"not a name"}, "value": {"1"}, "action": {"save"}}.Encode()
	save.Body, save.ContentLength = io.NopCloser(strings.NewReader(form)), int64(len(form))
	save.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	failed := f.send(save)
	if body := failed.Body.String(); failed.Code != http.StatusBadRequest || !strings.Contains(body, `data-initial-tab="variables"`) || !strings.Contains(body, valueSentinel) || strings.Contains(body, `hx-get="`+address+`"`) {
		t.Errorf("a save that failed: %d %s", failed.Code, body)
	}

	if strings.Contains(logs.String()+auditFile(t, f.s), valueSentinel) {
		t.Error("a value reached a log")
	}
}

// Which secrets lack a value is the Variables tab's to say, which is the
// owner's: nobody below is given the line or asks for it.
func TestOnlyAnOwnerReadsWhichSecretsAreNeeded(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	for role, allowed := range map[auth.Role]bool{auth.RoleViewer: false, auth.RoleDeployer: false, auth.RoleOwner: true} {
		who := f.session(t, "sso:"+role.String(), role)
		page := f.send(f.as(who, false, http.MethodGet, "/stacks/local/web")).Body.String()
		if got := strings.Contains(page, "needed-secrets"); got != allowed {
			t.Errorf("%s: page reads the line %v", role, got)
		}
		w := f.send(f.as(who, false, http.MethodGet, "/web/stacks/local/web/needed-secrets"))
		if got := w.Code == http.StatusOK; got != allowed || !allowed && w.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", role, w.Code, w.Body.String())
		}
	}
}

// Activity links the audit log for the owner, who alone may read it.
func TestActivityLinksTheAuditLogForTheOwner(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	for _, role := range []auth.Role{auth.RoleViewer, auth.RoleDeployer, auth.RoleOwner} {
		page := f.send(f.as(f.session(t, "sso:"+role.String(), role), false, http.MethodGet, "/activity"))
		if page.Code != http.StatusOK || strings.Contains(page.Body.String(), "Changes to Brine") != (role == auth.RoleOwner) {
			t.Errorf("%s: %d", role, page.Code)
		}
	}
}

// An emergency stop goes past Dill, so it is the owner's, though stopping a
// container is a deployer's. The refusal is in the audit log without the token.
func TestEmergencyStopIsTheOwners(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	session := f.session(t, "sso:deployer", auth.RoleDeployer)
	token := f.token(t, "ci", auth.RoleDeployer)
	for name, r := range map[string]*http.Request{
		"api": withToken(token, http.MethodPost, "/api/containers/c1/stop?emergency=true"),
		"form": func() *http.Request {
			r := fixtureRequest(http.MethodPost, "/web/containers/c1/stop", "emergency=1&_csrf="+session.csrf)
			r.AddCookie(session.cookie)
			return r
		}(),
	} {
		if w := f.send(r); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	log := auditFile(t, f.s)
	for _, want := range []string{`"actor":"token:ci"`, `"actor":"sso:deployer"`, `"result":"refused"`} {
		if !strings.Contains(log, want) {
			t.Errorf("audit log lacks %s:\n%s", want, log)
		}
	}
	if strings.Contains(log, token) {
		t.Error("the token is in the audit log")
	}
}

// A refused read and an unknown token are recorded by the route, never by what
// was asked for or presented.
func TestRefusedReadsAreAudited(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	token := f.token(t, "wall", auth.RoleViewer)
	const wrong = auth.TokenPrefix + "not-a-real-token"
	if w := f.send(withToken(token, http.MethodGet, "/api/stacks/local/web?q=SENTINEL-query")); w.Code != http.StatusForbidden {
		t.Fatal(w.Code)
	}
	if w := f.send(withToken(wrong, http.MethodGet, "/api/stacks")); w.Code != http.StatusUnauthorized {
		t.Fatal(w.Code)
	}
	f.send(withToken(token, http.MethodGet, "/api/containers"))
	log := auditFile(t, f.s)
	if n := strings.Count(log, `"action":"auth.refused"`); n != 2 {
		t.Errorf("%d refusals recorded, want 2:\n%s", n, log)
	}
	if !strings.Contains(log, `"actor":"token:wall"`) || !strings.Contains(log, `"object":"/api/stacks/{host}/{name}`) {
		t.Errorf("refusal does not say who and what:\n%s", log)
	}
	for _, secret := range []string{token, wrong, "SENTINEL-query"} {
		if strings.Contains(log, secret) {
			t.Errorf("audit log carries %s", secret)
		}
	}
}
