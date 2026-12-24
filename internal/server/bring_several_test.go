package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/composeproject"
	"github.com/umayr/brine/internal/hosttest"
)

const several, severalMake = "/web/compose/several", "/web/compose/several/stacks"

func severalForm(names ...string) url.Values {
	form := url.Values{"host": {"local"}}
	for _, name := range names {
		project, stack, renamed := strings.Cut(name, "=")
		if !renamed {
			stack = project
		}
		form.Add("project", project)
		form.Add("name", stack)
	}
	return form
}

func TestSeveralAppsAreMadeEachOnItsOwn(t *testing.T) {
	f := newBringFixture(t, agentapi.Access_ACCESS_DEPLOY)
	owner := f.session(t, "sso:owner", auth.RoleOwner)
	blocked := projectInput("lab", "probe")
	blocked.Containers[0].Inspect.HostConfig.CapAdd = []string{"ALL"}
	f.engine.Projects = map[string]composeproject.Input{"shop": shopInput(), "blog": projectInput("blog", "site"), "lab": blocked,
		"web": projectInput("web", "app"), "big": {TooLarge: true}}

	page := f.send(f.as(owner, false, http.MethodGet, "/stacks/new?host=local&project=shop&project=blog"))
	contains(t, page.Body.String(), several)
	if f.engine.Calls() != 0 {
		t.Fatal("opening the page read the host")
	}
	all := severalForm("shop=store", "blog", "lab", "web", "big", "gone")
	review := f.send(f.submit(owner, several, all))
	if f.engine.Calls() != 1 {
		t.Fatalf("the review read the host %d times", f.engine.Calls())
	}
	body := review.Body.String()
	contains(t, body, "Make 3 stacks", "A stack named web exists.", "adds every capability", "too many containers", "no container of the project gone", "API_TOKEN")
	if strings.Contains(body, appSentinel) || review.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("the review holds a value or may be kept")
	}
	if list, _ := f.s.store.List(); len(list) != 1 {
		t.Fatal("the review stored a stack")
	}

	for _, found := range regexp.MustCompile(`name="version" value="([0-9a-f]*)"`).FindAllStringSubmatch(body, -1) {
		all.Add("version", found[1])
	}
	// blog changes after the review.
	changed := projectInput("blog", "site")
	changed.Containers[0].Inspect.ID = "another"
	f.engine.Projects["blog"] = changed
	made := f.send(f.submit(owner, severalMake, all))
	contains(t, made.Body.String(), `href="/stacks/store/edit?brought=shop"`, "Read it again", "A stack named web exists.", "Bring it in on its own")
	if f.engine.Calls() != 2 || strings.Contains(made.Body.String(), appSentinel) {
		t.Fatal(f.engine.Calls(), made.Body)
	}
	var names []string
	list, _ := f.s.store.List()
	for _, st := range list {
		names = append(names, st.Name)
	}
	if slices.Sort(names); !slices.Equal(names, []string{"store", "web"}) {
		t.Fatal(names)
	}
	if values, err := f.s.agent.Dill().Variables.Values("store"); err != nil || values["API_TOKEN"] != appSentinel {
		t.Fatal(values, err)
	}
	// Each is in the audit log, with what became of it.
	results := map[string]string{}
	for _, line := range strings.Split(auditFile(t, f.s), "\n") {
		var e struct{ Action, Object, Result string }
		if json.Unmarshal([]byte(line), &e) == nil && e.Action == "stack.create" && e.Result != "started" {
			results[e.Object] = e.Result
		}
	}
	if results["store"] != "accepted" || results["blog"] != "invalid" || results["lab"] != "invalid" {
		t.Fatal(results)
	}
	f.private(t)
}

func TestSeveralAppsHaveLimits(t *testing.T) {
	f := newBringFixture(t, agentapi.Access_ACCESS_DEPLOY)
	owner := f.session(t, "sso:owner", auth.RoleOwner)
	many := make([]string, 21)
	for i := range many {
		many[i] = "app" + string(rune('a'+i))
	}
	twice := severalForm("shop", "shop=other")
	for name, c := range map[string]struct {
		form url.Values
		want string
	}{
		"21 apps":    {severalForm(many...), "Choose 1 to 20 apps."},
		"no app":     {severalForm(), "Choose 1 to 20 apps."},
		"no host":    {url.Values{"project": {"shop"}, "name": {"shop"}}, "not paired"},
		"bad name":   {severalForm("Not A Project"), "not a Compose project"},
		"half a row": {url.Values{"host": {"local"}, "project": {"shop"}}, "Invalid form data"},
	} {
		if body := f.send(f.submit(owner, several, c.form)).Body.String(); !strings.Contains(body, c.want) {
			t.Errorf("%s: %s", name, body)
		}
		if body := f.send(f.submit(owner, severalMake, c.form)).Body.String(); !strings.Contains(body, "No stack was made.") {
			t.Errorf("%s: %s", name, body)
		}
	}
	if f.engine.Calls() != 0 {
		t.Error("a refused request read the host")
	}
	twice["name"] = []string{"same", "same"}
	contains(t, f.send(f.submit(owner, several, twice)).Body.String(), "Another app here has this name.")
}

