package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/groups"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

const (
	heldMine  = "mineapp"
	heldOther = "zebrasecret"
)

// heldElsewhere is what a person held to heldMine must not be shown.
var heldElsewhere = []string{heldOther, "zebraimage", "quokkaforeign", "quokkaimage", "ocelotgroup", "data-host-rows"}

type heldEngine struct{ quietEngine }

func (heldEngine) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	return []engine.ContainerInfo{
		{ID: "aaaaaaaaaaaa", Name: heldMine + "-web-1", Stack: heldMine, Image: "registry.test/mineimage:1", State: "running"},
		{ID: "bbbbbbbbbbbb", Name: heldOther + "-db-1", Stack: heldOther, Image: "registry.test/zebraimage:9", State: "exited", Status: "Exited (1) 2 minutes ago"},
		{ID: "cccccccccccc", Name: "quokkaforeign", Image: "registry.test/quokkaimage:1", State: "exited", Status: "Exited (1) 2 minutes ago"},
	}, nil
}

type heldFixture struct {
	*ssoServer
	stacks      *store.FSStore
	mine, other *store.Stack
	dataDir     string
}

func newHeldFixture(t *testing.T) *heldFixture {
	t.Helper()
	return heldFixtureOf(t, auth.OIDCConfig{})
}

func heldFixtureOf(t *testing.T, oidc auth.OIDCConfig) *heldFixture {
	t.Helper()
	f := &heldFixture{ssoServer: ssoServerOf(t, oidc), dataDir: t.TempDir()}
	f.stacks = testutil.Stacks(t, f.dataDir)
	f.mine = testutil.Create(t, f.stacks, heldMine, "// mine\n")
	f.other = testutil.Create(t, f.stacks, heldOther, "// theirs\n")
	cfg := config.Default()
	cfg.DataDir, cfg.BackupDir = f.dataDir, filepath.Join(f.dataDir, "backups")
	f.s = newServer(t, Deps{Config: cfg, Agent: agent.NewLocalAgent(heldEngine{}, dill.New()), Stacks: f.stacks, Auth: f.authn})
	return f
}

func member(st *store.Stack) groups.Member {
	return groups.Member{Stack: st.ID, Identity: webhooks.StackID(st.ID, st.CreatedAt)}
}

// pairHosts adds two paired hosts: one with a stack of theirs and one with none.
func (f *heldFixture) pairHosts(t *testing.T) (mineThere *store.Stack) {
	t.Helper()
	lab, err := hosttest.NewLab(t.TempDir())
	testutil.OK(t, err)
	t.Cleanup(lab.Close)
	pair := func(name string, containers ...engine.ContainerInfo) string {
		_, err := lab.Pair(name, agentapi.Access_ACCESS_DEPLOY, &hosttest.Service{Description: &agentapi.DescribeResponse{}, Engine: hosttest.NewEngine(name, containers...)})
		testutil.OK(t, err)
		for range 500 {
			list := lab.Manager().List()
			if at := slices.IndexFunc(list, func(h hosts.Host) bool { return h.Name == name && h.Connected }); at >= 0 {
				return list[at].ID
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("not connected:", name)
		return ""
	}
	otter := pair("otterbox",
		engine.ContainerInfo{Name: "mineremote-web-1", Stack: "mineremote", Image: "registry.test/mineimage:2", State: "running"},
		engine.ContainerInfo{Name: "puffinforeign", Image: "registry.test/puffinimage:1", State: "exited", Status: "Exited (1) 2 minutes ago"})
	walrus := pair("walrusbox",
		engine.ContainerInfo{Name: "zebraremote-web-1", Stack: "zebraremote", Image: "registry.test/narwhalimage:1", State: "exited", Status: "Exited (1) 2 minutes ago"})
	create := func(host, name string) *store.Stack {
		st, err := f.stacks.CreateFiles(host, name, "stack.pkl", map[string]string{"stack.pkl": "// " + name + "\n"})
		testutil.OK(t, err)
		return st
	}
	mineThere = create(otter, "mineremote")
	create(walrus, "zebraremote")
	cfg := config.Default()
	cfg.DataDir, cfg.BackupDir = f.dataDir, filepath.Join(f.dataDir, "backups")
	f.s = newServer(t, whole(t, Deps{Config: cfg, Agent: agent.NewLocalAgent(heldEngine{}, dill.New()), Stacks: f.stacks, Auth: f.authn}))
	f.s = remake(t, f.s, pairedWith(lab.Manager(), lab.Manager()))
	return mineThere
}

func stackLine(st *store.Stack, level auth.Level) auth.Line {
	return auth.Line{Stack: &auth.BoundStack{ID: st.ID, Name: st.Name, Made: st.CreatedAt}, Level: level}
}

// asPerson runs do with a request of p's browser session, as a form post to
// address.
func (f *heldFixture) asPerson(p principal, address string, form url.Values, do func(*http.Request)) {
	r := f.as(p, true, http.MethodPost, address)
	r.PostForm, r.Form = form, form
	f.authn.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { do(r) })).ServeHTTP(discard{}, r)
}

