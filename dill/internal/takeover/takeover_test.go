package takeover_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
	"github.com/umayr/brine/dill/internal/takeover"
)

type engine struct {
	enginetest.Empty
	containers []orchestrator.HostContainer
	published  []orchestrator.PublishedPort
	removed    []string
	volumes    map[string]*orchestrator.VolumeInfo
}

func (e *engine) InspectVolume(_ context.Context, name string) (*orchestrator.VolumeInfo, error) {
	return e.volumes[name], nil
}

func (e *engine) ListHostContainers(context.Context) ([]orchestrator.HostContainer, error) {
	return e.containers, nil
}

func (e *engine) ListPublishedPorts(context.Context) ([]orchestrator.PublishedPort, error) {
	return e.published, nil
}

func (e *engine) find(ref string) *orchestrator.HostContainer {
	for i := range e.containers {
		if c := &e.containers[i]; c.ID == ref || c.Name == ref {
			return c
		}
	}
	return nil
}

func (e *engine) InspectConfig(_ context.Context, ref string) (*orchestrator.LiveConfig, error) {
	c := e.find(ref)
	if c == nil {
		return nil, orchestrator.ErrNotFound
	}
	return &orchestrator.LiveConfig{ID: c.ID}, nil
}

func (e *engine) ServiceStatus(_ context.Context, ref string) (*orchestrator.ContainerStatus, error) {
	state := "exited"
	if e.find(ref).Running {
		state = "running"
	}
	return &orchestrator.ContainerStatus{State: state}, nil
}

func (e *engine) RemoveService(_ context.Context, id string) error {
	e.removed = append(e.removed, id)
	e.containers = slices.DeleteFunc(e.containers, func(c orchestrator.HostContainer) bool { return c.ID == id })
	return nil
}

// compose is a running container as Compose would have made it.
func compose(id, project, service, image string) orchestrator.HostContainer {
	return orchestrator.HostContainer{ID: id, Name: project + "-" + service + "-1", Image: image, Running: true,
		Restart: "unless-stopped", StopTimeout: 10 * time.Second,
		StartedAt: time.Unix(int64(len(id)), 0),
		Labels:    map[string]string{"com.docker.compose.project": project, "com.docker.compose.service": service}}
}

func raw(s string) []json.RawMessage { return []json.RawMessage{json.RawMessage(s)} }

// held is a Compose container under the name the recipe gives its service.
func held(id, service string) orchestrator.HostContainer {
	c := compose(id, "shop", service, "example.test/"+service+":1")
	c.Name = map[string]string{"web": "shop_web", "db": "shop-db"}[service]
	return c
}

// shop is a recipe of a web server on port 8080 and a database with a volume.
func shop() *config.DillConfig {
	declared := map[string]config.VolumeDeclaration{"data": {Ownership: config.VolumeExternal, Name: "shop_data"}}
	return &config.DillConfig{Services: map[string]*config.Service{
		"web": {Image: "example.test/web:2", DependsOn: []string{"db"}, Ports: raw(`{"target":80,"published":8080,"protocol":"tcp"}`)},
		"db": {ContainerName: "shop-db", Image: "example.test/db:2", DeclaredVolumes: declared,
			Mounts: raw(`{"type":"volume","volume":"data","target":"/var/lib/db"}`)},
	}}
}

