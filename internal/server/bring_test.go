package server

import (
	"context"
	"io"
	"log"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/composeproject"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
)

const appSentinel = "SENTINEL-environment-value"

// shopList is an app another tool runs, as the Containers page lists it.
type shopList struct{ quietEngine }

func (shopList) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	return []engine.ContainerInfo{{ID: "s1", Name: "shop-web-1", Image: "example/web:1", State: "running",
		Labels: map[string]string{composeproject.ProjectLabel: "shop", "com.docker.compose.service": "web"}}}, nil
}

func shopInput() composeproject.Input { return projectInput("shop", "web") }

// projectInput is a project whose services are all on its default network.
func projectInput(project string, services ...string) composeproject.Input {
	on := project + "_default"
	in := composeproject.Input{Project: project, Networks: map[string]network.Inspect{on: {Driver: "bridge",
		Labels: map[string]string{composeproject.ProjectLabel: project, "com.docker.compose.network": "default"}}}}
	for _, service := range services {
		in.Containers = append(in.Containers, composeproject.Container{Inspect: container.InspectResponse{
			ContainerJSONBase: &container.ContainerJSONBase{ID: project + service, Name: "/" + project + "-" + service + "-1", Image: "sha256:1", HostConfig: &container.HostConfig{NetworkMode: container.NetworkMode(on)}},
			Config: &container.Config{Image: "example/web:1", Env: []string{"API_TOKEN=" + appSentinel},
				Labels: map[string]string{composeproject.ProjectLabel: project, "com.docker.compose.service": service, "com.docker.compose.depends_on": ""}},
			NetworkSettings: &container.NetworkSettings{Networks: map[string]*network.EndpointSettings{on: {}}},
		}})
	}
	return in
}

// versionIn is the version a review sent with the app it shows.
func versionIn(t *testing.T, body string) string {
	t.Helper()
	found := regexp.MustCompile(`name="version" value="([0-9a-f]{32})"`).FindStringSubmatch(body)
	if found == nil {
		t.Fatalf("no version in %s", body)
	}
	return found[1]
}

type bringFixture struct {
	*classFixture
	engine *hosttest.Engine
	logs   strings.Builder
}

// newBringFixture is withStack whose own agent is the real one, over an engine
// that has the project "shop".
func newBringFixture(t *testing.T, access agentapi.Access) *bringFixture {
	t.Helper()
	f := &bringFixture{classFixture: withStack(t), engine: hosttest.NewEngine("own")}
	f.engine.Projects = map[string]composeproject.Input{"shop": shopInput()}
	allowed := func() agentapi.Access { return access }
	local, err := agentlink.ServeLocal(&agenthost.Service{Version: "test", Access: allowed, Engine: f.engine, Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER}, allowed, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(local.Close)
	f.s = remake(t, f.s, func(d *Deps) {
		d.Agent, d.Hosts.Local = agent.NewLocalAgent(shopList{}, d.Agent.Dill()), local.Client()
	})
	previous, previousSlog := log.Writer(), slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&f.logs, nil)))
	log.SetOutput(&f.logs)
	t.Cleanup(func() { slog.SetDefault(previousSlog); log.SetOutput(previous) })
	return f
}

// private fails if an environment value reached a log or the audit log.
func (f *bringFixture) private(t *testing.T) {
	t.Helper()
	if kept := f.logs.String() + auditFile(t, f.s); strings.Contains(kept, appSentinel) {
		t.Errorf("an environment value was recorded:\n%s", kept)
	}
}

func bringForm(name string) url.Values {
	return url.Values{"host": {"local"}, "project": {"shop"}, "name": {name}, "filecontent": {"// recipe\n"}}
}

const bringPagePath = "/stacks/new?host=local&project=shop"

