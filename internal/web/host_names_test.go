package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hosts"
)

func TestHostsWithOneNameStayApart(t *testing.T) {
	t.Parallel()
	now := time.Now()
	got := pairedNames("nas", []hosts.Host{
		{ID: "c", Name: "Edge", PairedAt: now.Add(2 * time.Hour)},
		{ID: "a", Name: "NAS", PairedAt: now},
		{ID: "b", Name: "edge", PairedAt: now.Add(time.Hour)},
		{ID: "d", PairedAt: now},
		{ID: "e", Name: "edge-2", PairedAt: now.Add(3 * time.Hour)},
		{ID: "f", Name: "local", PairedAt: now},
		{ID: "g", Name: "old name", PairedAt: now},
	})
	for id, want := range map[string]string{"a": "NAS-2", "b": "edge", "c": "Edge-3", "d": "d", "e": "edge-2", "f": "local-2", "g": "old-name"} {
		if got[id] != want {
			t.Errorf("%s is called %q, want %q", id, got[id], want)
		}
	}
}

func TestPairingRefusesATakenName(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, true)
	fake := &fakePairing{}
	rig.handler.fleet = rig.handler.hosts.newHostsAccess(listedDirectory{{ID: "h1", Name: "media"}}, fake)
	session := rig.session()
	join := func(name string) (int, string) {
		w := rig.do("POST", "/hosts/join", session, url.Values{"name": {name}, "access": {"read-only"}, "engine": {"docker"}, "brine_url": {"https://brine.example.test"}})
		return w.Code, w.Body.String()
	}
	own := rig.handler.machineName(context.Background())
	for name, why := range map[string]string{"MEDIA": "Choose another name", "Local": "Brine&#39;s own host", "a b": "letters, digits"} {
		code, body := join(name)
		if code != http.StatusBadRequest || !strings.Contains(strings.ReplaceAll(body, "'", "&#39;"), why) {
			t.Errorf("%q: %d %s", name, code, body)
		}
	}
	if code, body := join(own); own != thisHost && code != http.StatusBadRequest {
		t.Errorf("Brine's own host's name %q: %d %s", own, code, body)
	}
	if fake.req.Name != "" {
		t.Fatalf("a refused name reached the pairing service: %q", fake.req.Name)
	}
	if code, body := join("edge"); code != http.StatusOK || fake.req.Name != "edge" {
		t.Fatalf("a free name: %d %s", code, body)
	}
}

func TestTwoHostsWithOneNameBothSaySo(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, true)
	rig.handler.fleet = rig.handler.hosts.newHostsAccess(listedDirectory{
		{ID: "h1", Name: "media", PairedAt: time.Now()},
		{ID: "h2", Name: "Media", PairedAt: time.Now().Add(time.Second)},
		{ID: "h3", Name: "edge"},
	}, &fakePairing{})
	for _, id := range []string{"h1", "h2"} {
		if body := rig.do("GET", "/hosts/"+id, hostsBearer(), nil).Body.String(); !strings.Contains(body, "Two hosts are called") {
			t.Errorf("%s does not say its name is used twice", id)
		}
	}
	if body := rig.do("GET", "/hosts/h3", hostsBearer(), nil).Body.String(); strings.Contains(body, "Two hosts are called") {
		t.Error("a host with a name of its own says it is used twice")
	}
	list := rig.do("GET", "/hosts", hostsBearer(), nil).Body.String()
	if n := strings.Count(list, "Two hosts are called"); n != 2 {
		t.Errorf("the list says it %d times", n)
	}
}

// listedDirectory is paired hosts that are not connected.
type listedDirectory []hosts.Host

func (d listedDirectory) List() []hosts.Host { return d }

func (d listedDirectory) Get(id string) (hosts.Host, bool) {
	for _, host := range d {
		if host.ID == id {
			return host, true
		}
	}
	return hosts.Host{}, false
}

func (d listedDirectory) Client(string) (agentapi.HostServiceClient, error) {
	return nil, hosts.ErrNotConnected
}
