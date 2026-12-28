package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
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
	t.Parallel()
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
	for _, want := range []string{"Containers <b>3 running, 1 stopped, 1 unhealthy</b>", "Images <b>2</b>", "Networks <b>1</b>", "Volumes <b>0</b>", `href="/containers?host=` + id + `"`, `href="/resources/images?host=` + id + `"`, `href="/resources/networks?host=` + id + `"`, `href="/resources/volumes?host=` + id + `"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %s", want, body)
		}
	}
	// Unreadable: said, never 0.
	eng.SetDown(true)
	body = rig.get("/web/hosts/" + id + "/summary").Body.String()
	if strings.Contains(body, "running") || strings.Contains(body, "<b>") || strings.Count(body, "not read") != 4 {
		t.Errorf("an unread count is not said to be so: %s", body)
	}
	eng.SetDown(false)
	handle.Stop()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if h, _ := rig.lab.Manager().Get(id); !h.Connected {
			break
		}
	}
	body = rig.get("/web/hosts/" + id + "/summary").Body.String()
	// Not connected, which the page says at its top: no count at all.
	if strings.Contains(body, "<b>") || strings.Contains(body, "running") {
		t.Errorf("disconnected: %s", body)
	}
	// Only the owner.
	if w := rig.do("GET", "/web/hosts/"+id+"/summary", nil, nil); w.Code != http.StatusFound && w.Code != http.StatusUnauthorized {
		t.Errorf("anonymous: %d", w.Code)
	}
}

func TestDashboardHostCountsLoadApartAndSilentHostsAreUnknown(t *testing.T) {
	t.Parallel()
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
	// The page says it is reading, and shows no host counts of its own. Without a
	// stack it asks what to run.
	testutil.Create(t, rig.handler.Stacks, "web", "// web\n")
	page := rig.get("/").Body.String()
	if !strings.Contains(page, `hx-get="/web/dashboard" hx-trigger="load, refresh-stacks`) || !strings.Contains(page, "Reading your stacks") || strings.Contains(page, "hosts answer") {
		t.Errorf("dashboard: %s", page)
	}
	part := rig.get("/web/dashboard").Body.String()
	for _, want := range []string{"3 of 3 containers run.", "3 of 4 hosts answer.", "The containers of 2 hosts are not counted."} {
		if !strings.Contains(part, want) {
			t.Errorf("partial: missing %q in %s", want, part)
		}
	}
	// Every host silent: no counts at all, not zero. A Dashboard opened again
	// within a minute uses the reads it made, so move past that.
	ea.SetDown(true)
	now := time.Now
	rig.handler.fleet.engines.now = func() time.Time { return now().Add(attentionReread + time.Second) }
	if all := rig.get("/web/dashboard").Body.String(); strings.Contains(all, "3 of 3") || strings.Contains(all, " fine.") || !strings.Contains(all, "The containers of 3 hosts are not counted.") {
		t.Errorf("all silent: %s", all)
	}
	att := rig.get("/attention").Body.String()
	for _, want := range []string{`href="/hosts/` + off + `"`, "Not connected"} {
		if !strings.Contains(att, want) {
			t.Errorf("attention: missing %q in %s", want, att)
		}
	}
	// The Dashboard's reads of the two connected hosts failed: each is
	// "Containers not read", apart from the disconnected one, and never fine.
	if strings.Contains(att, "Not answering") || strings.Contains(att, `href="/hosts/`+d+`"`) || strings.Count(att, `<span>Containers not read`) != 2 || !strings.Contains(att, `href="/containers?host=`+d+`"`) {
		t.Errorf("attention: the failed reads are not their own items: %s", att)
	}
	if !strings.Contains(rig.get("/web/attention/count").Body.String(), `data-count="3"`) {
		t.Error("the pill does not count the disconnected host and the failed reads")
	}
}

func TestPillAttentionAndDashboardNeverAskAHost(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	e1, e2 := hosttest.NewEngine("e1", running("x")), hosttest.NewEngine("e2", running("y"))
	e1.AddImage(image("nginx:1", 1<<20))
	rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, e1)
	rig.pair("beta", agentapi.Access_ACCESS_DEPLOY, e2)
	// The first page of a Brine without stacks does: it names what runs there.
	testutil.Create(t, rig.handler.Stacks, "web", "// web\n")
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
	t.Parallel()
	rig := newGroupsRig(t)
	page := rig.get("/web/dashboard").Body.String()
	if strings.Contains(page, "hosts answer") || strings.Count(page, `data-host-metrics=`) != 1 || strings.Contains(page, "not counted") {
		t.Errorf("the dashboard with no hosts: %s", page)
	}
	rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("e", running("x")))
	// An API token is not the owner's browser session, but it is the owner: it
	// sees hosts. A signed-out request sees nothing of them.
	for _, p := range []string{"/", "/web/dashboard"} {
		if w := rig.do("GET", p, nil, nil); w.Code == http.StatusOK || strings.Contains(w.Body.String(), "alpha") {
			t.Errorf("an anonymous request of %s: %d %s", p, w.Code, w.Body)
		}
	}
}

