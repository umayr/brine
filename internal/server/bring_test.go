package server

import (
	"context"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/url"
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
	"github.com/umayr/brine/internal/config"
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

func shopInput() composeproject.Input {
	id := strings.Repeat("a", 64)
	return composeproject.Input{Project: "shop",
		Containers: []composeproject.Container{{Inspect: container.InspectResponse{
			ContainerJSONBase: &container.ContainerJSONBase{ID: id, Name: "/shop-web-1", Image: "sha256:1", HostConfig: &container.HostConfig{NetworkMode: "shop_default"}},
			Config: &container.Config{Image: "example/web:1", Env: []string{"API_TOKEN=" + appSentinel},
				Labels: map[string]string{composeproject.ProjectLabel: "shop", "com.docker.compose.service": "web"}},
			NetworkSettings: &container.NetworkSettings{Networks: map[string]*network.EndpointSettings{"shop_default": {}}},
		}}},
		Networks: map[string]network.Inspect{"shop_default": {Driver: "bridge",
			Labels: map[string]string{composeproject.ProjectLabel: "shop", "com.docker.compose.network": "default"}}},
	}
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
	cfg := config.Default()
	cfg.DataDir = f.s.cfg.DataDir
	f.s = New(cfg, agent.NewLocalAgent(shopList{}, f.s.agent.Dill()), f.s.store, nil, nil, f.authn)
	f.s.EnableLocalAgent(local.Client())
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
	contains(t, containers, "Bring into Brine", `/stacks/new?host=local&amp;project=shop`)
	contains(t, f.send(f.as(owner, false, http.MethodGet, bringPagePath)).Body.String(), `/web/compose/running`)
	if f.engine.Calls() != 0 {
		t.Error("opening a page read the project")
	}

	preview := f.send(f.submit(owner, "/web/compose/running", bringForm("shop")))
	contains(t, preview.Body.String(), "API_TOKEN")
	if preview.Code != http.StatusOK || strings.Contains(preview.Body.String(), appSentinel) || preview.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d: %s", preview.Code, preview.Body)
	}
	if _, err := f.s.store.Get("shop"); err == nil {
		t.Fatal("the preview stored a stack")
	}

	created := f.send(f.submit(owner, "/web/compose/running/stacks", bringForm("shop")))
	if got := created.Header().Get("HX-Redirect"); got != "/stacks/shop/edit?brought=shop" || strings.Contains(created.Body.String(), appSentinel) {
		t.Fatalf("%q: %s", got, created.Body)
	}
	values, err := f.s.agent.Dill().Variables.Values("shop")
	if err != nil || values["API_TOKEN"] != appSentinel {
		t.Fatal(values, err)
	}
	f.private(t)
}

func TestBringingAnAppInIsTheOwners(t *testing.T) {
	f := newBringFixture(t, agentapi.Access_ACCESS_DEPLOY)
	owner := f.session(t, "sso:owner", auth.RoleOwner)
	viewer, deployer := f.session(t, "sso:viewer", auth.RoleViewer), f.session(t, "sso:deployer", auth.RoleDeployer)
	noToken := owner
	noToken.csrf = "wrong"
	posts := []string{"/web/compose/running", "/web/compose/running/stacks"}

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
	before, err := f.s.store.ReadFile("web", "compose.pkl")
	if err != nil {
		t.Fatal(err)
	}
	refused := f.send(f.submit(owner, "/web/compose/running/stacks", bringForm("web")))
	if refused.Header().Get("HX-Redirect") != "" {
		t.Fatal("an existing stack was taken")
	}
	contains(t, refused.Body.String(), "Stack not created.")
	if after, err := f.s.store.ReadFile("web", "compose.pkl"); err != nil || after != before {
		t.Fatal("the existing stack changed", err)
	}
	for _, change := range []url.Values{{"host": {"gone"}}, {"project": {"Not A Project"}}, {"project": {"other"}}, {"name": {"No Name"}}} {
		form := bringForm("shop")
		for k, v := range change {
			form[k] = v
		}
		if w := f.send(f.submit(owner, "/web/compose/running/stacks", form)); w.Header().Get("HX-Redirect") != "" {
			t.Errorf("%v was created", change)
		}
	}
	if _, err := f.s.store.Get("shop"); err == nil {
		t.Fatal("a refusal stored a stack")
	}
	if list, err := f.s.store.List(); err != nil || len(list) != 1 {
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
