package web

import (
	"context"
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
