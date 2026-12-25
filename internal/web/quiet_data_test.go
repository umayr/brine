package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
)

func TestMachineNameIsNeverAWrongOne(t *testing.T) {
	for in, want := range map[string]string{
		"nas": "nas", " nas.local ": "nas.local",
		"": thisHost, "   ": thisHost, "0a1b2c3d4e5f": thisHost, strings.Repeat("ab", 32): thisHost,
		"two words": thisHost, "bad\nname": thisHost, strings.Repeat("a", 254): thisHost,
	} {
		if got := machineNameOf(in); got != want {
			t.Errorf("machineNameOf(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHostsWithOneNameStayApart(t *testing.T) {
	now := time.Now()
	got := pairedNames("nas", []hosts.Host{
		{ID: "c", Name: "Edge", PairedAt: now.Add(2 * time.Hour)},
		{ID: "a", Name: "NAS", PairedAt: now},
		{ID: "b", Name: "edge", PairedAt: now.Add(time.Hour)},
		{ID: "d", PairedAt: now},
	})
	for id, want := range map[string]string{"a": "NAS #2", "b": "edge", "c": "Edge #2", "d": "d"} {
		if got[id] != want {
			t.Errorf("%s is called %q, want %q", id, got[id], want)
		}
	}
}

func TestMachineNameWhileTheEngineDoesNotAnswer(t *testing.T) {
	rig := newGroupsRig(t)
	rig.local.Down = true
	if got := rig.handler.machineName(context.Background()); got != thisHost {
		t.Errorf("a silent engine gave the name %q", got)
	}
}

func TestStackAddressAndVersion(t *testing.T) {
	for in, want := range map[string]string{
		"photos.example.com":            "https://photos.example.com",
		"http://nas:8080/app":           "http://nas:8080/app",
		"https://[fd00::1]:8443":        "https://[fd00::1]:8443",
		"javascript:alert(1)":           "",
		"data:text/html,x":              "",
		"ftp://nas":                     "",
		"//nas/x":                       "",
		"https://user:secret@nas":       "",
		"https://user@nas":              "",
		"https://nas:99999":             "",
		"https://":                      "",
		"nas example":                   "",
		"https://nas\\@evil.example":    "",
		"":                              "",
		"https://nas/" + "\x00":         "",
		strings.Repeat("a.", 1200) + "": "",
	} {
		got, ok := parseAddress(in)
		if got.URL != want || ok != (want != "") {
			t.Errorf("parseAddress(%q) = %q %v, want %q", in, got.URL, ok, want)
		}
	}
	containers := []engine.ContainerInfo{
		{Image: "db:16", Labels: map[string]string{addressLabel: "javascript:alert(1)"}},
		{Image: "web:2.1@sha256:abc", Ports: []string{"0.0.0.0:9000->9000/tcp", "0.0.0.0:8201->80/tcp", "0.0.0.0:53->53/udp"}},
	}
	if a := addressOf(containers); a.URL != "" || a.Port != ":8201" {
		t.Errorf("address of an unusable label: %+v", a)
	}
	if main, _ := mainContainer(containers); imageTag(main.Image) != "2.1" {
		t.Errorf("version: %q", imageTag(main.Image))
	}
	for _, ref := range []string{"nginx", "sha256:abc", "registry:5000/app", "app@sha256:abc"} {
		if v := imageTag(ref); v != "" {
			t.Errorf("imageTag(%q) = %q: a version was made up", ref, v)
		}
	}
}

func stackContainer(stack, service, state, status string) engine.ContainerInfo {
	return engine.ContainerInfo{Name: stack + "-" + service, Image: service + ":1", State: state, Status: status, Stack: stack,
		Labels: map[string]string{"dill.managed": "true", "dill.stack": stack, "dill.service": service}}
}

func TestVerdictPutsTheWorstFirst(t *testing.T) {
	level, words, more := verdict([]saying{{levelOff, "1 stopped"}, {levelWaiting, "update"}, {levelUnknown, "history not read"}, {levelWrong, "api crashed"}})
	if level != levelWrong || words != "api crashed" || more != 2 {
		t.Errorf("verdict: %s %q +%d", level, words, more)
	}
	if level, words, _ := verdict(nil); level != levelOK || words != "" {
		t.Errorf("nothing to say: %s %q", level, words)
	}
}

// quietRig is the groups rig with stacks of its own.
func quietRig(t *testing.T) (*groupsRig, *store.FSStore) {
	t.Helper()
	rig := newGroupsRig(t)
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	useStacks(t, rig.handler, st)
	return rig, st
}

func addStack(t *testing.T, st *store.FSStore, name, host string) {
	t.Helper()
	if _, err := st.Create(name, "amends \"x\"\n"); err != nil {
		t.Fatal(err)
	}
	if host != "" {
		if err := st.SetHost(name, host); err != nil {
			t.Fatal(err)
		}
	}
}

func stackRowOf(t *testing.T, page, name string) string {
	t.Helper()
	i := strings.Index(page, `id="stack-row-`+name+`"`)
	if i < 0 {
		t.Fatalf("no row for %s: %s", name, page)
	}
	row := page[i:]
	return row[:strings.Index(row, "</tr>")]
}

func TestStackRowsSayWhatWasReadAndNothingElse(t *testing.T) {
	rig, st := quietRig(t)
	app := stackContainer("app", "web", "running", "Up 2 hours")
	app.Labels[addressLabel] = "https://app.example.com"
	rig.local.Add(app)
	rig.local.Add(stackContainer("app", "db", "exited", "Exited (1) 2 minutes ago"))
	addStack(t, st, "app", "")
	addStack(t, st, "idle", "")
	far := hosttest.NewEngine("far", stackContainer("far", "web", "running", "Up 2 hours"))
	id, agentHandle := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, far)
	addStack(t, st, "far", id)

	page := rig.get("/web/stacks").Body.String()
	row := stackRowOf(t, page, "app")
	for _, want := range []string{`data-level="wrong"`, "db crashed", `href="https://app.example.com"`, `rel="noopener noreferrer"`, "data-stack-version>1<"} {
		if !strings.Contains(row, want) {
			t.Errorf("app row lacks %q: %s", want, row)
		}
	}
	if row := stackRowOf(t, page, "idle"); !strings.Contains(row, `data-level="off"`) || !strings.Contains(row, "not running") {
		t.Errorf("idle row: %s", row)
	}
	if row := stackRowOf(t, page, "far"); !strings.Contains(row, `data-level="ok"`) || !strings.Contains(row, ">alpha<") {
		t.Errorf("paired row: %s", row)
	}

	// A host that stops answering leaves its stack not known, never fine.
	agentHandle.Stop()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if h, _ := rig.lab.Manager().Get(id); !h.Connected {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	row = stackRowOf(t, rig.get("/web/stacks").Body.String(), "far")
	if !strings.Contains(row, `data-level="unknown"`) || !strings.Contains(row, "no answer") {
		t.Errorf("silent host row: %s", row)
	}
}

func TestHostFilter(t *testing.T) {
	rig, st := quietRig(t)
	addStack(t, st, "here-app", "")
	// With one host there is nothing to filter.
	for _, p := range []string{"/", "/stacks", "/containers", "/hosts"} {
		if body := rig.get(p).Body.String(); strings.Contains(body, "data-host-filter") {
			t.Errorf("%s shows a host filter with one host", p)
		}
	}
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("ea"))
	addStack(t, st, "far-app", id)

	for _, p := range []string{"/", "/stacks", "/containers", "/hosts", "/web/stacks", "/web/dashboard"} {
		w := rig.get(p + "?host=nope")
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "Host not found") {
			t.Errorf("%s with an unknown host: %d %.200s", p, w.Code, w.Body.String())
		}
	}
	for _, p := range []string{"/", "/stacks", "/containers", "/hosts"} {
		body := rig.get(p + "?host=" + id).Body.String()
		if !strings.Contains(body, "data-host-filter") {
			t.Errorf("%s honours the filter and does not show it", p)
		}
		for _, link := range []string{`href="/?host=` + id, `href="/stacks?host=` + id, `href="/containers?host=` + id, `href="/hosts?host=` + id} {
			if !strings.Contains(body, link) {
				t.Errorf("%s does not keep the filter in %q", p, link)
			}
		}
	}
	list := rig.get("/web/stacks?host=" + id).Body.String()
	if !strings.Contains(list, `id="stack-row-far-app"`) || strings.Contains(list, `id="stack-row-here-app"`) {
		t.Errorf("filtered list: %s", list)
	}
	list = rig.get("/web/stacks?host=local").Body.String()
	if strings.Contains(list, `id="stack-row-far-app"`) || !strings.Contains(list, `id="stack-row-here-app"`) {
		t.Errorf("local list: %s", list)
	}
	// A reader who is not signed in is given no paired host to name.
	if w := rig.do("GET", "/web/stacks?host="+id, nil, nil); w.Code == http.StatusOK {
		t.Errorf("anonymous: %d", w.Code)
	}
	if w := unsigned(rig.handler.stacks.stackList, "/web/stacks?host="+id); w.Code != http.StatusNotFound {
		t.Errorf("no account, filtering by a paired host: %d", w.Code)
	}
}

// unsigned calls a handler with no account, as Brine without sign-in does.
func unsigned(handler http.HandlerFunc, target string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	router := chi.NewRouter()
	router.Get("/web/stacks/{name}/usage", handler)
	router.NotFound(handler)
	router.Get("/web/stacks", handler)
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
	return w
}

type countingEngine struct {
	*hosttest.Engine
	asked chan string
}

func (e countingEngine) ReadContainerMetrics(ctx context.Context, ref string) (engine.ContainerMetrics, error) {
	e.asked <- ref
	return e.Engine.ReadContainerMetrics(ctx, ref)
}

func TestStackUsageReadsThatStackOnly(t *testing.T) {
	eng := hosttest.NewEngine("e", stackContainer("app", "db", "running", "Up"), stackContainer("app", "db2", "exited", "Exited (1)"), stackContainer("other", "web", "running", "Up"))
	for i := range usageContainers + 4 {
		eng.Add(stackContainer("app", fmt.Sprintf("web%02d", i), "running", "Up"))
	}
	counted := countingEngine{eng, make(chan string, 100)}
	view := readStackUsage(context.Background(), "app", counted)
	if n := len(counted.asked); n != usageContainers {
		t.Errorf("asked about %d containers, want %d", n, usageContainers)
	}
	other := hosttest.ContainerID("other-web")
	for len(counted.asked) > 0 {
		if <-counted.asked == other {
			t.Error("read another stack's container")
		}
	}
	first := view.Services[0]
	if first.Service != "db" || first.CPU != "1.5%" || first.Memory == "" {
		t.Errorf("db: %+v", first)
	}
	// Containers past the bound were not read, so they are not zero.
	if last := view.Services[len(view.Services)-1]; last.CPU != "" || last.Memory != "" {
		t.Errorf("an unread service has a total: %+v", last)
	}
}

func TestUsageSumLacksNothingSilently(t *testing.T) {
	cpu, mem := 2.0, uint64(1<<20)
	web := stackContainer("app", "web", "running", "Up")
	got := sumUsage("app", []engine.ContainerInfo{web, web}, []*engine.ContainerMetrics{{CPUPercent: &cpu, MemoryUsage: &mem}, nil})
	if len(got) != 1 || got[0].CPU != "" || got[0].Memory != "" || got[0].Running != 2 {
		t.Errorf("a total that lacks a container: %+v", got)
	}
}

func TestStackUsageRoute(t *testing.T) {
	rig, st := quietRig(t)
	rig.handler.Engine = "docker"
	rig.local.Add(stackContainer("app", "web", "running", "Up"))
	addStack(t, st, "app", "")
	id, agentHandle := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("ea", stackContainer("far", "web", "running", "Up")))
	addStack(t, st, "far", id)
	addStack(t, st, "bare", "")

	if w := rig.do("GET", "/web/stacks/app/usage", nil, nil); w.Code == http.StatusOK {
		t.Errorf("anonymous: %d", w.Code)
	}
	if w := unsigned(rig.handler.stacks.stackUsage, "/web/stacks/far/usage"); w.Code != http.StatusUnauthorized {
		t.Errorf("no account on a paired host's stack: %d", w.Code)
	}
	if w := rig.get("/web/stacks/nope/usage"); w.Code != http.StatusNotFound {
		t.Errorf("unknown stack: %d", w.Code)
	}
	w := rig.get("/web/stacks/app/usage")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "1.5%") || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("local: %d %s", w.Code, w.Body)
	}
	// The paired host does not say it reports readings, as an old agent does not.
	if w := rig.get("/web/stacks/far/usage"); !strings.Contains(w.Body.String(), "data-usage-note") || !strings.Contains(w.Body.String(), "does not report") || strings.Contains(w.Body.String(), "data-usage-for") {
		t.Errorf("old agent: %d %s", w.Code, w.Body)
	}
	// Podman's readings are shown as Docker's are.
	rig.handler.Engine = "podman"
	if w := rig.get("/web/stacks/app/usage"); !strings.Contains(w.Body.String(), "1.5%") {
		t.Errorf("Podman: %s", w.Body)
	}
	// An engine that reports no readings is not why a stack with no containers
	// shows none.
	rig.handler.Agent = hosttest.Local(t, agent.NewLocalAgent(struct{ engine.Engine }{rig.local}, nil), rig.handler.Stacks, t.TempDir())
	if w := rig.get("/web/stacks/bare/usage"); !strings.Contains(w.Body.String(), "has no containers") || strings.Contains(w.Body.String(), "does not report") {
		t.Errorf("no containers: %s", w.Body)
	}
	if w := rig.get("/web/stacks/app/usage"); !strings.Contains(w.Body.String(), "does not report") {
		t.Errorf("no readings: %s", w.Body)
	}
	agentHandle.Stop()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if h, _ := rig.lab.Manager().Get(id); !h.Connected {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if w := rig.get("/web/stacks/far/usage"); !strings.Contains(w.Body.String(), "disconnected") || strings.Contains(w.Body.String(), "%<") {
		t.Errorf("silent host: %d %s", w.Code, w.Body)
	}
}

