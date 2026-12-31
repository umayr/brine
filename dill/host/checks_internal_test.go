package host

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/takeover"
)

func listening(protocol string, port int, ips ...string) visibility {
	v := visibility{seen: true}
	for _, ip := range ips {
		v.listeners = append(v.listeners, listener{ip: net.ParseIP(ip), port: port, protocol: protocol})
	}
	return v
}

func heldPort(container, ip, protocol string) orchestrator.PublishedPort {
	return orchestrator.PublishedPort{Container: container, HostIP: ip, Port: 8080, Protocol: protocol}
}

func TestPortCheck(t *testing.T) {
	t.Parallel()
	any8080 := wanted{service: "web", port: 8080, proto: "tcp"}
	udp := wanted{service: "web", port: 8080, proto: "udp"}
	v4 := wanted{service: "web", ip: "0.0.0.0", port: 8080, proto: "tcp"}
	local := wanted{service: "web", ip: "127.0.0.1", port: 8080, proto: "tcp"}
	replaces := func(names ...string) replacedContainers {
		r := replacedContainers{names: map[string]bool{}, hostNetwork: map[string]bool{}}
		for _, name := range names {
			r.names[name] = true
		}
		return r
	}
	hostMode := replaces("old")
	hostMode.hostNetwork["old"] = true
	for name, test := range map[string]struct {
		want      wanted
		replaced  replacedContainers
		published []orchestrator.PublishedPort
		sight     visibility
		others    []string
		status    CheckStatus
	}{
		"free":                  {any8080, replaces(), nil, listening("tcp", 80, "0.0.0.0"), nil, CheckPass},
		"not visible":           {any8080, replaces(), nil, visibility{}, nil, CheckUnknown},
		"another container":     {any8080, replaces(), []orchestrator.PublishedPort{heldPort("other", "0.0.0.0", "tcp")}, visibility{}, nil, CheckFail},
		"another address":       {local, replaces(), []orchestrator.PublishedPort{heldPort("other", "10.0.0.1", "tcp")}, visibility{}, nil, CheckUnknown},
		"another protocol":      {udp, replaces(), []orchestrator.PublishedPort{heldPort("other", "0.0.0.0", "tcp")}, visibility{}, nil, CheckUnknown},
		"udp container":         {udp, replaces(), []orchestrator.PublishedPort{heldPort("other", "0.0.0.0", "udp")}, visibility{}, nil, CheckFail},
		"process":               {any8080, replaces(), nil, listening("tcp", 8080, "0.0.0.0"), nil, CheckFail},
		"udp socket":            {udp, replaces(), nil, listening("udp", 8080, "0.0.0.0"), nil, CheckUnknown},
		"IPv6 for both":         {any8080, replaces(), nil, listening("tcp", 8080, "::"), nil, CheckUnknown},
		"IPv6 for IPv4":         {v4, replaces(), nil, listening("tcp", 8080, "::1"), nil, CheckPass},
		"loopback of another":   {local, replaces(), nil, listening("tcp", 8080, "10.0.0.1"), nil, CheckPass},
		"own proxy":             {any8080, replaces(), []orchestrator.PublishedPort{heldPort("mine", "0.0.0.0", "tcp"), heldPort("mine", "::", "tcp")}, listening("tcp", 8080, "0.0.0.0", "::"), nil, CheckPass},
		"replaced proxy":        {any8080, replaces("old"), []orchestrator.PublishedPort{heldPort("old", "", "tcp")}, listening("tcp", 8080, "::"), nil, CheckPass},
		"beside own proxy":      {any8080, replaces(), []orchestrator.PublishedPort{heldPort("mine", "127.0.0.1", "tcp")}, listening("tcp", 8080, "127.0.0.1", "10.0.0.1"), nil, CheckFail},
		"replaced host network": {any8080, hostMode, nil, listening("tcp", 8080, "0.0.0.0"), nil, CheckUnknown},
		"two services":          {any8080, replaces(), nil, listening("tcp", 80, "0.0.0.0"), []string{"api"}, CheckUnknown},
	} {
		got := portCheck(test.want, "mine", test.replaced, test.published, test.sight, test.others)
		if got.Status != test.status {
			t.Errorf("%s: %s (%s), want %s", name, got.Status, got.Detail, test.status)
		}
	}
}

