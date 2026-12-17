package web

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
)

func unhealthy(name string) engine.ContainerInfo {
	c := running(name)
	s := "unhealthy"
	c.HealthStatus = &s
	return c
}

func stopped(name string) engine.ContainerInfo {
	return engine.ContainerInfo{Name: name, Image: "x", State: "exited", Status: "Exited (0) 1 hour ago"}
}

func TestHostSummaryCountsAreReadOnceAndNeverZeroWhenUnread(t *testing.T) {
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", running("a"), running("b"), stopped("c"), unhealthy("d"))
	eng.AddImage(image("nginx:1", 1<<20))
	eng.AddImage(image("redis:7", 1<<20))
	eng.SetResources(engine.ResourceInventory{Networks: []engine.NetworkResource{{Name: "n"}}, Volumes: []engine.VolumeResource{}, AttachmentsComplete: true})
	id, handle := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)

	page := rig.get("/hosts/" + id).Body.String()
	if !strings.Contains(page, `hx-get="/web/hosts/`+id+`/summary" hx-trigger="load"`) || strings.Contains(page, "inventory-refresh") {
		t.Errorf("the summary is not loaded once on open")
	}
	body := rig.get("/web/hosts/" + id + "/summary").Body.String()
	for _, want := range []string{"3 running · 1 stopped · 1 unhealthy", "2 images", "1 network · 0 volumes", `href="/containers?host=` + id + `"`, `href="/images?host=` + id + `"`, `href="/resources?host=` + id + `"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %s", want, body)
		}
	}
	// Unreadable: dashes.
	eng.SetDown(true)
	body = rig.get("/web/hosts/" + id + "/summary").Body.String()
	if strings.Contains(body, "running") || strings.Contains(body, "0 images") || strings.Count(body, ">—<") < 3 {
		t.Errorf("an unread count is not a dash: %s", body)
	}
	eng.SetDown(false)
	handle.Stop()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if h, _ := rig.lab.Manager().Get(id); !h.Connected {
			break
		}
	}
	body = rig.get("/web/hosts/" + id + "/summary").Body.String()
	if strings.Count(body, ">—<") != 3 || !strings.Contains(body, "disconnected") {
		t.Errorf("disconnected: %s", body)
	}
	// Only the owner.
	if w := rig.do("GET", "/web/hosts/"+id+"/summary", nil, nil); w.Code != http.StatusFound && w.Code != http.StatusUnauthorized {
		t.Errorf("anonymous: %d", w.Code)
	}
}

func TestDashboardHostCountsLoadApartAndSilentHostsAreUnknown(t *testing.T) {
	rig := newGroupsRig(t)
	ea := hosttest.NewEngine("ea", running("a1"), running("a2"))
	ea.AddImage(image("nginx:1", 1<<20))
	rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, ea)
	down := hosttest.NewEngine("ed", running("d1"))
	down.SetDown(true)
	d, _ := rig.pair("beta", agentapi.Access_ACCESS_DEPLOY, down)
	off, handle := rig.pair("gamma", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("eg"))
	handle.Stop()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if h, _ := rig.lab.Manager().Get(off); !h.Connected {
			break
		}
	}
	// The page says it is reading, and shows no host counts of its own.
	page := rig.get("/").Body.String()
	if !strings.Contains(page, `hx-get="/web/dashboard/hosts" hx-trigger="load"`) || !strings.Contains(page, "Reading the hosts") || strings.Contains(page, "not answering") {
		t.Errorf("dashboard: %s", page)
	}
	part := rig.get("/web/dashboard/hosts").Body.String()
	for _, want := range []string{"<b>2/2</b> containers running", "<b>1</b> image on hosts", "2 hosts not answering"} {
		if !strings.Contains(part, want) {
			t.Errorf("partial: missing %q in %s", want, part)
		}
	}
	// Every host silent: no counts at all, not zero.
	ea.SetDown(true)
	if all := rig.get("/web/dashboard/hosts").Body.String(); strings.Contains(all, "containers running") || strings.Contains(all, ">0<") || !strings.Contains(all, "3 hosts not answering") {
		t.Errorf("all silent: %s", all)
	}
	att := rig.get("/attention").Body.String()
	for _, want := range []string{`href="/hosts/` + off + `"`, "Host disconnected"} {
		if !strings.Contains(att, want) {
			t.Errorf("attention: missing %q in %s", want, att)
		}
	}
	if strings.Contains(att, "Not answering") || strings.Contains(att, `href="/hosts/`+d+`"`) {
		t.Error("attention reads hosts: a host whose engine is down has an item")
	}
	if !strings.Contains(rig.get("/web/attention/count").Body.String(), `data-count="1"`) {
		t.Error("the pill does not count the disconnected host")
	}
}

func TestPillAttentionAndDashboardNeverAskAHost(t *testing.T) {
	rig := newGroupsRig(t)
	e1, e2 := hosttest.NewEngine("e1", running("x")), hosttest.NewEngine("e2", running("y"))
	e1.AddImage(image("nginx:1", 1<<20))
	rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, e1)
	rig.pair("beta", agentapi.Access_ACCESS_DEPLOY, e2)
	before := e1.Calls() + e2.Calls()
	for _, p := range []string{"/web/attention/count", "/attention", "/"} {
		if w := rig.get(p); w.Code != http.StatusOK {
			t.Fatalf("%s: %d", p, w.Code)
		}
	}
	if n := e1.Calls() + e2.Calls() - before; n != 0 {
		t.Errorf("the pill, Attention and the Dashboard made %d engine calls to paired hosts", n)
	}
}

func TestDashboardIsUnchangedWithoutPairedHostsOrForNonOwners(t *testing.T) {
	rig := newGroupsRig(t)
	page := rig.get("/").Body.String()
	if strings.Contains(page, "on hosts") || strings.Contains(page, "not answering") || strings.Contains(page, "dash-hosts") || !strings.Contains(page, "counts are from the local engine") {
		t.Errorf("the dashboard changed with no hosts: %s", page)
	}
	rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("e", running("x")))
	// An API token is not the owner's browser session, but it is the owner: it
	// sees hosts. A signed-out request sees nothing of them.
	if w := rig.do("GET", "/", nil, nil); strings.Contains(w.Body.String(), "dash-hosts") {
		t.Error("an anonymous request saw hosts")
	}
}

func TestPaletteHasHostEntriesForTheOwnerOnly(t *testing.T) {
	rig := newGroupsRig(t)
	var before paletteResponse
	_ = json.Unmarshal(rig.get("/web/palette").Body.Bytes(), &before)
	rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("e"))
	var after paletteResponse
	_ = json.Unmarshal(rig.get("/web/palette").Body.Bytes(), &after)
	if len(after.Pages) != len(before.Pages)+3 {
		t.Fatalf("pages %d -> %d", len(before.Pages), len(after.Pages))
	}
	got := map[string]bool{}
	for _, p := range after.Pages {
		got[p.Label] = true
	}
	for _, l := range []string{"Containers on alpha", "Images on alpha", "Networks & volumes on alpha"} {
		if !got[l] {
			t.Errorf("missing %q", l)
		}
	}
	var anon paletteResponse
	_ = json.Unmarshal(rig.do("GET", "/web/palette", nil, nil).Body.Bytes(), &anon)
	for _, p := range anon.Pages {
		if strings.Contains(p.Label, " on alpha") {
			t.Error("a signed-out palette lists hosts")
		}
	}
}

func TestFleetReadsAHostOncePerRefresh(t *testing.T) {
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", running("x"))
	rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	before := eng.Lists()
	rig.get("/web/dashboard/hosts")
	if n := eng.Lists() - before; n != 1 {
		t.Errorf("a refresh listed containers %d times", n)
	}
}
