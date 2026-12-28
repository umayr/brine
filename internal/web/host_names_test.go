package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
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
	if code, body := join(own); own != "local" && code != http.StatusBadRequest {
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

// Brine's own host is "local" until its engine says what the machine is called;
// that is saved and stays, whatever the engine says later.
func TestOwnHostNameIsSavedOnce(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "host-name.json")
	name := &ownName{path: path}
	if got := name.first(""); got != "local" || name.saved() != "" {
		t.Fatalf("with no name reported: %q, saved %q", got, name.saved())
	}
	if got := name.first("Mac mini (2)"); got != "Mac-mini-2" {
		t.Fatalf("a name that does not fit an address: %q", got)
	}
	again := &ownName{path: path}
	if got := again.first("renamed-machine"); got != "Mac-mini-2" {
		t.Errorf("after a restart and a new machine name: %q", got)
	}

	// A file that cannot be read is not written over.
	testutil.Write(t, path, "{damaged")
	damaged := &ownName{path: path}
	if got := damaged.first("other"); got != "local" {
		t.Errorf("with a damaged file: %q", got)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "{damaged" {
		t.Errorf("the damaged file was changed: %q %v", data, err)
	}
}

func TestHostsAreFoundByTheirNames(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, true)
	rig.handler.ownName.first("nas")
	rig.handler.fleet = rig.handler.hosts.newHostsAccess(listedDirectory{{ID: "h1", Name: "Media"}}, &fakePairing{})
	for name, want := range map[string]string{"local": "local", "LOCAL": "local", "Nas": "local", "media": "h1", "other": ""} {
		id, ok := rig.handler.HostNamed(context.Background(), name)
		if id != want || ok != (want != "") {
			t.Errorf("%q names %q %v, want %q", name, id, ok, want)
		}
	}
}

func TestRenamingAHost(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, true)
	fake := &fakePairing{}
	rig.handler.fleet = rig.handler.hosts.newHostsAccess(listedDirectory{{ID: "h1", Name: "media"}, {ID: "h2", Name: "edge"}}, fake)
	enableDeploys(t, rig.handler, hosttest.Requests(failingLocal{&atomic.Int32{}}, hostdeploy.NewStore(t.TempDir())), true)
	session := rig.session()
	rename := func(id string, header map[string]string, name string) *httptest.ResponseRecorder {
		return rig.do("POST", "/hosts/"+id+"/name", header, url.Values{"name": {name}})
	}

	// What each role may do is checked for every route in internal/server.
	for _, id := range []string{"h1", "local"} {
		for who, c := range map[string]struct {
			header map[string]string
			code   int
		}{
			"anonymous": {nil, http.StatusUnauthorized},
			"no CSRF":   {map[string]string{"Cookie": session["Cookie"]}, http.StatusForbidden},
			"API token": {hostsBearer(), http.StatusForbidden},
		} {
			if w := rename(id, c.header, "taken-over"); w.Code != c.code {
				t.Errorf("%s renaming %s: %d", who, id, w.Code)
			}
		}
	}
	if len(fake.renamed) != 0 || rig.handler.ownName.saved() != "" {
		t.Fatalf("a refused request renamed: %v %q", fake.renamed, rig.handler.ownName.saved())
	}

	for id, name := range map[string]string{"h1": "EDGE", "h2": "local", "local": "Media"} {
		if w := rename(id, session, name); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Nothing was changed.") {
			t.Errorf("%s taking %q: %d", id, name, w.Code)
		}
	}
	if w := rename("h1", session, "two words"); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "letters, digits") {
		t.Errorf("a name that does not fit an address: %d", w.Code)
	}
	if w := rename("gone", session, "free"); w.Code != http.StatusNotFound {
		t.Errorf("an unknown host: %d", w.Code)
	}
	if len(fake.renamed) != 0 {
		t.Fatalf("a refused name was saved: %v", fake.renamed)
	}

	if w := rename("h1", session, "Media"); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/hosts/h1?saved=name" || !slices.Equal(fake.renamed, []string{"h1 Media"}) {
		t.Errorf("its own name in other letters: %d %v", w.Code, fake.renamed)
	}
	if w := rename("local", session, "attic"); w.Code != http.StatusSeeOther || rig.handler.ownName.saved() != "attic" {
		t.Errorf("Brine's own host: %d %q", w.Code, rig.handler.ownName.saved())
	}
	if body := rig.do("GET", "/hosts/local", session, nil).Body.String(); !strings.Contains(body, "<bdi>attic</bdi>") {
		t.Error("the new name is not shown at once")
	}

	// The dialog that changes a host names it by its ID, and the command keeps its name.
	form := url.Values{"host": {"h2"}, "access": {"deploy"}, "engine": {"docker"}, "brine_url": {"https://brine.example.test"}}
	if w := rig.do("POST", "/hosts/join", session, form); w.Code != http.StatusOK || !fake.req.Replace || fake.req.Name != "edge" {
		t.Errorf("changing a host: %d %+v", w.Code, fake.req)
	}
	form.Set("host", "gone")
	if w := rig.do("POST", "/hosts/join", session, form); w.Code != http.StatusNotFound {
		t.Errorf("changing an unknown host: %d", w.Code)
	}
}