// The engine holds a published port with a listener of its own, which must not
// stop the service that publishes it from being updated.
func TestPortChecksOfAnUpdateLeaveOutItsOwnProxy(t *testing.T) {
	t.Parallel()
	cfg := &config.DillConfig{Services: map[string]*config.Service{
		"web": {Ports: []json.RawMessage{json.RawMessage(`{"target":80,"published":8080}`)}},
	}}
	found := observed{
		published: []orchestrator.PublishedPort{heldPort("demo_web", "0.0.0.0", "tcp"), heldPort("demo_web", "::", "tcp")},
		sight:     listening("tcp", 8080, "0.0.0.0", "::"),
	}
	for _, verb := range []Verb{VerbRecreate, VerbRestart} {
		got := portChecks(cfg, "demo", []Change{{Resource: Resource{Kind: Container, Name: "demo_web", Service: "web"}, Verb: verb}}, found)
		if len(got) != 1 || got[0].Status != CheckPass {
			t.Fatal(verb, got)
		}
	}
	if got := portChecks(cfg, "demo", []Change{{Resource: Resource{Kind: Container, Name: "demo_web", Service: "web"}, Verb: VerbNone}}, found); len(got) != 0 {
		t.Fatal("an unchanged service is not checked:", got)
	}
}

func TestReadListeners(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	header := "  sl  local_address rem_address   st\n"
	for name, body := range map[string]string{
		"tcp":  header + "   0: 0100007F:1F90 00000000:0000 0A\n   1: 0100007F:1F91 0100007F:9999 01\n",
		"tcp6": header + "   0: 00000000000000000000000000000000:0050 00000000000000000000000000000000:0000 0A\n",
		"udp":  header + "   0: 00000000:0035 00000000:0000 07\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := readListeners(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"tcp 127.0.0.1:8080", "tcp [::]:80", "udp 0.0.0.0:53"}
	if len(got) != len(want) {
		t.Fatal(got)
	}
	for i, l := range got {
		text := l.protocol + " " + net.JoinHostPort(l.ip.String(), map[int]string{8080: "8080", 80: "80", 53: "53"}[l.port])
		if text != want[i] {
			t.Error(text, want[i])
		}
	}
}

func TestSameHost(t *testing.T) {
	t.Parallel()
	if !orchestrator.SameHost("linux", "a", "6", "a", "6", false) {
		t.Fatal("the same host")
	}
	for name, same := range map[string]bool{
		"mac":           orchestrator.SameHost("darwin", "a", "6", "a", "6", false),
		"other name":    orchestrator.SameHost("linux", "b", "6", "a", "6", false),
		"other kernel":  orchestrator.SameHost("linux", "a", "7", "a", "6", false),
		"in container":  orchestrator.SameHost("linux", "a", "6", "a", "6", true),
		"nothing known": orchestrator.SameHost("linux", "", "", "", "", false),
	} {
		if same {
			t.Error(name)
		}
	}
}

func TestBindSourceCheck(t *testing.T) {
	t.Parallel()
	resolved := func() string {
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return dir
	}
	root, bindRoot, elsewhere := resolved(), resolved(), resolved()
	write := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "conf", "app"))
	write(filepath.Join(bindRoot, "conf")) // a file where the project has a folder
	write(filepath.Join(bindRoot, "there"))
	write(filepath.Join(elsewhere, "there"))
	if err := os.Symlink(filepath.Join(elsewhere, "gone"), filepath.Join(bindRoot, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(bindRoot, "made"), 0o700); err != nil {
		t.Fatal(err)
	}
	paths := bindPaths{root: root, bindRoot: bindRoot, ship: &shipPlan{files: []shipFile{{rel: "new/file"}}, folders: []shipFolder{{rel: "data"}, {rel: "made"}}}}
	for source, want := range map[string]CheckStatus{
		filepath.Join(bindRoot, "there"):           CheckPass,
		filepath.Join(bindRoot, "missing"):         CheckFail,
		filepath.Join(bindRoot, "there", "below"):  CheckFail,
		filepath.Join(bindRoot, "conf"):            CheckFail,
		filepath.Join(bindRoot, "data"):            CheckUnknown, // an empty folder to be made
		filepath.Join(bindRoot, "made"):            CheckPass,
		filepath.Join(bindRoot, "new"):             CheckPass,
		filepath.Join(bindRoot, "link"):            CheckUnknown,
		filepath.Join(bindRoot, "link", "below"):   CheckUnknown,
		filepath.Join(elsewhere, "there"):          CheckUnknown,
		filepath.Join(elsewhere, "missing"):        CheckUnknown,
		filepath.Join(root, "conf", "app"):         CheckUnknown,
		filepath.Join(bindRoot, "..", "also-gone"): CheckUnknown,
	} {
		if got, text, _ := paths.check(source); got != want {
			t.Errorf("%s: %s (%s), want %s", source, got, text, want)
		}
	}
	// Without BindRoot relative sources resolve against Root.
	paths = bindPaths{root: root}
	if got, _, _ := paths.check(filepath.Join(root, "missing")); got != CheckFail {
		t.Error("missing under Root:", got)
	}
}