func TestDashboardBodyHostLoad(t *testing.T) {
	rig, _ := quietRig(t)
	id, agentHandle := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("ea"))
	if w := rig.do("GET", "/web/dashboard", nil, nil); w.Code == http.StatusOK {
		t.Errorf("anonymous: %d", w.Code)
	}
	if body := unsigned(rig.handler.home.dashboardBody, "/web/dashboard").Body.String(); strings.Contains(body, `data-host-metrics="live"`) || strings.Contains(body, "alpha") {
		t.Errorf("no account got live metrics or a paired host: %s", body)
	}
	half, total, free := 0.5, uint64(100), uint64(25)
	rig.handler.hosts.noteSample(hostEvent{Host: id, CPU: &half, DiskTotal: &total, DiskAvailable: &free, ServerReceivedMS: time.Now().Add(-time.Minute).UnixMilli()})
	agentHandle.Stop()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if h, _ := rig.lab.Manager().Get(id); !h.Connected {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	body := rig.get("/web/dashboard?host=" + id).Body.String()
	for _, want := range []string{"Metrics of alpha last reported", `aria-label="CPU 50%, last reported"`, `aria-label="Engine disk 75%, last reported"`, "ui-meter-stale"} {
		if !strings.Contains(body, want) {
			t.Errorf("silent host lacks %q: %s", want, body)
		}
	}
}