func TestBringingAnAppInShowsNamesAndSavesValues(t *testing.T) {
	f := newBringFixture(t, agentapi.Access_ACCESS_DEPLOY)
	owner := f.session(t, "sso:owner", auth.RoleOwner)

	containers := f.send(f.as(owner, false, http.MethodGet, "/web/containers")).Body.String()
	contains(t, containers, "Bring shop into Brine", `/stacks/new?host=local&amp;project=shop`)
	contains(t, f.send(f.as(owner, false, http.MethodGet, bringPagePath)).Body.String(), `/web/compose/running`)
	if f.engine.Calls() != 0 {
		t.Error("opening a page read the project")
	}

	preview := f.send(f.submit(owner, "/web/compose/running", bringForm("shop")))
	contains(t, preview.Body.String(), "API_TOKEN")
	if preview.Code != http.StatusOK || strings.Contains(preview.Body.String(), appSentinel) || preview.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d: %s", preview.Code, preview.Body)
	}
	if _, err := f.s.Stacks.Get("shop"); err == nil {
		t.Fatal("the preview stored a stack")
	}

	// What was not reviewed is not made.
	if w := f.send(f.submit(owner, "/web/compose/running/stacks", bringForm("shop"))); w.Header().Get("HX-Redirect") != "" || !strings.Contains(w.Body.String(), "Read it again") {
		t.Fatal("an app that was not reviewed was made", w.Body)
	}
	// The stack may have another name than the project it is brought in from.
	offered := func() string { return f.send(f.as(owner, false, http.MethodGet, "/stacks/new")).Body.String() }
	contains(t, offered(), `data-way="running"`)
	form := bringForm("store")
	form.Set("version", versionIn(t, f.send(f.submit(owner, "/web/compose/running", form)).Body.String()))
	created := f.send(f.submit(owner, "/web/compose/running/stacks", form))
	if got := created.Header().Get("HX-Redirect"); got != "/stacks/synthetic/store?brought=shop" || strings.Contains(created.Body.String(), appSentinel) {
		t.Fatalf("%q: %s", got, created.Body)
	}
	values, err := f.s.Agent.Dill().Variables.Values("store")
	if err != nil || values["API_TOKEN"] != appSentinel {
		t.Fatal(values, err)
	}
	// Its containers run under Compose until the stack is deployed.
	if body := offered(); strings.Contains(body, `data-way="running"`) {
		t.Error("New stack offers what was brought in")
	}
	if strings.Contains(f.send(f.as(owner, false, http.MethodGet, "/web/containers")).Body.String(), "Bring shop into Brine") {
		t.Error("Containers offers what was brought in")
	}
	f.private(t)
}