// The settings of a host are on its page, for an owner's browser session alone.
func TestHostSettings(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, true)
	rig.handler.fleet = rig.handler.hosts.newHostsAccess(listedDirectory{{ID: "h1", Name: "media"}}, &fakePairing{})
	session := rig.session()
	page := func(path string, header map[string]string) string {
		w := rig.do("GET", path, header, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d", path, w.Code)
		}
		return w.Body.String()
	}

	own := page("/hosts/local", session)
	for _, want := range []string{`action="/hosts/local/name"`, `action="/settings/switches/console"`} {
		if !strings.Contains(own, want) {
			t.Errorf("Brine's own host lacks %q", want)
		}
	}
	// What a host that has not said cannot be taken for "off".
	paired := page("/hosts/h1", session)
	for _, want := range []string{`action="/hosts/h1/name"`, "data-host-open", "<span>Unknown</span>"} {
		if !strings.Contains(paired, want) {
			t.Errorf("a paired host lacks %q", want)
		}
	}
	if strings.Contains(paired, "/settings/switches/console") || strings.Contains(paired, "Not allowed") {
		t.Error("a paired host shows Brine's own console, or an unknown one as off")
	}
	for _, path := range []string{"/hosts/local", "/hosts/h1"} {
		for _, refused := range []string{"/name\"", "/settings/switches/", "data-host-open"} {
			if body := page(path, hostsBearer()); strings.Contains(body, refused) {
				t.Errorf("%s shows an API token %q", path, refused)
			}
		}
	}
	// The agent's version is in its settings alone, and unknown where unsaid.
	if !strings.Contains(paired, "data-host-version>Unknown<") || strings.Contains(paired, "<dt>Agent</dt>") {
		t.Error("the agent's version is not in Settings alone")
	}
	if strings.Contains(own, `id="host-agent"`) {
		t.Error("Brine's own host shows an agent to upgrade")
	}
	// The limits show on a host that Brine deploys to.
	enableDeploys(t, rig.handler, hosttest.Requests(failingLocal{&atomic.Int32{}}, hostdeploy.NewStore(t.TempDir())), true)
	rig.handler.Deploys.Requests.Limits = &hostdeploy.LimitStore{Dir: t.TempDir()}
	for _, path := range []string{"/hosts/local", "/hosts/h1"} {
		if body := page(path, session); !strings.Contains(body, "Memory off · Processes off · Logs off · Free disk 2 GiB") {
			t.Errorf("%s does not say its limits", path)
		}
	}
	if strings.Contains(page("/settings/general", session), "switch-console") {
		t.Error("the console is still in Settings")
	}
}
