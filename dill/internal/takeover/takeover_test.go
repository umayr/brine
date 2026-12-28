package takeover_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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

func names(found []takeover.Container) string {
	var out []string
	for _, c := range found {
		out = append(out, c.Name+"="+c.Service)
	}
	return strings.Join(out, " ")
}

func TestFind(t *testing.T) {
	// The project has the stack's name.
	e := &engine{containers: []orchestrator.HostContainer{
		compose("aa", "shop", "web", "example.test/web:1"),
		compose("b", "shop", "db", "example.test/db:1"),
		compose("c", "shop", "cache", "example.test/cache:1"), // no service of the recipe
		compose("d", "other", "web", "example.test/web:1"),    // another app
	}}
	if got := names(find(t, e, nil)); got != "shop-db-1=db shop-web-1=web" {
		t.Fatal("by project:", got)
	}
	if got := names(find(t, e, func(s *takeover.Scope) { s.Services, s.NoDeps = []string{"web"}, true })); got != "shop-web-1=web" {
		t.Fatal("selected:", got)
	}

	// Another project is the same app when it holds the port with the image.
	// Then its other services of the recipe go too.
	moved := []orchestrator.HostContainer{compose("a", "old", "web", "example.test/web:1"), compose("bb", "old", "db", "other.test/db")}
	e = &engine{containers: moved, published: []orchestrator.PublishedPort{{Container: "old-web-1", Port: 8080, Protocol: "tcp"}}}
	if got := names(find(t, e, nil)); got != "old-web-1=web old-db-1=db" {
		t.Fatal("by port:", got)
	}
	moved[0].Image = "example.test/proxy"
	if got := names(find(t, e, nil)); got != "" {
		t.Fatal("a port held by another program:", got)
	}
	// Or when it writes the same data.
	moved[1].Mounts = []config.VolumeMount{{Type: "volume", Source: "shop_data", Target: "/var/lib/db"}}
	if got := names(find(t, e, nil)); got != "old-db-1=db old-web-1=web" && got != "old-web-1=web old-db-1=db" {
		t.Fatal("by data:", got)
	}

	// A container with the service's name holds it, running or not.
	named := compose("a", "", "", "anything")
	named.Name, named.Running, named.Labels = "shop-db", false, nil
	if got := names(find(t, &engine{containers: []orchestrator.HostContainer{named}}, nil)); got != "shop-db=db" {
		t.Fatal("by name:", got)
	}
	// Dill's own and the kept ones are not asked about.
	own := named
	own.Labels = map[string]string{"dill.managed": "true"}
	kept := compose("k", "shop", "web", "example.test/web:1")
	kept.Name, kept.Running = orchestrator.TakenName(kept.Name), false
	if got := names(find(t, &engine{containers: []orchestrator.HostContainer{own, kept}}, nil)); got != "" {
		t.Fatal("own or kept:", got)
	}
}

func TestRefused(t *testing.T) {
	web := func() orchestrator.HostContainer {
		return compose("aaaaaaaaaaaaaaaa", "shop", "web", "example.test/web:1")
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
		"already the stack's": {want: "already has a container", change: func(*orchestrator.HostContainer) []orchestrator.HostContainer {
			return []orchestrator.HostContainer{{ID: "d", Name: "shop-web", Labels: map[string]string{"dill.stack": "shop", "dill.service": "web"}}}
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
		compose("a", "shop", "web", "example.test/web:1"), compose("bb", "shop", "db", "example.test/db:1")}}, nil)
	for _, ids := range [][]string{{"a"}, {"a", "bb", "c"}, {"a", "c"}} {
		if _, err := takeover.Choose(found, ids); !errors.Is(err, takeover.ErrChanged) {
			t.Error(ids, err)
		}
	}
}

func TestRecord(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	web, db := compose("a", "shop", "web", "example.test/web:1"), compose("bb", "shop", "db", "example.test/db:1")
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

// writer is a running container that writes what is mounted at target.
func writer(id, kind, source, target string) orchestrator.HostContainer {
	return orchestrator.HostContainer{ID: id, Name: id, Image: "example.test/" + id, Running: true,
		Mounts: []config.VolumeMount{{Type: kind, Source: source, Target: target}}}
}

// Whatever its name or labels, what writes a new service's data is named.
func TestFindAnyWriter(t *testing.T) {
	cfg := shop()
	cfg.Services["web"].Mounts = raw(`{"type":"bind","source":"/srv/shop/media","target":"/media"}`)
	other := compose("o", "jobs", "nightly", "example.test/nightly")
	other.Mounts = []config.VolumeMount{{Type: "bind", Source: "/srv/shop/media/in", Target: "/in"}}
	for name, c := range map[string]orchestrator.HostContainer{
		"a plain run on the volume":    writer("backup", "volume", "shop_data", "/x"),
		"a folder above":               writer("sync", "bind", "/srv/shop", "/x"),
		"another project, folder in":   other,
		"the very folder, other names": writer("index", "bind", "/srv/shop/media/", "/x"),
	} {
		e := &engine{containers: []orchestrator.HostContainer{c}}
		found := find(t, e, func(s *takeover.Scope) { s.Config = cfg })
		if len(found) != 1 || !strings.Contains(found[0].Refused, "no service of the recipe replaces it") {
			t.Errorf("%s: %+v", name, found)
			continue
		}
		var refused *takeover.Refused
		if _, err := takeover.Choose(found, []string{c.ID}); !errors.As(err, &refused) {
			t.Errorf("%s: %v", name, err)
		}
		// A stack that has its containers shares folders as before.
		for service := range cfg.Services {
			e.containers = append(e.containers, orchestrator.HostContainer{ID: service, Name: "shop-own-" + service,
				Labels: map[string]string{"dill.stack": "shop", "dill.service": service}})
		}
		if found := find(t, e, func(s *takeover.Scope) { s.Config = cfg }); len(found) != 0 {
			t.Errorf("%s, deployed: %+v", name, found)
		}
	}
	// Reading it, and a socket or a tmpfs, is no writing.
	reader := writer("reader", "volume", "shop_data", "/x")
	reader.Mounts[0].ReadOnly = true
	sock := writer("proxy", "bind", "/var/run/docker.sock", "/var/run/docker.sock")
	if found := find(t, &engine{containers: []orchestrator.HostContainer{reader, sock}}, nil); len(found) != 0 {
		t.Fatalf("%+v", found)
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
		if found := db(m); len(found) != 1 || !strings.Contains(found[0].Refused, "at "+m.Target+" in service db") {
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

func TestStopTimeHasToFit(t *testing.T) {
	app := func(web, db time.Duration) []takeover.Container {
		a, b := compose("a", "shop", "web", "example.test/web:1"), compose("bb", "shop", "db", "example.test/db:1")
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