type discard struct{}

func (discard) Header() http.Header         { return http.Header{} }
func (discard) Write(b []byte) (int, error) { return len(b), nil }
func (discard) WriteHeader(int)             {}

// give has the owner give the lines to the person who signs in as name.
func (f *heldFixture) give(t *testing.T, name string, lines ...auth.Line) {
	t.Helper()
	people, err := f.authn.People()
	testutil.OK(t, err)
	at := slices.IndexFunc(people, func(p auth.Person) bool { return p.Subject == "sub-"+name })
	if at < 0 {
		t.Fatal("nobody signed in as", name)
	}
	err = auth.ErrCredentialSession
	f.asPerson(f.owner, "/settings/tokens", url.Values{"subject": {"sub-" + name}}, func(r *http.Request) {
		err = f.authn.SetAccess(r, people[at].Handle, lines)
	})
	testutil.OK(t, err)
}

// held signs name in, has the owner give the lines and signs them in again.
func (f *heldFixture) held(t *testing.T, name string, lines ...auth.Line) principal {
	t.Helper()
	f.sso(t, "sub-"+name, name, "")
	f.give(t, name, lines...)
	p, w := f.sso(t, "sub-"+name, name, "")
	if p.cookie == nil {
		t.Fatal("a held person cannot sign in:", w.Code, w.Body)
	}
	return p
}

// status is what p gets for a page.
func (f *heldFixture) status(p principal, path string) int {
	return f.get(path, &p).Code
}

var routeParam = regexp.MustCompile(`\{[^}]*\}|\*`)

func heldPath(pattern, stack string) string {
	pattern = strings.NewReplacer("{host}/{name}", "local/"+stack).Replace(pattern)
	return routeParam.ReplaceAllString(pattern, "x")
}