func find(t *testing.T, e *engine, change func(*takeover.Scope)) []takeover.Container {
	t.Helper()
	scope := takeover.Scope{Stack: "shop", Config: shop()}
	if change != nil {
		change(&scope)
	}
	found, err := takeover.Find(context.Background(), e, scope)
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// media is shop with a database of its own image and folders for the web server.
func media() *config.DillConfig {
	cfg := shop()
	cfg.Services["db"].Image = "postgres:17"
	cfg.Services["web"].Mounts = append(raw(`{"type":"bind","source":"/srv/shop/config","target":"/config"}`),
		raw(`{"type":"bind","source":"/srv/media","target":"/media"}`)...)
	return cfg
}

func bind(source string) config.VolumeMount {
	return config.VolumeMount{Type: "bind", Source: source, Target: "/in" + source}
}

func volume(name string) config.VolumeMount {
	return config.VolumeMount{Type: "volume", Source: name, Target: "/x"}
}

// run is a container started by hand.
func run(image string, mounts ...config.VolumeMount) orchestrator.HostContainer {
	return orchestrator.HostContainer{ID: "o", Name: "other", Image: image, Running: true, Restart: "no", Mounts: mounts}
}

// at is a mount of a volume or folder at a path in the container.
func at(kind, source, target string) config.VolumeMount {
	return config.VolumeMount{Type: kind, Source: source, Target: target}
}

// deployed adds the stack's own containers.
func deployed(c orchestrator.HostContainer) []orchestrator.HostContainer {
	out := []orchestrator.HostContainer{c}
	for _, service := range []string{"web", "db"} {
		out = append(out, orchestrator.HostContainer{ID: service, Name: "own-" + service,
			Labels: map[string]string{"dill.stack": "shop", "dill.service": service}})
	}
	return out
}

// What holds a service that is to be created, what is only said to write its
// data, and what is left alone.
func TestFindAndWriters(t *testing.T) {
	composed := func(c orchestrator.HostContainer, project, service string) orchestrator.HostContainer {
		c.Labels = map[string]string{"com.docker.compose.project": project, "com.docker.compose.service": service}
		return c
	}
	with := func(c orchestrator.HostContainer, change func(*orchestrator.HostContainer)) orchestrator.HostContainer {
		change(&c)
		return c
	}
	port := []orchestrator.PublishedPort{{Port: 8080, Protocol: "tcp"}}
	stopped := func(restart string) func(*orchestrator.HostContainer) {
		return func(c *orchestrator.HostContainer) { c.Running, c.Restart = false, restart }
	}
	socket := bind("/var/run/docker.sock")
	for name, test := range map[string]struct {
		c             orchestrator.HostContainer
		publishes     bool
		held, written string // the services
	}{
		"the service's name":               {c: with(run("anything"), func(c *orchestrator.HostContainer) { c.Name = "shop-db"; stopped("no")(c) }), held: "db"},
		"a name and an image alone":        {c: composed(run("example.test/web:1"), "shop", "web")},
		"the same service and port":        {c: composed(run("example.test/proxy"), "old", "web"), publishes: true, held: "web"},
		"the same image and port":          {c: run("example.test/web:1"), publishes: true, held: "web"},
		"a port alone":                     {c: run("example.test/proxy"), publishes: true},
		"the same image on the volume":     {c: run("docker.io/library/postgres:16", volume("shop_data"), bind("/srv/own")), held: "db", written: "db"},
		"nothing but its data":             {c: composed(run("example.test/web:1", bind("/srv/shop/config"), socket), "old", "app"), held: "web", written: "web"},
		"a folder inside, the same image":  {c: run("example.test/web:1", bind("/srv/media/in")), held: "web", written: "web"},
		"another image on the volume":      {c: run("example.test/backup", volume("shop_data")), written: "db"},
		"another image with only its data": {c: run("example.test/pgvector", bind("/srv/media")), written: "web"},
		"a second instance":                {c: composed(run("example.test/web:1", bind("/srv/other/config"), bind("/srv/media")), "two", "web"), written: "web"},
		"the same image on a folder above": {c: run("example.test/web:1", bind("/srv")), written: "web"},
		"another app's same service name":  {c: composed(run("example.test/photos", bind("/srv/media/photos"), bind("/srv/photos")), "photos", "web")},
		"a different app on shared media":  {c: run("example.test/player", bind("/srv/player"), bind("/srv/media"))},
		"stopped, but started again":       {c: with(run("postgres:17", volume("shop_data")), stopped("always")), held: "db", written: "db"},
		"stopped by a person":              {c: with(run("postgres:17", volume("shop_data")), stopped("unless-stopped"))},
		// The released data check refused these: another image, or writing more.
		"its name, another image, in place": {c: composed(run("example.test/pgvector", at("volume", "shop_data", "/var/lib/db")), "old", "db"), held: "db", written: "db"},
		"its name, writing a backup too":    {c: composed(run("postgres:16", at("volume", "shop_data", "/var/lib/db"), bind("/srv/backup")), "old", "db"), held: "db", written: "db"},
		"its name, the folder in place":     {c: composed(run("example.test/other", at("bind", "/srv/media", "/media"), bind("/srv/own")), "old", "web"), held: "web"},
		"a unit of its name, in place": {c: with(run("example.test/pgvector", at("volume", "shop_data", "/var/lib/db")), func(c *orchestrator.HostContainer) {
			c.Labels = map[string]string{"PODMAN_SYSTEMD_UNIT": "db.service"}
		}), held: "db", written: "db"},
		"its name, the volume elsewhere": {c: composed(run("example.test/pgvector", volume("shop_data")), "old", "db"), written: "db"},
	} {
		test.c.Name = cmp.Or(test.c.Name, "other")
		e := &engine{containers: []orchestrator.HostContainer{test.c}}
		if test.publishes {
			port[0].Container, e.published = test.c.Name, port
		}
		scope := takeover.Scope{Stack: "shop", Config: media()}
		writers := func() string {
			list, err := takeover.Writers(context.Background(), e, scope)
			if err != nil {
				t.Fatal(err)
			}
			var services []string
			for _, w := range list {
				services = append(services, w.For)
			}
			return strings.Join(slices.Compact(services), " ")
		}
		var services []string
		for _, c := range find(t, e, func(s *takeover.Scope) { s.Config = media() }) {
			services = append(services, c.Service)
		}
		if got := strings.Join(services, " "); got != test.held {
			t.Errorf("%s: holds %q, want %q", name, got, test.held)
		}
		if got := writers(); test.held == "" && got != test.written || test.written != "" && !strings.Contains(got, test.written) {
			t.Errorf("%s: writers of %q, want %q", name, got, test.written)
		}
		// A stack that is deployed is never held up.
		e.containers = deployed(test.c)
		if found := find(t, e, func(s *takeover.Scope) { s.Config = media() }); len(found) != 0 {
			t.Errorf("%s, deployed: %+v", name, found)
		}
	}
}

// A stopped one's port is known from how it was made.
func TestFindAStoppedContainerByItsPort(t *testing.T) {
	c := run("example.test/web:1")
	c.Running, c.Restart = false, "always"
	c.Ports = []orchestrator.PublishedPort{{Container: "other", Port: 8080, Protocol: "tcp"}}
	found := find(t, &engine{containers: []orchestrator.HostContainer{c}}, nil)
	if len(found) != 1 || !strings.Contains(found[0].Beside(), "change its restart policy") {
		t.Fatalf("%+v", found)
	}
}

// Folders are compared as the host has them: through symlinks, and a volume that
// is a folder of the host as that folder.
func TestFindTheSameFolderByAnotherWay(t *testing.T) {
	dir := t.TempDir()
	real, link := filepath.Join(dir, "real"), filepath.Join(dir, "link")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	cfg := shop()
	cfg.Services["web"].Mounts = raw(fmt.Sprintf(`{"type":"bind","source":%q,"target":"/www"}`, filepath.Join(link, "new")))
	backed := &orchestrator.VolumeInfo{Name: "old", Options: map[string]string{"o": "bind", "type": "none", "device": real}, Mountpoint: "/engine/old/_data"}
	for name, mount := range map[string]config.VolumeMount{
		"a symlink":            bind(filepath.Join(real, "new")),
		"a volume on a folder": volume("old"),
	} {
		c := run("example.test/web:1", mount)
		e := &engine{containers: []orchestrator.HostContainer{c}, volumes: map[string]*orchestrator.VolumeInfo{"old": backed}}
		if name == "a volume on a folder" {
			// It holds the service's folder, so it writes it and more.
			list, err := takeover.Writers(context.Background(), e, takeover.Scope{Stack: "shop", Config: cfg})
			if err != nil || len(list) != 1 || list[0].For != "web" {
				t.Errorf("%s: %+v %v", name, list, err)
			}
			continue
		}
		if found := find(t, e, func(s *takeover.Scope) { s.Config = cfg }); len(found) != 1 || found[0].Service != "web" {
			t.Errorf("%s: %+v", name, found)
		}
	}
}

func TestRefused(t *testing.T) {
	web := func() orchestrator.HostContainer {
		c := held("aaaaaaaaaaaaaaaa", "web")
		return c
	}
	unnamed := strings.Repeat("ab", 32)
	beside := compose("bbbbbbbbbbbbbbbb", "other", "vpn", "example.test/vpn")
	for name, test := range map[string]struct {
		change func(c *orchestrator.HostContainer) []orchestrator.HostContainer
		scope  func(*takeover.Scope)
		want   string
	}{
		"nothing": {want: ""},
		"systemd": {want: "systemd unit web.service", change: func(c *orchestrator.HostContainer) []orchestrator.HostContainer {
			c.Labels["PODMAN_SYSTEMD_UNIT"] = "web.service"
			return nil
		}},
		"rm": {want: "--rm", change: func(c *orchestrator.HostContainer) []orchestrator.HostContainer {
			c.AutoRemove = true
			return nil
		}},
		"fixed restart policy": {want: "restart policy always", change: func(c *orchestrator.HostContainer) []orchestrator.HostContainer {
			c.Restart, c.RestartFixed = "always", true
			return nil
		}},
		"brine": {want: "Brine", change: func(c *orchestrator.HostContainer) []orchestrator.HostContainer {
			c.Name = "shop-db"
			c.Image = "ghcr.io/umayr/brine:1.0"
			return nil
		}},
		"own": {want: "Brine", scope: func(s *takeover.Scope) { s.Own = "aaaaaaaaaaaaaaaa" }},
		"uses another's network": {want: "uses the network of other-vpn-1", change: func(c *orchestrator.HostContainer) []orchestrator.HostContainer {
			c.NetworkMode = "container:" + beside.ID
			return []orchestrator.HostContainer{beside}
		}},
		"lends its network": {want: "other-vpn-1 uses its network", change: func(c *orchestrator.HostContainer) []orchestrator.HostContainer {
			of := beside
			of.NetworkMode = "container:" + c.ID
			return []orchestrator.HostContainer{of}
		}},
		"unnamed volume": {want: "mount that volume at /cache in service web", change: func(c *orchestrator.HostContainer) []orchestrator.HostContainer {
			c.Mounts = []config.VolumeMount{{Type: "volume", Source: unnamed, Target: "/cache"}}
			return nil
		}},
		"a kept name is taken": {want: "earlier take-over", change: func(c *orchestrator.HostContainer) []orchestrator.HostContainer {
			return []orchestrator.HostContainer{{ID: "k", Name: orchestrator.TakenName(c.Name)}}
		}},
	} {
		c := web()
		var others []orchestrator.HostContainer
		if test.change != nil {
			others = test.change(&c)
		}
		found := find(t, &engine{containers: append(others, c)}, test.scope)
		if len(found) != 1 || (test.want == "") != (found[0].Refused == "") || !strings.Contains(found[0].Refused, test.want) {
			t.Errorf("%s: %+v", name, found)
			continue
		}
		taken, err := takeover.Choose(found, []string{c.ID})
		var refused *takeover.Refused
		if test.want == "" && (err != nil || len(taken) != 1) || test.want != "" && !errors.As(err, &refused) {
			t.Errorf("%s: %v %v", name, taken, err)
		}
	}
}

func TestChooseWantsExactlyWhatHolds(t *testing.T) {
	found := find(t, &engine{containers: []orchestrator.HostContainer{
		held("a", "web"), held("bb", "db")}}, nil)
	for _, ids := range [][]string{{"a"}, {"a", "bb", "c"}, {"a", "c"}} {
		if _, err := takeover.Choose(found, ids); !errors.Is(err, takeover.ErrChanged) {
			t.Error(ids, err)
		}
	}
}

func TestRecord(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	web, db := held("a", "web"), held("bb", "db")
	e := &engine{containers: []orchestrator.HostContainer{web, db}}
	found := find(t, e, nil)
	taken, err := takeover.Choose(found, []string{"a", "bb"})
	if err != nil {
		t.Fatal(err)
	}
	if err := takeover.Begin(dir, "engine", "shop", "request", taken, nil); err != nil {
		t.Fatal(err)
	}
	if err := takeover.Begin(dir, "engine", "shop", "again", taken, nil); !errors.Is(err, orchestrator.ErrInterruptedUpdate) {
		t.Fatal("a second take-over:", err)
	}
	moving := func() int {
		record, err := takeover.Read(dir, "engine", "shop")
		if err != nil {
			t.Fatal(err)
		}
		return len(record.Moving)
	}
	aside := func() {
		for i := range e.containers {
			e.containers[i].Name, e.containers[i].Running = orchestrator.TakenName(e.containers[i].Name), false
		}
	}
	aside()
	// A deployment that did not succeed and left one aside is not settled.
	if err := takeover.Settle(ctx, e, dir, "engine", "shop", false); err != nil || moving() != 2 {
		t.Fatal(err, moving())
	}
	if err := takeover.Settle(ctx, e, dir, "engine", "shop", true); err != nil || moving() != 0 {
		t.Fatal(err, moving())
	}
	kept, err := takeover.ListKept(ctx, e, dir, "engine", "shop")
	if err != nil || len(kept) != 2 || kept[0].Running {
		t.Fatal(kept, err)
	}
	// Another stack and another engine see none of it.
	for _, other := range [][2]string{{"engine", "other"}, {"other", "shop"}} {
		if kept, err := takeover.ListKept(ctx, e, dir, other[0], other[1]); err != nil || len(kept) != 0 {
			t.Fatal(other, kept, err)
		}
	}
	// One that someone started again stays.
	e.find("a").Running = true
	removed, err := takeover.RemoveKept(ctx, e, dir, "engine", "shop", []string{"a", "bb", "elsewhere"})
	if err == nil || !slices.Equal(removed, []string{db.Name}) || !slices.Equal(e.removed, []string{"bb"}) {
		t.Fatal(removed, e.removed, err)
	}
	if kept, err = takeover.ListKept(ctx, e, dir, "engine", "shop"); err != nil || len(kept) != 1 || !kept[0].Running {
		t.Fatal(kept, err)
	}

	// Containers back under their names are forgotten.
	e = &engine{containers: []orchestrator.HostContainer{web, db}}
	if err := takeover.Begin(dir, "engine", "back", "request", taken, nil); err != nil {
		t.Fatal(err)
	}
	if err := takeover.Settle(ctx, e, dir, "engine", "back", false); err != nil {
		t.Fatal(err)
	}
	if record, err := takeover.Read(dir, "engine", "back"); err != nil || len(record.Moving)+len(record.Kept) != 0 {
		t.Fatal(record, err)
	}

	// A record that cannot be read is not taken as there being none.
	files, err := filepath.Glob(filepath.Join(dir, "takeover", "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	if err := os.WriteFile(files[0], []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := takeover.ListKept(ctx, e, dir, "engine", "shop"); !errors.Is(err, takeover.ErrUnreadable) {
		t.Fatal(err)
	}
	if err := takeover.Begin(dir, "engine", "shop", "request", taken, nil); !errors.Is(err, takeover.ErrUnreadable) {
		t.Fatal(err)
	}
}

// The new container must not start empty.
func TestRefusedWhenDataWouldBeLeftBehind(t *testing.T) {
	db := func(mounts ...config.VolumeMount) []takeover.Container {
		c := compose("a", "shop", "db", "example.test/db:1")
		c.Name, c.Mounts = "shop-db", mounts
		return find(t, &engine{containers: []orchestrator.HostContainer{c}}, nil)
	}
	for name, m := range map[string]config.VolumeMount{
		"another volume":  {Type: "volume", Source: "old_data", Target: "/var/lib/db"},
		"nothing mounted": {Type: "volume", Source: "shop_data", Target: "/var/lib/other"},
		"a folder":        {Type: "bind", Source: "/srv/old", Target: "/var/lib/db"},
	} {
		if found := db(m); len(found) != 1 || !strings.Contains(found[0].Refused, m.Target) || !strings.Contains(found[0].Refused, "service db") {
			t.Errorf("%s: %+v", name, found)
		}
	}
	found := db(
		config.VolumeMount{Type: "volume", Source: "shop_data", Target: "/var/lib/db"},
		config.VolumeMount{Type: "bind", Source: "/var/run/docker.sock", Target: "/var/run/docker.sock"},
		config.VolumeMount{Type: "bind", Source: "/srv/certs", Target: "/certs", ReadOnly: true},
		config.VolumeMount{Type: "tmpfs", Target: "/tmp"},
	)
	if len(found) != 1 || found[0].Refused != "" || !slices.Equal(found[0].Data, []string{"volume shop_data at /var/lib/db"}) {
		t.Fatalf("%+v", found)
	}
}

// A project named as the stack is not the app by its name alone.
func TestProjectNameAloneHoldsNothing(t *testing.T) {
	stranger := compose("a", "shop", "web", "example.test/proxy")
	if found := find(t, &engine{containers: []orchestrator.HostContainer{stranger}}, nil); len(found) != 0 {
		t.Fatalf("%+v", found)
	}
}

// A worker has no port or data to be told by: it goes with the app it is of.
func TestTheRestOfAnAppGoesWithIt(t *testing.T) {
	db := compose("a", "old", "db", "example.test/db:1")
	db.Mounts = []config.VolumeMount{{Type: "volume", Source: "shop_data", Target: "/var/lib/db"}}
	recipe := func(s *takeover.Scope) { s.Config.Services["worker"] = &config.Service{Image: "example.test/worker:2"} }
	worker := compose("bb", "old", "worker", "example.test/worker:1")
	stopped := compose("ccc", "old", "worker", "example.test/worker:1")
	stopped.Running = false
	other := compose("dddd", "else", "worker", "example.test/worker:1")
	extra := compose("eeeee", "old", "mail", "example.test/mail:1")
	found := find(t, &engine{containers: []orchestrator.HostContainer{db, worker, stopped, other, extra}}, recipe)
	if len(found) != 2 || found[0].ID != "a" || found[1].ID != "bb" || found[1].Service != "worker" || found[1].Refused != "" {
		t.Fatalf("%+v", found)
	}
	if found := find(t, &engine{containers: []orchestrator.HostContainer{worker, other}}, recipe); len(found) != 0 {
		t.Fatalf("a worker alone: %+v", found)
	}
}

// An app and its worker share an image and a volume on purpose. Bringing in only
// the app is not held up by the worker left behind.
func TestAnotherServiceOfTheAppIsNoCopy(t *testing.T) {
	data := func(c orchestrator.HostContainer, more ...string) orchestrator.HostContainer {
		c.Mounts = []config.VolumeMount{{Type: "volume", Source: "shop_data", Target: "/var/lib/db"}}
		for _, name := range more {
			c.Mounts = append(c.Mounts, config.VolumeMount{Type: "volume", Source: name, Target: "/" + name})
		}
		return c
	}
	old := data(compose("a", "old", "db", "example.test/db:1"))
	old.Running = false
	worker := compose("bb", "old", "worker", "example.test/db:1")
	for name, test := range map[string]struct {
		all  []orchestrator.HostContainer
		held string
	}{
		"beside the service it is not":   {all: []orchestrator.HostContainer{old, data(worker)}},
		"with data of its own":           {all: []orchestrator.HostContainer{data(worker, "queue")}},
		"the service under another name": {all: []orchestrator.HostContainer{data(worker)}, held: "bb"},
		"the service of another project": {all: []orchestrator.HostContainer{data(compose("c", "else", "db", "example.test/db:1"))}, held: "c"},
	} {
		var ids []string
		for _, c := range find(t, &engine{containers: test.all}, nil) {
			ids = append(ids, c.ID)
		}
		if got := strings.Join(ids, " "); got != test.held {
			t.Errorf("%s: held %q, want %q", name, got, test.held)
		}
	}
}

func TestStopTimeHasToFit(t *testing.T) {
	app := func(web, db time.Duration) []takeover.Container {
		a, b := held("a", "web"), held("bb", "db")
		a.StopTimeout, b.StopTimeout = web, db
		return find(t, &engine{containers: []orchestrator.HostContainer{a, b}},
			func(s *takeover.Scope) { s.Timeout = 10 * time.Minute })
	}
	for _, c := range app(5*time.Minute, time.Minute) {
		if c.Refused != "" || c.Service == "web" && c.Stop != 5*time.Minute {
			t.Fatalf("%+v", c)
		}
	}
	for name, test := range map[string]struct {
		web, db time.Duration
		want    string
	}{
		"one too long":  {11 * time.Minute, time.Second, "does not fit in the 10m0s"},
		"too long all":  {6 * time.Minute, 5 * time.Minute, "all of them 11m0s"},
		"without limit": {orchestrator.NoStopLimit, time.Second, "no limit"},
	} {
		found := app(test.web, test.db)
		if !slices.ContainsFunc(found, func(c takeover.Container) bool {
			return c.Service == "web" && strings.Contains(c.Refused, test.want)
		}) {
			t.Errorf("%s: %+v", name, found)
		}
	}
}

// failingVolumes is a host where one volume's driver is down and another's does
// not answer.
type failingVolumes struct {
	*engine
	asked  []string
	waited int // reads of a slow volume that were given time
}

func (e *failingVolumes) InspectVolume(ctx context.Context, name string) (*orchestrator.VolumeInfo, error) {
	e.asked = append(e.asked, name)
	if strings.HasPrefix(name, "slow") {
		if ctx.Err() == nil {
			e.waited++
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return nil, errors.New("plugin is not responding")
}

// A volume that cannot be read is known by its name, and stops no plan.
func TestAVolumeThatCannotBeReadStopsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		others := []orchestrator.HostContainer{run("example.test/backup", volume("shop_data"))}
		for i := range 20 {
			others = append(others, run("example.test/other", volume(fmt.Sprintf("slow%d", i))))
		}
		others = append(others, run("postgres:17", volume("shop_data")))
		others[len(others)-1].ID, others[len(others)-1].Name = "copy", "copy"
		e := &failingVolumes{engine: &engine{containers: others}}
		scope := takeover.Scope{Stack: "shop", Config: media()}
		start := time.Now()
		found, err := takeover.Find(context.Background(), e, scope)
		if err != nil || len(found) != 1 || found[0].ID != "copy" {
			t.Fatal(found, err)
		}
		// One slow volume does not use up the time of the others.
		if e.waited < 2 {
			t.Fatal("slow volumes waited for:", e.waited)
		}
		writers, err := takeover.Writers(context.Background(), e, scope)
		if err != nil {
			t.Fatal(err)
		}
		// The two that write the volume by its name are known to. That the volume
		// is unread is said too: its folder is not known.
		var named, unread, beside int
		for _, w := range writers {
			switch {
			case w.Unread == "":
				named++
			case w.Name == "" && w.Unread == "shop_data" && w.Volume == "shop_data":
				unread++
			case w.Name != "" && w.For == "web" && w.Folder != "":
				beside++ // it may be a folder that web binds
			default:
				t.Errorf("%+v", w)
			}
		}
		// Each volume is said once beside a service, whoever else writes it.
		if named != 2 || unread != 1 || beside != 21 {
			t.Fatal(named, unread, beside)
		}
		if took := time.Since(start); took > time.Minute {
			t.Fatal("reading took", took)
		}
		// Where nothing is to be created, nothing can be held, and nothing is asked.
		e.containers, e.asked = deployed(others[0]), nil
		if found, err := takeover.Find(context.Background(), e, scope); err != nil || len(found) != 0 || len(e.asked) != 0 {
			t.Fatal(found, err, e.asked)
		}
	})
}

// A folder of the system that the recipe mounts where the old one did is in its
// place.
func TestASharedSystemFileIsInItsPlace(t *testing.T) {
	cfg := shop()
	cfg.Services["db"].Mounts = append(cfg.Services["db"].Mounts, raw(`{"type":"bind","source":"/etc/localtime","target":"/etc/localtime"}`)...)
	c := held("a", "db")
	c.Mounts = []config.VolumeMount{at("volume", "shop_data", "/var/lib/db"), at("bind", "/etc/localtime", "/etc/localtime")}
	found := find(t, &engine{containers: []orchestrator.HostContainer{c}}, func(s *takeover.Scope) { s.Config = cfg })
	if len(found) != 1 || found[0].Refused != "" {
		t.Fatalf("%+v", found)
	}
}

// A volume that cannot be read may be a folder of the host: whether it is one a
// service writes is said to be unknown, not that nothing else writes it, nor
// that the data is elsewhere.
func TestAnUnreadVolumeIsSaidToBeUnknown(t *testing.T) {
	t.Parallel()
	other := run("example.test/other", at("volume", "films", "/media"))
	scope := takeover.Scope{Stack: "shop", Config: media()}
	writers, err := takeover.Writers(t.Context(), &failingVolumes{engine: &engine{containers: []orchestrator.HostContainer{other}}}, scope)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(writers, func(w takeover.Writer) bool {
		return w.Name == "other" && w.Unread == "films" && w.For == "web" && strings.HasPrefix(w.Folder, "/srv/")
	}) {
		t.Errorf("a container with an unread volume: %+v", writers)
	}
	// Held by the name of the service's container, it cannot be told whether
	// its data would come along.
	other.Name = scope.Config.Services["web"].EffectiveContainerName("shop", "web")
	found, err := takeover.Find(t.Context(), &failingVolumes{engine: &engine{containers: []orchestrator.HostContainer{other}}}, scope)
	if err != nil || len(found) != 1 || !strings.Contains(found[0].Refused, "volume films cannot be read") {
		t.Errorf("%+v %v", found, err)
	}
}
