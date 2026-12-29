package web

import (
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

func networksRig(t *testing.T) (*groupsRig, *hosttest.Engine, string) {
	t.Helper()
	rig := newGroupsRig(t)
	stacks := testutil.Stacks(t, "")
	useStacks(t, rig.handler, stacks)
	eng := hosttest.NewEngine("ea")
	eng.SetResources(engine.ResourceInventory{AttachmentsComplete: true, Networks: []engine.NetworkResource{
		{ID: "n1", Name: "bridge", Driver: "bridge", Subnets: []string{"172.17.0.0/16"}, Fixed: "the engine's own"},
		{ID: "n2", Name: "busy", Driver: "bridge", Subnets: []string{"10.200.0.0/24"}, Containers: []string{"db"}, MadeByBrine: true},
		{ID: "n3", Name: "byhand", Driver: "bridge", Subnets: []string{"10.1.0.0/24"}, Containers: []string{}},
		{ID: "n4", Name: "ours", Driver: "bridge", Containers: []string{}, MadeByBrine: true},
	}})
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng, func(s *hosttest.Service) { s.Networks = true })
	enableDeploys(t, rig.handler, hosttest.Requests(rig.lab.Manager(), hostdeploy.NewStore(t.TempDir())), false)
	return rig, eng, id
}

func TestMakeNetwork(t *testing.T) {
	t.Parallel()
	rig, eng, id := networksRig(t)
	post := func(values ...string) (body string, made bool) {
		t.Helper()
		form := url.Values{"host": {id}}
		for i := 0; i < len(values); i += 2 {
			form.Set(values[i], values[i+1])
		}
		w := rig.post("/web/networks", form)
		return w.Body.String(), w.Header().Get("HX-Trigger") == "brine-network-made"
	}
	for _, c := range []struct {
		want   string
		values []string
	}{
		{"is not one the engine keeps", []string{"name", "podman"}},
		{"already has a network byhand", []string{"name", "byhand"}},
		{"overlaps network byhand (10.1.0.0/24)", []string{"name", "x", "subnet", "10.1.0.0/16"}},
		{"overlaps the host&#39;s route 192.168.1.0/24 on eth0", []string{"name", "x", "subnet", "192.168.1.128/25"}},
		{"a subnet is an IPv4 network", []string{"name", "x", "subnet", "10.9.0.1/24"}},
		{"the gateway is an address inside", []string{"name", "x", "subnet", "10.9.0.0/24", "gateway", "10.8.0.1"}},
		{"a gateway needs a subnet", []string{"name", "x", "gateway", "10.8.0.1"}},
	} {
		if body, made := post(c.values...); made || !strings.Contains(body, c.want) {
			t.Errorf("%v: made %v: %s", c.values, made, body)
		}
	}
	if w := rig.post("/settings/general/network-range", url.Values{"range": {"10.200.0.0/16"}}); !strings.Contains(w.Body.String(), "Saved") {
		t.Fatal(w.Body.String())
	}
	if body, made := post("name", "shared"); !made {
		t.Fatal(body)
	}
	// The first /24 of the range is taken by "busy".
	inv := eng.ReadResourceInventory(t.Context())
	if got := inv.Networks[len(inv.Networks)-1]; got.Name != "shared" || len(got.Subnets) != 1 || got.Subnets[0] != "10.200.1.0/24" {
		t.Errorf("made %+v", got)
	}
}

func TestRemoveNetwork(t *testing.T) {
	t.Parallel()
	rig, eng, id := networksRig(t)
	page := rig.get("/web/host-groups/" + id + "?kind=resources&list=networks").Body.String()
	for name, offered := range map[string]bool{"bridge": false, "busy": false, "byhand": true, "ours": true} {
		if got := strings.Contains(page, `aria-label="Remove network `+name+`"`); got != offered {
			t.Errorf("%s offered: %v", name, got)
		}
	}
	remove := func(network, name, confirm string) string {
		t.Helper()
		return rig.post("/web/networks/remove", url.Values{"host": {id}, "id": {network}, "name": {name}, "confirm": {confirm}}).Body.String()
	}
	for _, c := range []struct{ id, name, confirm, want string }{
		{"n1", "bridge", "bridge", "the engine&#39;s own"},
		{"n2", "busy", "", "in use by db"},
		{"n3", "byhand", "", "its name has to be typed"},
		{"n3", "other", "other", "no longer on the host"},
	} {
		if body := remove(c.id, c.name, c.confirm); !strings.Contains(body, c.want) {
			t.Errorf("%s: %s", c.name, body)
		}
	}
	remove("n3", "byhand", "byhand")
	remove("n4", "ours", "")
	if left := eng.ReadResourceInventory(t.Context()).Networks; len(left) != 2 {
		t.Errorf("left %+v", left)
	}
}