func TestAHeldPersonReachesOnlyTheirRoutes(t *testing.T) {
	f := newHeldFixture(t)
	viewer := f.held(t, "vera", stackLine(f.mine, auth.LevelView))
	deployer := f.held(t, "dora", stackLine(f.mine, auth.LevelDeploy))
	roleViewer := f.session(t, "role-viewer", auth.RoleViewer)
	roleDeployer := f.session(t, "role-deployer", auth.RoleDeployer)

	// The pages without a stack that are open.
	open := []string{
		"POST /logout", "GET /", "GET /web/dashboard", "GET /stacks", "GET /web/stacks",
		"GET /attention", "GET /web/attention/count", "GET /web/attention/hosts", "GET /web/palette",
		"GET /api/stacks/", "GET /api/attention", "GET /settings", "GET /settings/live-updates", "GET /settings/logs",
		"GET /settings/tokens", "POST /settings/tokens", "POST /settings/tokens/revoke",
	}
	// The routes of a stack that are not.
	closed := regexp.MustCompile(`\{name\}(/move(/.*)?|/git/pull|/update-rule|/volumes)$|^GET /api/stacks/\{host\}/\{name\}/git$`)

	admits := func(p principal, method, path string) bool {
		return f.admits(f.as(p, true, method, path))
	}
	opened := map[string]bool{}
	for _, route := range walkRoutes(t, f.s) {
		method, pattern, _ := strings.Cut(route, " ")
		path := heldPath(pattern, heldMine)
		if f.admits(fixtureRequest(method, path, "")) {
			continue // public
		}
		isStack := strings.Contains(pattern, "{host}/{name}")
		wantView, wantDeploy := slices.Contains(open, route), slices.Contains(open, route)
		if isStack && !closed.MatchString(route) {
			// As a role would have it on this stack.
			wantView, wantDeploy = admits(roleViewer, method, path), admits(roleDeployer, method, path)
		}
		if got := admits(viewer, method, path); got != wantView {
			t.Errorf("%s with view: reached %v, want %v", route, got, wantView)
		}
		if got := admits(deployer, method, path); got != wantDeploy {
			t.Errorf("%s with deploy: reached %v, want %v", route, got, wantDeploy)
		}
		opened[route] = wantDeploy
		if !isStack {
			continue
		}
		uncovered := f.send(f.as(deployer, true, method, heldPath(pattern, heldOther)))
		missing := f.send(f.as(deployer, true, method, heldPath(pattern, "nosuchstack")))
		if admits(deployer, method, heldPath(pattern, heldOther)) || uncovered.Code != missing.Code || uncovered.Body.String() != missing.Body.String() {
			t.Errorf("%s tells an uncovered stack from a missing one: %d %.80q, %d %.80q",
				route, uncovered.Code, uncovered.Body, missing.Code, missing.Body)
		}
	}
	for _, route := range open {
		if !opened[route] {
			t.Errorf("%s is not a route of the router", route)
		}
	}
	f.tellsNoStackApart(t)
}

var scriptNonce = regexp.MustCompile(`nonce="[^"]*"`)

// tellsNoStackApart asks every route of each person about a stack that is not
// theirs and about one that is not there, in the address and in what a page says
// it shows: see shownStack. The two are answered alike.
func (f *heldFixture) tellsNoStackApart(t *testing.T) {
	t.Helper()
	levels := []auth.Level{auth.LevelView, auth.LevelDeploy}
	// One account's failed requests are limited, so another takes over.
	named := 0
	another := func(level auth.Level) principal {
		named++
		return f.held(t, fmt.Sprintf("apart%d", named), stackLine(f.mine, level))
	}
	people := []principal{another(levels[0]), another(levels[1])}
	for _, route := range walkRoutes(t, f.s) {
		method, pattern, _ := strings.Cut(route, " ")
		// Signing out ends the session; a public route asks nothing about who.
		if route == "POST /logout" || f.admits(fixtureRequest(method, heldPath(pattern, heldMine), "")) {
			continue
		}
		for i, level := range levels {
			p := people[i]
			ask := func(path, stack, by string) (int, string) {
				said := "local/" + stack + " 0000"
				if by == "query" {
					path += "?" + url.Values{shownField: {said}}.Encode()
				}
				r := f.as(p, true, method, path)
				if by == "header" {
					r.Header.Set(shownHeader, said)
				}
				ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
				defer cancel()
				w := f.do(r.WithContext(ctx), nil)
				return w.Code, scriptNonce.ReplaceAllString(w.Body.String(), "")
			}
			for _, by := range []string{"", "header", "query"} {
				// The address of their own stack, and of the one asked about.
				for _, own := range []bool{true, false} {
					at := func(stack string) (int, string) {
						if own {
							return ask(heldPath(pattern, heldMine), stack, by)
						}
						return ask(heldPath(pattern, stack), stack, by)
					}
					code, body := at(heldOther)
					wantCode, want := at("nosuchstack")
					if code == http.StatusTooManyRequests || wantCode == http.StatusTooManyRequests {
						p = another(level)
						people[i] = p
						code, body = at(heldOther)
						wantCode, want = at("nosuchstack")
					}
					if code != wantCode || body != want {
						t.Errorf("%s by %q, own address %v, tells them apart: %d %.80q, %d %.80q", route, by, own, code, body, wantCode, want)
					}
				}
			}
		}
	}
}