func TestBringingAnAppInIsTheOwners(t *testing.T) {
	f := newBringFixture(t, agentapi.Access_ACCESS_DEPLOY)
	owner := f.session(t, "sso:owner", auth.RoleOwner)
	viewer, deployer := f.session(t, "sso:viewer", auth.RoleViewer), f.session(t, "sso:deployer", auth.RoleDeployer)
	noToken := owner
	noToken.csrf = "wrong"
	posts := []string{"/web/compose/running", "/web/compose/running/stacks", "/web/compose/several", "/web/compose/several/stacks", "/settings/general/brought-in"}

	for _, p := range []principal{viewer, deployer} {
		if body := f.send(f.as(p, false, http.MethodGet, "/web/containers")).Body.String(); strings.Contains(body, "Bring into Brine") {
			t.Error("the button is offered to another than an owner")
		}
		if w := f.send(f.as(p, false, http.MethodGet, bringPagePath)); w.Code != http.StatusForbidden {
			t.Errorf("page: %d", w.Code)
		}
		for _, path := range posts {
			if w := f.send(f.submit(p, path, bringForm("shop"))); w.Code != http.StatusForbidden {
				t.Errorf("%s: %d", path, w.Code)
			}
		}
	}
	for _, path := range posts {
		signedOut := fixtureRequest(http.MethodPost, path, bringForm("shop").Encode())
		if w := f.send(signedOut); w.Code == http.StatusOK || w.Header().Get("HX-Redirect") != "" {
			t.Errorf("signed out %s: %d", path, w.Code)
		}
		if w := f.send(f.submit(noToken, path, bringForm("shop"))); w.Code != http.StatusForbidden {
			// submit writes the principal's token, here a wrong one.
			t.Errorf("no CSRF %s: %d", path, w.Code)
		}
	}
	if f.engine.Calls() != 0 {
		t.Error("a refused request read the project")
	}

	// A stack that exists is never written over.
	before, err := f.s.Stacks.ReadFile("web", "compose.pkl")
	if err != nil {
		t.Fatal(err)
	}
	refused := f.send(f.submit(owner, "/web/compose/running/stacks", bringForm("web")))
	if refused.Header().Get("HX-Redirect") != "" {
		t.Fatal("an existing stack was taken")
	}
	contains(t, refused.Body.String(), "Stack not created.")
	if after, err := f.s.Stacks.ReadFile("web", "compose.pkl"); err != nil || after != before {
		t.Fatal("the existing stack changed", err)
	}
	for _, change := range []url.Values{{"host": {"gone"}}, {"project": {"Not A Project"}}, {"project": {"other"}}, {"name": {"No Name"}}} {
		form := bringForm("shop")
		maps.Copy(form, change)
		if w := f.send(f.submit(owner, "/web/compose/running/stacks", form)); w.Header().Get("HX-Redirect") != "" {
			t.Errorf("%v was created", change)
		}
	}
	if _, err := f.s.Stacks.Get("shop"); err == nil {
		t.Fatal("a refusal stored a stack")
	}
	if list, err := f.s.Stacks.List(); err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	f.private(t)
}

func TestAReadOnlyHostGivesNothingToBringIn(t *testing.T) {
	f := newBringFixture(t, agentapi.Access_ACCESS_READ_ONLY)
	owner := f.session(t, "sso:owner", auth.RoleOwner)
	body := f.send(f.submit(owner, "/web/compose/running", bringForm("shop"))).Body.String()
	contains(t, body, "read-only")
	if f.engine.Calls() != 0 || strings.Contains(body, appSentinel) {
		t.Error("a read-only host was read")
	}
}

func jsonBody(r *http.Request, body string) *http.Request {
	r.Body = io.NopCloser(strings.NewReader(body))
	r.ContentLength = int64(len(body))
	r.Header.Set("Content-Type", "application/json")
	return r
}

func TestComposeAPIBringsInARunningProject(t *testing.T) {
	f := newBringFixture(t, agentapi.Access_ACCESS_DEPLOY)
	post := func(token, body string) (int, string) {
		r := withToken(token, http.MethodPost, "/api/compose")
		w := f.send(jsonBody(r, body))
		return w.Code, w.Body.String()
	}
	const ask = `{"name":"shop","host":"local","project":"shop"}`
	for _, role := range []auth.Role{auth.RoleViewer, auth.RoleDeployer} {
		if code, _ := post(f.token(t, role.String()+"-bring", role), ask); code != http.StatusForbidden {
			t.Errorf("%s: %d", role, code)
		}
	}
	if f.engine.Calls() != 0 {
		t.Error("a refused request read the project")
	}
	owner := f.token(t, "owner-bring", auth.RoleOwner)
	code, body := post(owner, ask)
	if code != http.StatusOK || strings.Contains(body, appSentinel) {
		t.Fatalf("%d: %s", code, body)
	}
	contains(t, body, `"variable":"API_TOKEN"`, `"recipe":"amends`)
	for _, bad := range []string{`{"name":"shop","host":"local","project":"other"}`, `{"name":"shop","host":"gone","project":"shop"}`} {
		if code, body := post(owner, bad); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s", bad, code, body)
		}
	}
	if code, _ := post(owner, `{"name":"shop","host":"local","project":"shop","compose":"services: {}"}`); code != http.StatusBadRequest {
		t.Errorf("a file beside a host: %d", code)
	}
	f.private(t)
}