func TestCheckFailureNamesWhatFailed(t *testing.T) {
	t.Parallel()
	checks := []Check{
		{ID: CheckPort, Status: CheckPass, Resource: Resource{Kind: Port, Name: "0.0.0.0:80/tcp", Service: "web"}},
		{ID: CheckBindSource, Status: CheckUnknown, Resource: Resource{Kind: Bind, Name: "/x"}},
		{ID: CheckPort, Status: CheckDeferred, Resource: Resource{Kind: Port, Name: "0.0.0.0:81/tcp"}},
	}
	if checkFailure(checks) != nil {
		t.Fatal("only a fail declines")
	}
	checks = append(checks, Check{ID: CheckPort, Status: CheckFail, Detail: "taken", Resource: Resource{Kind: Port, Name: "0.0.0.0:82/tcp", Service: "web"}})
	failure := checkFailure(checks)
	if failure.Reason != ReasonCheckFailed || len(failure.Checks) != 1 ||
		failure.Detail != "port.available port 0.0.0.0:82/tcp (service web): taken" {
		t.Fatal(failure.Reason, failure.Detail, failure.Checks)
	}
}

// The data check warns of what writes the data of a service that is started,
// and refuses nothing.
func TestDataChecks(t *testing.T) {
	t.Parallel()
	starts := []Change{{Verb: VerbCreate, Resource: Resource{Kind: Container, Name: "new-db", Service: "db"}},
		{Verb: VerbNone, Resource: Resource{Kind: Container, Name: "new-web", Service: "web"}}}
	got := dataChecks(starts, []takeover.Writer{
		{Name: "old-db-1", Project: "old", Service: "db", For: "db", Volume: "old_data", Running: true},
		{Name: "backup", For: "db", Folder: "/srv/old"},
		{Name: "systemd-db", Unit: "db.service", For: "db", Volume: "old_data", Running: true},
		{Name: "old-web-1", For: "web", Volume: "old_data", Running: true},
		{For: "db", Volume: "shop_data", Unread: "shop_data"},
		{Name: "films-1", For: "db", Folder: "/srv/media", Unread: "films", Running: true},
	})
	if len(got) != 5 {
		t.Fatalf("checks = %#v", got)
	}
	for i, want := range []struct{ name, detail, remedy string }{
		{"old_data", "of Compose project old, service db, is running", "unless both are meant to share it"},
		{"/srv/old", "restart policy always", "change its restart policy"},
		{"old_data", "of systemd unit db.service is running", "stop that unit"},
		{"shop_data", "volume shop_data cannot be read, so whether a container", "volume's driver"},
		{"/srv/media", "films-1 writes volume films, which cannot be read, so whether that is folder /srv/media is not known", "volume's driver"},
	} {
		c := got[i]
		if c.ID != CheckData || c.Status != CheckUnknown || c.Resource.Name != want.name ||
			!strings.Contains(c.Detail, want.detail) || !strings.Contains(c.Remedy, want.remedy) {
			t.Errorf("check %d = %#v", i, c)
		}
	}
}