// Which containers are attached must be known before anything is removed.
func TestRemoveNetworkUnknownAttachments(t *testing.T) {
	t.Parallel()
	rig, eng, id := networksRig(t)
	inv := eng.ReadResourceInventory(t.Context())
	inv.AttachmentsComplete = false
	eng.SetResources(inv)
	body := rig.post("/web/networks/remove", url.Values{"host": {id}, "id": {"n4"}, "name": {"ours"}}).Body.String()
	if !strings.Contains(body, "attached is not known") || len(eng.ReadResourceInventory(t.Context()).Networks) != 4 {
		t.Error(body)
	}
}

func TestNetworksOfAReadOnlyAgent(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	stacks := testutil.Stacks(t, "")
	useStacks(t, rig.handler, stacks)
	enableDeploys(t, rig.handler, hosttest.Requests(rig.lab.Manager(), hostdeploy.NewStore(t.TempDir())), false)
	reads, _ := rig.pair("reads", agentapi.Access_ACCESS_READ_ONLY, hosttest.NewEngine("er"), func(s *hosttest.Service) { s.Networks = true })
	w := rig.post("/web/networks", url.Values{"host": {reads}, "name": {"x"}})
	if !strings.Contains(w.Body.String(), "read-only") || w.Header().Get("HX-Trigger") != "" {
		t.Error(w.Body.String())
	}
}

func TestNetworksNeedSignInAndCSRF(t *testing.T) {
	t.Parallel()
	rig, eng, id := networksRig(t)
	form := url.Values{"host": {id}, "id": {"n4"}, "name": {"ours"}}
	noCSRF := map[string]string{"Cookie": rig.session["Cookie"]}
	for _, path := range []string{"/web/networks", "/web/networks/remove", "/settings/general/network-range"} {
		for _, headers := range []map[string]string{nil, noCSRF} {
			if w := rig.do("POST", path, headers, form); w.Code < 300 {
				t.Errorf("%s with %v: %d", path, headers, w.Code)
			}
		}
	}
	if w := rig.do("GET", "/web/networks/new", nil, nil); w.Code < 300 {
		t.Errorf("signed out form: %d", w.Code)
	}
	if n := len(eng.ReadResourceInventory(t.Context()).Networks); n != 4 {
		t.Errorf("%d networks", n)
	}
}

// Engines take names that no stack can have.
func TestANetworkMayHaveANameNoStackCan(t *testing.T) {
	t.Parallel()
	rig, _, id := networksRig(t)
	for _, name := range []string{"proxy.internal", "Frontend"} {
		w := rig.post("/web/networks", url.Values{"host": {id}, "name": {name}, "subnet": {""}})
		if w.Header().Get("HX-Trigger") != "brine-network-made" {
			t.Errorf("%s was not made: %s", name, w.Body)
		}
	}
}

// A paired host's networks of an earlier read offer no removal.
func TestNetworksOutOfDateOfferNoRemoval(t *testing.T) {
	t.Parallel()
	rig, eng, id := networksRig(t)
	get := func() string {
		return rig.get("/web/host-groups/" + id + "?kind=resources&list=networks").Body.String()
	}
	const offer = `hx-post="/web/networks/remove"`
	if body := get(); !strings.Contains(body, offer) {
		t.Fatalf("read: %s", body)
	}
	eng.SetDown(true)
	if body := get(); !strings.Contains(body, `data-host-state="stale"`) || !strings.Contains(body, "byhand") || strings.Contains(body, offer) {
		t.Errorf("out of date: %s", body)
	}
}