func TestAHeldPersonIsShownOnlyTheirStacks(t *testing.T) {
	f := newHeldFixture(t)
	_, err := f.s.groups.Save(groups.Group{Name: "ocelotgroup", Stacks: []groups.Member{member(f.mine), member(f.other)}})
	testutil.OK(t, err)
	there := f.pairHosts(t)
	p := f.held(t, "vera", stackLine(f.mine, auth.LevelDeploy), stackLine(there, auth.LevelView))
	elsewhere := append(slices.Clone(heldElsewhere), "walrusbox", "zebraremote", "narwhalimage", "puffinforeign", "puffinimage")

	// The owner is shown the rest, so its absence says something.
	// In this order: the palette shows what was last read of a paired host.
	for _, c := range [][2]string{{"/web/dashboard", "data-host-rows"}, {"/web/stacks", "zebraremote"}, {"/web/palette", "walrusbox"}, {"/api/stacks", heldOther}} {
		if w := f.get(c[0], &f.owner); !strings.Contains(w.Body.String(), c[1]) {
			t.Fatalf("the owner's %s does not show %s: %d %s", c[0], c[1], w.Code, w.Body)
		}
	}
	for _, path := range []string{
		"/", "/web/dashboard", "/stacks", "/web/stacks", "/attention", "/web/attention/count", "/web/attention/hosts",
		"/web/palette", "/api/stacks", "/api/attention", "/settings", "/settings/live-updates", "/settings/logs",
		"/settings/tokens", "/stacks/local/" + heldMine, "/web/stacks/local/" + heldMine + "/containers",
	} {
		w := f.get(path, &p)
		if w.Code != http.StatusOK && w.Code != http.StatusNoContent {
			t.Errorf("%s: %d %.200s", path, w.Code, w.Body)
		}
		for _, secret := range elsewhere {
			if strings.Contains(w.Body.String(), secret) {
				at := strings.Index(w.Body.String(), secret)
				t.Errorf("%s shows %q: …%s…", path, secret, w.Body.String()[max(0, at-150):min(w.Body.Len(), at+80)])
			}
		}
	}
	if body := f.get("/web/dashboard", &p).Body.String(); !strings.Contains(body, "2 of 2 containers run.") || !strings.Contains(body, heldMine) {
		t.Error("the dashboard does not count their own container alone:", body)
	}
	if body := f.get("/web/palette", &p).Body.String(); !strings.Contains(body, heldMine+"-web-1") || strings.Contains(body, "/containers") {
		t.Error("the palette:", body)
	}
	if body := f.get("/web/stacks", &p).Body.String(); !strings.Contains(body, "mineremote") {
		t.Error("their stack on a paired host is not listed:", body)
	}
	if w := f.get("/web/stacks?host="+there.Host, &p); !strings.Contains(w.Body.String(), "mineremote") {
		t.Error("filtered to their host:", w.Code, w.Body)
	}
	page := f.get("/stacks/local/"+heldMine, &p).Body.String()
	for _, link := range []string{`href="/containers`, `href="/hosts`, `href="/resources`, `href="/activity`, `href="/routines`} {
		if strings.Contains(page, link) {
			t.Error("the stack's page offers the closed", link)
		}
	}
}

func TestAGroupsLineFollowsTheGroup(t *testing.T) {
	f := newHeldFixture(t)
	group, err := f.s.groups.Save(groups.Group{Name: "team", Stacks: []groups.Member{}})
	testutil.OK(t, err)
	p := f.held(t, "gina", auth.Line{Group: group.ID, Level: auth.LevelView})
	page := "/stacks/local/" + heldMine
	want := func(code int, when string) {
		t.Helper()
		if got := f.status(p, page); got != code {
			t.Errorf("%s: %d, want %d", when, got, code)
		}
	}
	want(http.StatusNotFound, "before the stack is in the group")
	group.Stacks = []groups.Member{member(f.mine)}
	group, err = f.s.groups.Save(group)
	testutil.OK(t, err)
	want(http.StatusOK, "in the group")
	group.Stacks = []groups.Member{}
	group, err = f.s.groups.Save(group)
	testutil.OK(t, err)
	want(http.StatusNotFound, "taken out")
	group.Stacks = []groups.Member{member(f.mine)}
	_, err = f.s.groups.Save(group)
	testutil.OK(t, err)
	want(http.StatusOK, "back in")
	testutil.Write(t, filepath.Join(f.dataDir, "groups.json"), "not json")
	want(http.StatusNotFound, "with the groups unreadable")
}