// Who deployed is deploy history, which only a signed-in browser is given.
func TestStackRowLastDeploy(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	id := requestID(t, r.post("/web/stacks/web/host/plan", nil).Body.String())
	if w := r.post("/web/stacks/web/host/apply", url.Values{"request": {id}}); w.Code != http.StatusOK {
		t.Fatalf("apply: %d %s", w.Code, w.Body.String())
	}
	row := stackRowOf(t, r.do("GET", "/web/stacks", r.session, nil).Body.String(), "web")
	if !strings.Contains(row, "Deployed just now by admin.") || !strings.Contains(row, "<time data-relative") {
		t.Errorf("signed in: %s", row)
	}
	if row := stackRowOf(t, r.do("GET", "/web/stacks", hostsBearer(), nil).Body.String(), "web"); strings.Contains(row, "by admin") || strings.Contains(row, "<time") || !strings.Contains(row, ">unknown<") {
		t.Errorf("a token was given deploy history: %s", row)
	}
}

// A paired host's readings come through its agent.
func TestStackUsageOfAPairedHost(t *testing.T) {
	rig, st := quietRig(t)
	far := hosttest.NewEngine("far", stackContainer("far", "web", "running", "Up 2 hours"), stackContainer("other", "db", "running", "Up"))
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_READ_ONLY, far, func(s *hosttest.Service) {
		s.Description.Features = append(s.Description.Features, agentapi.Feature_FEATURE_CONTAINER_STATS)
	})
	addStack(t, st, "far", id)
	body := rig.get("/web/stacks/far/usage").Body.String()
	for _, want := range []string{`data-usage-for="web"`, `aria-label="web CPU 1.5% of one core"`, `aria-label="web memory `} {
		if !strings.Contains(body, want) {
			t.Errorf("paired usage lacks %q: %s", want, body)
		}
	}
	if strings.Contains(body, "data-usage-note") || strings.Contains(body, `data-usage-for="db"`) {
		t.Errorf("paired usage: %s", body)
	}
}