func TestPartOfAnAppIsMadeWithoutTheRest(t *testing.T) {
	f := newBringFixture(t, agentapi.Access_ACCESS_DEPLOY)
	owner := f.session(t, "sso:owner", auth.RoleOwner)
	f.engine.Projects["shop"] = projectInput("shop", "web", "db", "worker")
	tied := projectInput("tied", "app", "vpn")
	tied.Containers[0].Inspect.HostConfig.NetworkMode = container.NetworkMode("container:" + tied.Containers[1].Inspect.ID)
	f.engine.Projects["tied"] = tied

	form := bringForm("shop")
	form["choose"], form["service"] = []string{"yes"}, []string{"db", "worker"}
	review := f.send(f.submit(owner, "/web/compose/running", form)).Body.String()
	contains(t, review, "outside this stack by web", "Made by Compose", "external")
	form.Set("version", versionIn(t, review))
	// Another choice than the one reviewed.
	other := url.Values{}
	for k, v := range form {
		other[k] = v
	}
	other["service"] = []string{"db"}
	contains(t, f.send(f.submit(owner, "/web/compose/running/stacks", other)).Body.String(), "Read it again")
	other["service"] = nil
	contains(t, f.send(f.submit(owner, "/web/compose/running", other)).Body.String(), "Choose at least one service")
	created := f.send(f.submit(owner, "/web/compose/running/stacks", form))
	if got := created.Header().Get("HX-Redirect"); got != "/stacks/shop/edit?brought=shop&service=db&service=worker" {
		t.Fatal(got, created.Body)
	}
	next := f.send(f.as(owner, false, http.MethodGet, created.Header().Get("HX-Redirect"))).Body.String()
	contains(t, next, "docker compose -p shop stop db worker", "Take these services out")

	split := bringForm("tied")
	split["project"], split["choose"], split["service"] = []string{"tied"}, []string{"yes"}, []string{"app"}
	review = f.send(f.submit(owner, "/web/compose/running", split)).Body.String()
	contains(t, review, "app uses the network of vpn. Choose both or neither.")
	if strings.Contains(review, "data-create-submit") {
		t.Error("a choice that cannot be split is offered")
	}
	contains(t, f.send(f.submit(owner, "/web/compose/running/stacks", split)).Body.String(), "Choose both or neither.")
	if _, err := f.s.store.Get("tied"); err == nil {
		t.Error("a choice that cannot be split was made")
	}
	f.private(t)
}

// The same reading serves a paired host; its stacks are for that host.
func TestAppsOfAPairedHostAreBroughtIn(t *testing.T) {
	f := newBringFixture(t, agentapi.Access_ACCESS_DEPLOY)
	owner := f.session(t, "sso:owner", auth.RoleOwner)
	paired := openPaired(t, filepath.Join(f.s.cfg.DataDir, "hosts"))
	f.s.AcceptAgents(paired)
	f.s.EnableHosts(paired, paired)
	ts := httptest.NewServer(f.s.router)
	t.Cleanup(ts.Close)
	there := hosttest.NewEngine("nas")
	there.Projects = map[string]composeproject.Input{"shop": projectInput("shop", "web", "db"), "blog": projectInput("blog", "site")}
	pairAs(t, paired, ts.URL, t.TempDir(), agentapi.Access_ACCESS_DEPLOY, &agenthost.Service{Version: "test", Engine: there, Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER})
	host := waitDescribed(t, paired).ID

	part := bringForm("data")
	part["host"], part["choose"], part["service"] = []string{host}, []string{"yes"}, []string{"db"}
	review := f.send(f.submit(owner, "/web/compose/running", part)).Body.String()
	contains(t, review, "outside this stack by web")
	part.Set("version", versionIn(t, review))
	f.send(f.submit(owner, "/web/compose/running/stacks", part))

	all := severalForm("blog", "shop")
	all["host"] = []string{host}
	review = f.send(f.submit(owner, several, all)).Body.String()
	for _, found := range regexp.MustCompile(`name="version" value="([0-9a-f]*)"`).FindAllStringSubmatch(review, -1) {
		all.Add("version", found[1])
	}
	contains(t, f.send(f.submit(owner, severalMake, all)).Body.String(), `href="/stacks/blog/edit?brought=blog"`, `href="/stacks/shop/edit?brought=shop"`)
	for _, name := range []string{"data", "blog", "shop"} {
		if st, err := f.s.store.Get(name); err != nil || st.Host != host {
			t.Errorf("%s: %+v %v", name, st, err)
		}
	}
	if f.engine.Calls() != 0 {
		t.Error("this machine was read instead")
	}
	f.private(t)
}

func TestWhatAStackBroughtInStartsWith(t *testing.T) {
	f := newBringFixture(t, agentapi.Access_ACCESS_DEPLOY)
	owner := f.session(t, "sso:owner", auth.RoleOwner)
	const settings = "/settings/general/brought-in"
	contains(t, f.send(f.submit(owner, settings, url.Values{})).Body.String(), "Nothing was saved")
	f.s.web.SetBringStart(filepath.Join(t.TempDir(), "brought-in.json"))

	form := bringForm("shop")
	review := f.send(f.submit(owner, "/web/compose/running", form)).Body.String()
	contains(t, review, `name="auto_rollback" checked`)
	contains(t, f.send(f.submit(owner, settings, url.Values{})).Body.String(), "Saved.")
	review = f.send(f.submit(owner, "/web/compose/running", form)).Body.String()
	if strings.Contains(review, `name="auto_rollback" checked`) {
		t.Error("the saved choice is not offered")
	}
	contains(t, f.send(f.submit(owner, settings, url.Values{"rule": {"on"}})).Body.String(), "Choose at least one step")

	form.Set("version", versionIn(t, review))
	form.Set("start", "yes")
	if w := f.send(f.submit(owner, "/web/compose/running/stacks", form)); w.Header().Get("HX-Redirect") == "" {
		t.Fatal(w.Body)
	}
	if st, err := f.s.store.Get("shop"); err != nil || st.AutoRollback {
		t.Fatal(st, err)
	}
}