func TestALineDoesNotCoverAStackMadeAgain(t *testing.T) {
	f := newHeldFixture(t)
	p := f.held(t, "vera", stackLine(f.mine, auth.LevelView))
	page := "/stacks/local/" + heldMine
	if got := f.status(p, page); got != http.StatusOK {
		t.Fatal(got)
	}
	testutil.OK(t, f.stacks.Delete(f.mine.ID))
	again := testutil.Create(t, f.stacks, heldMine, "// another\n")
	if again.CreatedAt.Equal(f.mine.CreatedAt) {
		t.Fatal("made at the same time")
	}
	if got := f.status(p, page); got != http.StatusNotFound {
		t.Error("the new stack of the same name:", got)
	}
}

func TestAHeldPersonsTokens(t *testing.T) {
	f := newHeldFixture(t)
	private := filepath.Join(backupTestRoot(t), "tokens")
	testutil.OK(t, os.Mkdir(private, 0o700))
	testutil.OK(t, f.authn.EnableLimitedTokens(private))
	viewer := f.held(t, "vera", stackLine(f.mine, auth.LevelView))
	deployer := f.held(t, "dora", stackLine(f.mine, auth.LevelDeploy))

	mint := func(p principal, role auth.Role) (secret string, err error) {
		f.asPerson(p, "/settings/tokens", url.Values{}, func(r *http.Request) {
			secret, err = f.authn.CreateToken(r, "", "cli", role, time.Hour)
		})
		return secret, err
	}
	names := 0
	limited := func(p principal, limit auth.Limit) (secret string, err error) {
		names++
		name := "agent" + strconv.Itoa(names)
		f.asPerson(p, "/settings/tokens", url.Values{}, func(r *http.Request) {
			secret, err = f.authn.CreateLimitedToken(r, "", name, limit, 24*time.Hour)
		})
		return secret, err
	}
	bearer := func(token, method, path string) *http.Request {
		r := fixtureRequest(method, path, "")
		r.Header.Set("Authorization", "Bearer "+token)
		return r
	}
	check := func(token string) {
		t.Helper()
		if body := f.send(bearer(token, "GET", "/api/stacks")).Body.String(); !strings.Contains(body, heldMine) || strings.Contains(body, heldOther) {
			t.Error("lists:", body)
		}
		other := f.send(bearer(token, "GET", "/api/stacks/local/"+heldOther))
		missing := f.send(bearer(token, "GET", "/api/stacks/local/nosuchstack"))
		if other.Code == http.StatusOK || other.Code != missing.Code || other.Body.String() != missing.Body.String() {
			t.Error("the other stack:", other.Code, other.Body, missing.Code, missing.Body)
		}
		if w := f.send(bearer(token, "GET", "/api/hosts")); w.Code != http.StatusForbidden && w.Code != http.StatusNotFound {
			t.Error("the hosts:", w.Code, w.Body)
		}
	}
	plan := "/api/stacks/local/" + heldMine + "/plan"

	if _, err := mint(viewer, auth.RoleDeployer); err == nil {
		t.Error("someone who may only view made a deployer's token")
	}
	token, err := mint(deployer, auth.RoleDeployer)
	testutil.OK(t, err)
	check(token)
	if !f.admits(bearer(token, "POST", plan)) || f.admits(bearer(token, "POST", "/api/stacks/local/"+heldOther+"/plan")) {
		t.Error("a deployer's token plans its own stack and no other")
	}
	token, err = limited(viewer, auth.Limit{Right: auth.RightRead, All: true})
	testutil.OK(t, err)
	check(token)
	if f.admits(bearer(token, "POST", plan)) {
		t.Error("a token to read plans")
	}
	if _, err := limited(viewer, auth.Limit{Right: auth.RightDeploy, All: true}); err == nil {
		t.Error("someone who may only view made a token to deploy")
	}
	// The lower of the token's right and the person's level, stack by stack.
	mixed := f.held(t, "mira", stackLine(f.mine, auth.LevelView), stackLine(f.other, auth.LevelDeploy))
	token, err = limited(mixed, auth.Limit{Right: auth.RightDeploy, All: true})
	testutil.OK(t, err)
	if f.admits(bearer(token, "POST", plan)) || !f.admits(bearer(token, "POST", "/api/stacks/local/"+heldOther+"/plan")) {
		t.Error("a limited token does not follow its holder's level on each stack")
	}
	if _, err := limited(viewer, auth.Limit{Right: auth.RightRead, Stacks: []auth.BoundStack{{ID: f.other.ID, Name: f.other.Name, Made: f.other.CreatedAt}}}); err == nil {
		t.Error("a token was made for a stack that is not theirs")
	}
}