func TestPaletteHasHostEntriesForTheOwnerOnly(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	var before paletteResponse
	_ = json.Unmarshal(rig.get("/web/palette").Body.Bytes(), &before)
	rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("e"))
	var after paletteResponse
	_ = json.Unmarshal(rig.get("/web/palette").Body.Bytes(), &after)
	if len(after.Pages) != len(before.Pages)+6 {
		t.Fatalf("pages %d -> %d", len(before.Pages), len(after.Pages))
	}
	got := map[string]bool{}
	for _, p := range after.Pages {
		got[p.Label] = true
	}
	for _, l := range []string{"alpha", "Containers on alpha", "Images on alpha", "Networks on alpha", "Volumes on alpha"} {
		if !got[l] {
			t.Errorf("missing %q", l)
		}
	}
	var anon paletteResponse
	_ = json.Unmarshal(rig.do("GET", "/web/palette", nil, nil).Body.Bytes(), &anon)
	for _, p := range anon.Pages {
		if strings.Contains(p.Label, "alpha") {
			t.Error("a signed-out palette lists hosts")
		}
	}
}

// The palette lists a paired host's containers as Brine read them last, and asks
// no host itself.
func TestPaletteKnowsPairedHosts(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", engine.ContainerInfo{ID: "c1", Name: "shop-web", Stack: "shop", State: "running"})
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	useStacks(t, rig.handler, testutil.Stacks(t, "", &store.Stack{ID: "shop", Name: "shop", Host: id}, &store.Stack{ID: "here", Name: "here"}))
	if out := decodePalette(t, rig.get("/web/palette")); !slices.Contains(out.Unavailable, "containers on alpha") || slices.ContainsFunc(out.Containers, func(c paletteContainer) bool { return c.Host == "alpha" }) {
		t.Errorf("before a read: containers %+v, unavailable %v", out.Containers, out.Unavailable)
	}
	rig.get("/web/attention/hosts")
	before := eng.Lists()
	out := decodePalette(t, rig.get("/web/palette"))
	want := paletteContainer{Name: "shop-web", Stack: "shop", Host: "alpha", Href: "/hosts/" + id + "/containers/c1"}
	if !slices.Contains(out.Containers, want) || slices.Contains(out.Unavailable, "containers on alpha") {
		t.Errorf("after a read: containers %+v, unavailable %v", out.Containers, out.Unavailable)
	}
	if eng.Lists() != before {
		t.Error("the palette asked the host")
	}
}

func TestFleetReadsAHostOncePerRefresh(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", running("x"))
	rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	before := eng.Lists()
	rig.get("/web/dashboard")
	if n := eng.Lists() - before; n != 1 {
		t.Errorf("a refresh listed containers %d times", n)
	}
}