// An older agent on Podman says it has readings, and has none of the CPU: its
// pages show none, as before. A newer one says so.
func TestStackUsageOfAPodmanHost(t *testing.T) {
	for _, newer := range []bool{false, true} {
		rig, st := quietRig(t)
		web := stackContainer("far", "web", "running", "Up 2 hours")
		far := hosttest.NewEngine("far", web)
		id, _ := rig.pair("alpha", agentapi.Access_ACCESS_READ_ONLY, far, func(s *hosttest.Service) {
			s.Description.Engine.Kind = agentapi.EngineKind_ENGINE_KIND_PODMAN
			s.Description.Features = append(s.Description.Features, agentapi.Feature_FEATURE_CONTAINER_STATS)
			if newer {
				s.Description.Features = append(s.Description.Features, agentapi.Feature_FEATURE_PODMAN_STATS)
			}
		})
		addStack(t, st, "far", id)
		usage := rig.get("/web/stacks/far/usage").Body.String()
		page := rig.get("/hosts/" + id + "/containers/" + hosttest.ContainerID(web.Name)).Body.String()
		if strings.Contains(usage, "1.5%") != newer || strings.Contains(usage, "does not report") == newer || strings.Contains(page, "container-metrics-panel") != newer {
			t.Errorf("newer agent %v: %s", newer, usage)
		}
	}
}