func TestChangingLinesEndsSessionsAndStreams(t *testing.T) {
	f := newHeldFixture(t)
	p := f.held(t, "vera", stackLine(f.mine, auth.LevelView))
	ended := false
	r := f.as(p, false, http.MethodGet, "/web/stacks/local/"+heldMine+"/logs")
	f.authn.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		testutil.OK(t, r.Context().Err())
		f.give(t, "vera", stackLine(f.other, auth.LevelView))
		select {
		case <-r.Context().Done():
			ended = true
		case <-time.After(5 * time.Second):
		}
	})).ServeHTTP(discard{}, r)
	if !ended {
		t.Error("the stream stayed open")
	}
	if got := f.status(p, "/stacks"); got == http.StatusOK {
		t.Error("the session stayed")
	}
}

func TestAHeldPersonIsNotToldAHostsWords(t *testing.T) {
	f := newHeldFixture(t)
	p := f.held(t, "dora", stackLine(f.mine, auth.LevelDeploy))
	// A port conflict and a refusal, each naming the other stack.
	words := "port 80 is used by " + heldOther
	plan := &agentapi.DeployPlan{Checks: &agentapi.PlanChecks{Items: []*agentapi.PlanCheck{{Id: "port.free", Status: "blocked", Detail: words, Remedy: words}}}}
	refused := fmt.Errorf("apply: %w", &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "busy", Detail: words}})
	r := f.as(p, false, http.MethodGet, "/stacks/local/"+heldMine)
	f.authn.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		shown := hostdeploy.Shown(r.Context(), plan)
		if got := shown.String() + hostdeploy.ShownError(r.Context(), refused).Error(); strings.Contains(got, heldOther) {
			t.Error("told:", got)
		}
		if shown.GetChecks().GetItems()[0].GetId() != "port.free" {
			t.Error("the code is gone:", shown)
		}
	})).ServeHTTP(discard{}, r)
	if plan.GetChecks().GetItems()[0].GetDetail() != words {
		t.Error("the host's plan was changed")
	}
}

var pageAddress = regexp.MustCompile(`\s(href|hx-get|hx-post|hx-put|hx-delete|action)="(/[^"#]*)`)

var addressMethod = map[string]string{"href": http.MethodGet, "hx-get": http.MethodGet, "hx-post": http.MethodPost, "hx-put": http.MethodPut, "hx-delete": http.MethodDelete, "action": http.MethodPost}

// No page of a held person links or sends to an address that would refuse them.
func TestAHeldPersonIsOfferedNothingClosed(t *testing.T) {
	f := newHeldFixture(t)
	there := f.pairHosts(t)
	for name, level := range map[string]auth.Level{"dora": auth.LevelDeploy, "edie": auth.LevelEdit} {
		p := f.held(t, name, stackLine(f.mine, level), stackLine(there, level))
		f.offersNothingClosed(t, p, level, there.Host)
	}
}