// A paired host's container problems come from a read a page made, never from
// the pill or the page render. The Attention page reads once when opened, and
// a read older than attentionHostFresh, or of an engine since replaced, is no
// read: the host is named as not read, never fine.
func TestRemoteContainerProblemsComeFromReadsPagesMade(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	ours := unhealthy("shop-db")
	ours.Stack = "shop"
	eng := hosttest.NewEngine("e", running("ok"), unhealthy("sick"), ours)
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	stacks := testutil.Stacks(t, "")
	useStacks(t, rig.handler, stacks)
	testutil.Create(t, stacks, "shop", "x = 1\n")
	testutil.OK(t, stacks.SetHost("shop", id))

	before := eng.Calls()
	page := rig.get("/attention").Body.String()
	if strings.Contains(page, "sick") || !strings.Contains(page, `hx-get="/web/attention/hosts" hx-trigger="load"`) || !strings.Contains(page, "Reading alpha") {
		t.Fatalf("before a read: %s", page)
	}
	if pill := rig.get("/web/attention/count").Body.String(); !strings.Contains(pill, `data-count="0"`) || eng.Calls() != before {
		t.Fatalf("the pill or the page asked the host, or counted it: %s", pill)
	}

	part := rig.get("/web/attention/hosts").Body.String()
	for _, want := range []string{"sick", "is unhealthy", "<i>on alpha</i>", `href="/hosts/` + id + `/containers/`, "db is unhealthy", "Other containers", `id="attention-count" hx-swap-oob="true">1<`} {
		if !strings.Contains(part, want) {
			t.Errorf("read: missing %q in %s", want, part)
		}
	}
	if strings.Contains(part, "nginx:1</i>") || strings.Contains(part, "<small>read ") {
		t.Errorf("the alert names the image or when it was read: %s", part)
	}
	if strings.Contains(part, "hx-get=") || strings.Contains(part, "not read") {
		t.Errorf("the answer asks again or names a read host: %s", part)
	}

	read := eng.Calls()
	if pill := rig.get("/web/attention/count").Body.String(); !strings.Contains(pill, `data-count="1"`) {
		t.Errorf("the pill does not count the stack's problem alone: %s", pill)
	}
	if page := rig.get("/attention").Body.String(); !strings.Contains(page, "sick") || strings.Contains(page, `hx-get="/web/attention/hosts`) {
		t.Errorf("a fresh read is read again on open: %s", page)
	}
	if eng.Calls() != read {
		t.Errorf("the pill or the page asked the host after it was read")
	}

	// Old reads are no reads.
	now := time.Now
	rig.handler.fleet.engines.now = func() time.Time { return now().Add(attentionHostFresh + time.Second) }
	page = rig.get("/attention").Body.String()
	if strings.Contains(page, "sick") || !strings.Contains(page, "Reading alpha") {
		t.Errorf("an old read is used: %s", page)
	}
	// The Dashboard reads the host again, and does not use the old read.
	listed := eng.Lists()
	if body := rig.get("/web/dashboard").Body.String(); eng.Lists() != listed+1 || !strings.Contains(body, "sick") {
		t.Errorf("the dashboard used an old read: %d lists, %s", eng.Lists()-listed, body)
	}
}

// A host Brine could not use, could not reach or could not read is its own
// item, never a container problem and never fine.
func TestHostAttentionTellsAHostFromItsContainers(t *testing.T) {
	t.Parallel()
	now := time.Now()
	desc := &agentapi.DescribeResponse{Engine: &agentapi.EngineInfo{Id: "docker:x"}}
	exited := engine.ContainerInfo{ID: "c2", Name: "shop-db", Stack: "shop", State: "exited", Status: "Exited (1) 1 minute ago"}
	in := attentionInput{
		Now:    now,
		Stacks: []*store.Stack{{ID: "shop", Name: "shop", Host: "h-ok"}},
		Hosts: []hosts.Host{
			{ID: "h-refused", Name: "refused", Connected: true, Refused: "On the engine Brine itself uses.", Description: desc},
			{ID: "h-off", Name: "off"},
			{ID: "h-old", Name: "old", Connected: true, Description: &agentapi.DescribeResponse{Engine: &agentapi.EngineInfo{Refused: "Docker 25 is too old"}}},
			{ID: "h-failed", Name: "failed", Connected: true, Description: desc},
			{ID: "h-unread", Name: "unread", Connected: true, Description: desc},
			{ID: "h-ok", Name: "ok", Connected: true, Description: desc},
		},
		HostContainers: map[string]hostContainers{
			"h-failed": {Failed: groupTimeout, FailedAt: now},
			"h-ok":     {Read: true, At: now, Rows: []engine.ContainerInfo{{ID: "c1", Name: "shop-web", Stack: "shop", State: "running"}, exited}},
		},
	}
	got := map[string]attentionItem{}
	for _, item := range hostAttention(in) {
		got[item.Title] = item
	}
	if it := got["refused"]; it.Kind != "Refused" || it.Sev != attentionErr || !strings.Contains(it.Reason, "On the engine Brine itself uses.") {
		t.Errorf("refused: %+v", it)
	}
	if it := got["old"]; it.Kind != "Engine unavailable" || it.Reason != "Docker 25 is too old." {
		t.Errorf("engine too old: %+v", it)
	}
	if it := got["off"]; it.Kind != "Not connected" {
		t.Errorf("disconnected: %+v", it)
	}
	if it := got["failed"]; it.Kind != "Containers not read" || it.Sev != attentionUnknown || !strings.Contains(it.Reason, "timed out") {
		t.Errorf("failed read: %+v", it)
	}
	if _, ok := got["unread"]; ok {
		t.Error("a host not read has an item")
	}
	if it := got["shop"]; it.Kind != "db crashed" || it.Meta != "on ok" || it.Since != "1 minute ago" || !strings.Contains(it.Reason, "shop-db: Exited (1)") || it.Href != "/stacks/h-ok/shop" || it.AtLabel != "" || !it.At.IsZero() {
		t.Errorf("stack on a paired host: %+v", it)
	}
	if len(got) != 5 {
		t.Errorf("items: %v", got)
	}
	names, reread := hostsNotRead(in, now)
	if strings.Join(names, ",") != "unread" || !reread {
		t.Errorf("not read: %v %v", names, reread)
	}
	if andWords([]string{"a", "b", "c"}) != "a, b and c" || andWords([]string{"a", "b"}) != "a and b" {
		t.Error("andWords")
	}
}

