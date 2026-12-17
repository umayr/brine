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

func TestDashboardAndAttentionIncludeHostsAndShowSilentOnesAsUnknown(t *testing.T) {
	rig := newGroupsRig(t)
	ea := hosttest.NewEngine("ea", running("a1"), running("a2"))
	ea.AddImage(image("nginx:1", 1<<20))
	a, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, ea)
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
	page := rig.get("/").Body.String()
	for _, want := range []string{"+ <b>2/2</b> on hosts", "2 hosts not answering", "+ <b>1</b> on hosts"} {
		if !strings.Contains(page, want) {
			t.Errorf("dashboard: missing %q", want)
		}
	}
	att := rig.get("/attention").Body.String()
	for _, want := range []string{`href="/hosts/` + d + `"`, `href="/hosts/` + off + `"`, "Host disconnected", "Engine unavailable"} {
		if !strings.Contains(att, want) {
			t.Errorf("attention: missing %q in %s", want, att)
		}
	}
	if strings.Contains(att, `href="/hosts/`+a+`"`) {
		t.Error("a host that answered has an attention item")
	}
	// The header pill counts them.
	pill := rig.get("/web/attention/count").Body.String()
	if !strings.Contains(pill, `data-count="2"`) {
		t.Errorf("pill: %s", pill)
	}
}

func TestDashboardIsUnchangedWithoutPairedHostsOrForNonOwners(t *testing.T) {
	rig := newGroupsRig(t)
	page := rig.get("/").Body.String()
	if strings.Contains(page, "on hosts") || strings.Contains(page, "not answering") || !strings.Contains(page, "counts are from the local engine") {
		t.Errorf("the dashboard changed with no hosts: %s", page)
	}
	rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("e", running("x")))
	// An API token is not the owner's browser session, but it is the owner: it
	// sees hosts. A signed-out request sees nothing of them.
	if w := rig.do("GET", "/", nil, nil); strings.Contains(w.Body.String(), "on hosts") {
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
	rig.get("/")
	if n := eng.Lists() - before; n != 1 {
		t.Errorf("a refresh listed containers %d times", n)
	}
}