func (f *heldFixture) offersNothingClosed(t *testing.T, p principal, level auth.Level, there string) {
	t.Helper()
	pages := []string{"/", "/web/dashboard", "/stacks", "/web/stacks", "/attention", "/settings", "/settings/live-updates", "/settings/logs", "/settings/tokens"}
	for _, ref := range []string{"local/" + heldMine, there + "/mineremote"} {
		page := "/stacks/" + ref
		at := strings.TrimPrefix(page, "/stacks/")
		pages = append(pages, page)
		for _, part := range []string{"containers", "backups", "host/history", "host/snapshots", "job-tab", "usage", "used-by"} {
			pages = append(pages, "/web/stacks/"+at+"/"+part)
		}
		if level >= auth.LevelEdit {
			pages = append(pages, page+"/edit", page+"/restore?version=1")
			for _, part := range []string{"variables", "managed-secrets", "needed-secrets"} {
				pages = append(pages, "/web/stacks/"+at+"/"+part)
			}
		}
	}
	for _, path := range pages {
		w := f.get(path, &p)
		// A stack with no kept version has no review.
		if w.Code >= 400 && !strings.Contains(path, "/restore") {
			t.Errorf("%s: %d", path, w.Code)
		}
		for _, found := range pageAddress.FindAllStringSubmatch(w.Body.String(), -1) {
			address := strings.ReplaceAll(found[2], "&amp;", "&")
			if strings.HasPrefix(address, "/static/") || strings.HasPrefix(address, "//") {
				continue
			}
			method := addressMethod[found[1]]
			if !f.admits(f.as(p, true, method, address)) {
				t.Errorf("%s offers %s %s to %s, which is closed", path, method, address, level)
			}
		}
	}
}

// Every line that is given, changed or taken can be read in the audit log,
// however many there are.
func TestChangingLinesIsAuditedLineByLine(t *testing.T) {
	f := newHeldFixture(t)
	f.sso(t, "sub-ada", "ada", "")
	long := strings.Repeat("g", 60)
	group, err := f.s.groups.Save(groups.Group{Name: long, Stacks: []groups.Member{}})
	testutil.OK(t, err)
	people, err := f.authn.People()
	testutil.OK(t, err)
	handle := people[0].Handle
	seen := 0
	// give changes ada's lines as a request of the owner's browser would, and
	// returns what was recorded of it.
	give := func(lines ...auth.Line) (said []string) {
		t.Helper()
		form := url.Values{"subject": {"sub-ada"}}
		r := f.as(f.owner, true, http.MethodPost, "/settings/people/role")
		r.PostForm, r.Form = form, form
		set := f.authn.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			testutil.OK(t, f.authn.SetAccess(r, handle, lines))
		}))
		audit.Middleware(f.s.audit, f.s.mux)(set).ServeHTTP(discard{}, r)
		page, err := f.s.audit.Read("person.", 0, 200)
		testutil.OK(t, err)
		for _, e := range page.Entries[:len(page.Entries)-seen] {
			said = append(said, strings.TrimPrefix(e.Object, handle+": "))
		}
		seen = len(page.Entries)
		slices.Sort(said)
		return said
	}
	all := auth.Line{All: true, Level: auth.LevelView}
	grouped := auth.Line{Group: group.ID, Level: auth.LevelDeploy}
	for _, step := range []struct {
		lines []auth.Line
		want  []string
	}{
		{[]auth.Line{all, stackLine(f.mine, auth.LevelView), stackLine(f.other, auth.LevelView), grouped},
			[]string{"added all stacks (view)", "added group " + long + " (deploy)", "added stack " + heldMine + " (view)", "added stack " + heldOther + " (view)"}},
		{[]auth.Line{stackLine(f.mine, auth.LevelDeploy), stackLine(f.other, auth.LevelView), grouped},
			[]string{"changed stack " + heldMine + " (deploy)", "removed all stacks (view)"}},
		{nil, []string{"removed group " + long + " (deploy)", "removed stack " + heldMine + " (deploy)", "removed stack " + heldOther + " (view)"}},
		// Only a line for all stacks is stored as the role, which counts as that line
		// in what is recorded next.
		{[]auth.Line{all}, []string{"added all stacks (view)"}},
		{[]auth.Line{all, stackLine(f.mine, auth.LevelDeploy)}, []string{"added stack " + heldMine + " (deploy)"}},
	} {
		if got := give(step.lines...); !slices.Equal(got, step.want) {
			t.Errorf("recorded %q, want %q", got, step.want)
		}
	}
}