// A read is used only for the engine the host has now: an engine unknown when
// it was read, or unknown now, is not guessed to be the same.
func TestLastContainersNeedsTheSameKnownEngine(t *testing.T) {
	t.Parallel()
	e := newHostEngines(nil)
	host := func(engineID string) hosts.Host {
		h := hosts.Host{ID: "h"}
		if engineID != "" {
			h.Description = &agentapi.DescribeResponse{Engine: &agentapi.EngineInfo{Id: engineID}}
		}
		return h
	}
	for _, tc := range []struct {
		read, now string
		ok        bool
	}{{"docker:a", "docker:a", true}, {"docker:a", "docker:b", false}, {"", "docker:a", false}, {"docker:a", "", false}, {"", "", false}} {
		e.last[flightKey("h", kindContainers)] = &hostRead{val: []engine.ContainerInfo{running("x")}, at: time.Now(), engine: tc.read}
		if got := e.lastContainers(host(tc.now)).Read; got != tc.ok {
			t.Errorf("read on %q, now %q: used=%v", tc.read, tc.now, got)
		}
	}
}

// Revoking a host drops what Brine read of it, the failures too.
func TestRevokeForgetsAHostsReads(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("e", unhealthy("sick")))
	rig.get("/web/attention/hosts")
	e := rig.handler.fleet.engines
	e.mu.Lock()
	e.failed[flightKey(id, kindImages)] = readFailure{at: time.Now(), state: groupTimeout}
	_, read := e.last[flightKey(id, kindContainers)]
	e.mu.Unlock()
	if !read {
		t.Fatal("the read was not kept")
	}
	if w := rig.do("POST", "/hosts/"+id+"/revoke", rig.session, url.Values{"confirm": {"alpha"}}); w.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s", w.Code, w.Body)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, k := range inventoryKinds {
		if e.last[flightKey(id, k)] != nil {
			t.Errorf("%s read kept", k)
		}
		if _, ok := e.failed[flightKey(id, k)]; ok {
			t.Errorf("%s failure kept", k)
		}
	}
}

// A Dashboard opened again within a minute uses the reads it made, unless a
// read since failed; after a minute it reads again.
func TestDashboardReusesARecentRead(t *testing.T) {
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", running("x"))
	eng.AddImage(image("nginx:1", 1<<20))
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	before := eng.Lists()
	rig.get("/web/dashboard")
	rig.get("/web/dashboard")
	if n := eng.Lists() - before; n != 1 {
		t.Errorf("two opens within a minute listed containers %d times", n)
	}
	e := rig.handler.fleet.engines
	now := time.Now
	e.now = func() time.Time { return now().Add(attentionReread + time.Second) }
	rig.get("/web/dashboard")
	if n := eng.Lists() - before; n != 2 {
		t.Errorf("a minute later: %d lists", n)
	}
	// A read that failed since a good one is not hidden by it.
	e.mu.Lock()
	e.failed[flightKey(id, kindContainers)] = readFailure{at: e.now(), state: groupTimeout}
	e.mu.Unlock()
	rig.get("/web/dashboard")
	// The page does not wait for a host that failed, so the read may still run.
	for deadline := time.Now().Add(5 * time.Second); eng.Lists()-before < 3 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if n := eng.Lists() - before; n != 3 {
		t.Errorf("after a failure: %d lists", n)
	}
}

// A recent read of another engine, or of an engine not known then, is not
// reused.
func TestDashboardReuseNeedsTheSameKnownEngine(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", running("x"))
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	before := eng.Lists()
	rig.get("/web/dashboard")
	e := rig.handler.fleet.engines
	for i, other := range []string{"docker:replaced", ""} {
		e.mu.Lock()
		e.last[flightKey(id, kindContainers)].engine = other
		e.mu.Unlock()
		rig.get("/web/dashboard")
		if n := eng.Lists() - before; n != i+2 {
			t.Errorf("read of engine %q reused: %d lists", other, n)
		}
	}
}
