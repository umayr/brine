package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
)

func TestAStackOfSeveralVersionsShowsNone(t *testing.T) {
	t.Parallel()
	with := func(images ...string) []engine.ContainerInfo {
		var out []engine.ContainerInfo
		for _, image := range images {
			out = append(out, engine.ContainerInfo{Image: image})
		}
		return out
	}
	for _, c := range []struct {
		containers []engine.ContainerInfo
		want       string
	}{
		{with("app:2.1"), "2.1"},
		{with("app:2.1", "app:2.1"), "2.1"},
		{with("app:latest", "db:latest"), "latest"},
		{with("app:latest", "db:16"), ""},
		{with("app:2.1", "registry:5000/db@sha256:abc"), ""},
	} {
		if got := versionOf(c.containers, c.containers[0]); got != c.want {
			t.Errorf("%v: %q, want %q", c.containers, got, c.want)
		}
	}
}

func dashboardFigures(t *testing.T, w *httptest.ResponseRecorder) map[string]stackFigures {
	t.Helper()
	var body struct{ Stacks []stackFigures }
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %v %s", w.Code, err, w.Body)
	}
	out := map[string]stackFigures{}
	for _, f := range body.Stacks {
		out[f.Stack] = f
	}
	return out
}

func TestStacksUsageIsOneReadForEachHost(t *testing.T) {
	t.Parallel()
	rig, st := quietRig(t)
	rig.local.Add(stackContainer("app", "web", "running", "Up"))
	rig.local.Add(stackContainer("app", "db", "running", "Up"))
	rig.local.Add(stackContainer("idle", "web", "exited", "Exited (0)"))
	rig.local.Add(stackContainer("nobody", "web", "running", "Up"))
	far := hosttest.NewEngine("far", stackContainer("far", "web", "running", "Up"))
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_READ_ONLY, far)
	for _, name := range []string{"app", "idle", "other"} {
		addStack(t, st, name, "")
	}
	addStack(t, st, "far", id)

	w := rig.get("/web/usage")
	got := dashboardFigures(t, w)
	if f := got["app"]; !f.Running || f.CPU != "3.0%" || f.Memory != "128 MiB" {
		t.Errorf("app: %+v", f)
	}
	if f := got["idle"]; f.Running || f.CPU != "" || f.Memory != "" {
		t.Errorf("nothing running has a figure: %+v", f)
	}
	if f := got["far"]; f.Host != id || f.CPU != "1.5%" {
		t.Errorf("paired: %+v", f)
	}
	if _, ok := got["nobody"]; ok || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("a container of no stack, or a kept answer: %s", w.Body)
	}

	// Without an account a paired host's stacks are not read or named.
	got = dashboardFigures(t, unsigned(rig.handler.home.stacksUsage, "/web/usage"))
	if _, ok := got["far"]; ok || got["app"].CPU == "" {
		t.Errorf("no account: %+v", got)
	}
	// And nothing is read for a request that is not signed in at all.
	if w := rig.do("GET", "/web/usage", nil, nil); w.Code == http.StatusOK {
		t.Errorf("anonymous: %d", w.Code)
	}
}

func TestHostUsageListsTheBusiestFirst(t *testing.T) {
	t.Parallel()
	rig, _ := quietRig(t)
	far := hosttest.NewEngine("far", stackContainer("a", "calm", "running", "Up"), stackContainer("b", "busy", "running", "Up"), stackContainer("c", "off", "exited", "Exited (0)"))
	far.Busy = map[string]float64{"b-busy": 80}
	id, agentHandle := rig.pair("alpha", agentapi.Access_ACCESS_READ_ONLY, far)

	w := rig.get("/web/hosts/" + id + "/usage")
	body := w.Body.String()
	busy, calm := strings.Index(body, ">b-busy<"), strings.Index(body, ">a-calm<")
	if w.Code != http.StatusOK || busy < 0 || calm < busy || strings.Contains(body, "c-off") || !strings.Contains(body, ">All 3<") || !strings.Contains(body, "80.0%") {
		t.Errorf("%d %s", w.Code, body)
	}
	if !strings.Contains(body, `href="/hosts/`+id+`/containers/`) || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("links: %s", body)
	}
	if w := rig.get("/web/hosts/nope/usage"); w.Code != http.StatusNotFound {
		t.Errorf("unknown host: %d", w.Code)
	}

	// The same readers as the host's page, and no others.
	if w := rig.do("GET", "/web/hosts/"+id+"/usage", nil, nil); w.Code == http.StatusOK {
		t.Errorf("anonymous: %d", w.Code)
	}
	router := chi.NewRouter()
	router.Get("/web/hosts/{host}/usage", rig.handler.hosts.hostUsagePart)
	none := httptest.NewRecorder()
	router.ServeHTTP(none, httptest.NewRequest(http.MethodGet, "/web/hosts/"+id+"/usage", nil))
	if none.Code != http.StatusUnauthorized || strings.Contains(none.Body.String(), "b-busy") {
		t.Errorf("no account: %d %s", none.Code, none.Body)
	}

	// A host that cannot be read is not an empty one.
	agentHandle.Stop()
	waitDisconnected(t, rig, id)
	if body := rig.get("/web/hosts/" + id + "/usage").Body.String(); !strings.Contains(body, "Containers not readable") || strings.Contains(body, "No running containers") {
		t.Errorf("silent: %s", body)
	}
}

func TestHostUsageSaysWhatAnEngineDoesNotReport(t *testing.T) {
	t.Parallel()
	eng := hosttest.NewEngine("e", stackContainer("a", "web", "running", "Up"))
	read := readHostSamples(context.Background(), eng, false, func(engine.ContainerInfo) bool { return true })
	rows := busiest("local", read)
	if len(rows) != 1 || rows[0].CPU != "" || rows[0].Memory != "" {
		t.Errorf("%+v", rows)
	}
}

func waitDisconnected(t *testing.T, rig *groupsRig, id string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if h, _ := rig.lab.Manager().Get(id); !h.Connected {
			return
		}
	}
	t.Fatal("the host stayed connected")
}