// Pages that ask a paired host together share one read, and none is answered
// from before a change.
func TestPairedReadsAreSharedUntilAChange(t *testing.T) {
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", running("web"))
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	engines := rig.handler.fleet.engines
	read := func(ctx context.Context) {
		t.Helper()
		if _, err := engines.read(ctx, id, kindContainers); err != nil {
			t.Fatal(err)
		}
	}
	shared := engine.SharedRead(context.Background())
	before := eng.Lists()
	for range 10 {
		read(shared)
	}
	if n := eng.Lists() - before; n != 1 {
		t.Errorf("ten pages made %d reads", n)
	}
	engine.Changed()
	read(shared)
	if n := eng.Lists() - before; n != 2 {
		t.Errorf("after a change: %d reads, want 2", n)
	}
	// A reader that decides something reads for itself.
	read(context.Background())
	if n := eng.Lists() - before; n != 3 {
		t.Errorf("an unshared read was answered from another: %d reads, want 3", n)
	}
	// A read that fails is not kept.
	engine.Changed()
	eng.Down = true
	if _, err := engines.read(shared, id, kindContainers); err == nil {
		t.Fatal("a down engine answered")
	}
	eng.Down = false
	read(shared)
}

// Only a request that reads is answered from a shared read, and any other
// request expires what was read before it.
func TestSharedReadsByMethod(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete} {
		reads := method == http.MethodGet || method == http.MethodHead
		before := engine.Changes()
		var during uint64
		SharedReads(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			during = engine.Changes()
			if engine.IsSharedRead(r.Context()) != reads {
				t.Errorf("%s: shared = %v", method, !reads)
			}
		})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, "/", nil))
		if changed := during != before && engine.Changes() != during; changed == reads {
			t.Errorf("%s: changed = %v", method, changed)
		}
	}
}

// The row and the alert read one rule: a stack that was stopped is no news,
// and one that ended by itself with an error is, in the same words.
func TestOneRuleForStoppedAndCrashed(t *testing.T) {
	for _, tc := range []struct {
		status  string
		stopped bool // Brine's records say it stopped the stack
		level   string
		words   string
	}{
		{"Exited (0) 2 hours ago", false, levelOff, "stopped"},
		{"Exited (143) 2 hours ago", false, levelOff, "stopped"},
		{"Exited (137) 2 hours ago", true, levelOff, "stopped"},
		{"Exited (137) 2 hours ago", false, levelWrong, "db crashed"},
		{"Exited (1) 2 hours ago", true, levelWrong, "db crashed"},
	} {
		list := []engine.ContainerInfo{stackContainer("app", "db", "exited", tc.status)}
		_, said := pipsOf("app", list, false, tc.stopped, nil)
		level, words, _ := verdict(append(said, runningSayings(list, tc.stopped)...))
		if level != tc.level || words != tc.words {
			t.Errorf("row of %q, stopped %v: %s %q", tc.status, tc.stopped, level, words)
		}
		items := containerAttention(list, map[string]bool{"app": true}, containerPlace{Stopped: map[string]bool{"app": tc.stopped}})
		switch {
		case tc.level == levelOff && len(items) != 0:
			t.Errorf("alert of %q, stopped %v: %v", tc.status, tc.stopped, summarize(items))
		case tc.level == levelWrong && (len(items) != 1 || items[0].Level() != levelWrong || items[0].Kind != tc.words || items[0].Since != "2 hours ago"):
			t.Errorf("alert of %q, stopped %v: %+v", tc.status, tc.stopped, items)
		}
	}
}
