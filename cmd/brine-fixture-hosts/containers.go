package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
)

// unicodeHost is a host whose name is not ASCII, as notices must carry it.
const unicodeHost = "nås-ü 🚀"

func ctr(name, image, state, status string, ports ...string) engine.ContainerInfo {
	return engine.ContainerInfo{Name: name, Image: image, State: state, Status: status, Ports: ports}
}

func managed(c engine.ContainerInfo, stack, service string) engine.ContainerInfo {
	c.Labels = map[string]string{"dill.managed": "true", "dill.stack": stack, "dill.service": service}
	return c
}

// localContainers are this host's synthetic containers.
func localContainers() []engine.ContainerInfo {
	return []engine.ContainerInfo{
		ctr("local-proxy", "caddy:2", "running", "Up 3 hours", "443/tcp"),
		// Pinned by digest under a long name, as the pages must still fit.
		ctr("local-cron", "ghcr.io/example/scheduled-backup-runner:3.20.1@sha256:"+strings.Repeat("0123456789abcdef", 4), "exited", "Exited (0) 2 hours ago"),
	}
}

// fixtureControl lets a browser test turn a synthetic host's engine down, slow
// or away. It is not part of Brine.
type fixtureControl struct {
	engines map[string]*hosttest.Engine
	agents  map[string]*hosttest.Agent
}

func (c *fixtureControl) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const prefix = "/__fixture/"
		if len(r.URL.Path) <= len(prefix) || r.URL.Path[:len(prefix)] != prefix || r.Method != http.MethodPost {
			next.ServeHTTP(w, r)
			return
		}
		name := r.URL.Query().Get("host")
		eng, agent := c.engines[name], c.agents[name]
		switch r.URL.Path[len(prefix):] {
		case "down":
			eng.SetDown(r.URL.Query().Get("on") == "1")
		case "delay":
			ms, _ := strconv.Atoi(r.URL.Query().Get("ms"))
			eng.SetListDelay(time.Duration(ms) * time.Millisecond)
		case "stop-agent":
			agent.Stop()
		case "state":
			c, ok := eng.Container(r.URL.Query().Get("name"))
			if !ok {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, "%s %v", c.State, eng.Changes())
			return
		default:
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// enableFixtureContainers pairs hosts that serve containers through the real
// agent over synthetic engines, and turns on the Hosts pages.
func enableFixtureContainers(handler *web.Handler, stacks *store.FSStore) (func(), *fixtureControl, error) {
	root, err := os.MkdirTemp("", "brine-fixture-containers-")
	if err != nil {
		return nil, nil, err
	}
	lab, err := hosttest.NewLab(root)
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { lab.Close(); _ = os.RemoveAll(root) }
	fail := func(err error) (func(), *fixtureControl, error) { cleanup(); return nil, nil, err }
	control := &fixtureControl{engines: map[string]*hosttest.Engine{}, agents: map[string]*hosttest.Agent{}}

	// Paired before Brine restarted and not back yet: never seen.
	never, err := lab.Pair("never", deploy, &hosttest.Service{Description: describe("Debian 12", 2, 4*gib, engDocker, "27.3.1", "eng-never", false)})
	if err != nil {
		return fail(err)
	}
	never.Stop()
	if err := lab.Restart(); err != nil {
		return fail(err)
	}

	crash := ctr("crashloop", "example/worker:1", "restarting", "Restarting (1) 4 seconds ago")
	sick := ctr("api", "example/api:2", "running", "Up 5 minutes (unhealthy)", "8080/tcp")
	unhealthy := "unhealthy"
	sick.HealthStatus = &unhealthy
	agentBox := ctr("brine-agent", "example/brine:synthetic", "running", "Up 9 days")
	hostsToPair := []struct {
		name   string
		access agentapi.Access
		eng    *hosttest.Engine
		self   string
		noEng  bool
		stop   bool
	}{
		{name: "alpha", access: deploy, self: hosttest.ContainerID("brine-agent"), eng: hosttest.NewEngine("docker-alpha",
			ctr("web", "nginx:1.27", "running", "Up 2 hours", "80/tcp"), sick, crash,
			ctr("worker", "example/worker:1", "exited", "Exited (0) 1 hour ago"),
			managed(ctr("grafana", "grafana/grafana:11", "running", "Up 4 days", "3000/tcp"), "observability", "grafana"),
			managed(ctr("tempo", "grafana/tempo:2", "running", "Up 4 days", "3200/tcp"), "observability", "tempo"),
			managed(ctr("loki", "grafana/loki:3", "exited", "Exited (0) 2 days ago"), "observability", "loki"),
			agentBox)},
		{name: "beta", access: readOnly, eng: hosttest.NewEngine("docker-beta",
			ctr("db", "postgres:16", "running", "Up 6 days", "5432/tcp"), ctr("queue", "redis:7", "running", "Up 6 days"))},
		{name: "ephemeral", access: deploy, eng: hosttest.NewEngine("docker-ephemeral", ctr("scratch", "alpine:3.20", "running", "Up 10 minutes"))},
		{name: "slow", access: deploy, eng: hosttest.NewEngine("docker-slow", ctr("slow-app", "example/app:1", "running", "Up 1 hour"))},
		{name: "gone", access: deploy, eng: hosttest.NewEngine("docker-gone", ctr("old-web", "nginx:1.27", "running", "Up 1 hour")), stop: true},
		{name: unicodeHost, access: readOnly, eng: hosttest.NewEngine("docker-unicode", ctr("box", "alpine:3.20", "running", "Up 3 minutes"))},
		{name: "noengine", access: readOnly, eng: hosttest.NewEngine("none"), noEng: true},
	}
	for _, h := range hostsToPair {
		d := describe("Debian 12", 4, 8*gib, engDocker, "27.3.1", "docker-"+h.name, false)
		if h.noEng {
			d.Engine = nil
		}
		d.Features = append(d.Features, agentapi.Feature_FEATURE_CONTAINER_STATS)
		agent, err := lab.Pair(h.name, h.access, &hosttest.Service{Description: d, Engine: h.eng, Self: h.self})
		if err != nil {
			return fail(fmt.Errorf("pair %s: %w", h.name, err))
		}
		control.engines[h.name], control.agents[h.name] = h.eng, agent
		addInventory(h.name, h.eng)
		if h.stop {
			agent.Stop()
		}
	}
	// The slow host answers after more than the read deadline.
	control.engines["slow"].SetListDelay(8 * time.Second)
	handler.EnableHosts(lab.Manager(), lab.Manager())
	// A stack that deploys to alpha and has no container there, for its page and
	// its Delete. This fixture mounts no API, so a test answers that itself.
	if _, err := stacks.Create("media", "// synthetic\n"); err != nil {
		return fail(err)
	}
	for _, h := range lab.Manager().List() {
		if h.Name == "alpha" {
			if err := stacks.SetHost("media", h.ID); err != nil {
				return fail(err)
			}
		}
	}
	handler.EnableHostDeploys(hostdeploy.New(lab.Manager(), hostdeploy.NewStore(filepath.Join(root, "host-deploys")), nil))
	return cleanup, control, nil
}

func img(tag string, mb int64) engine.ImageInfo {
	return engine.ImageInfo{Tags: []string{tag}, Size: mb << 20, Created: time.Now().Add(-72 * time.Hour)}
}

// addInventory gives a host synthetic images, networks and volumes. The same
// image is on several hosts, with a size of its own on each.
func addInventory(name string, eng *hosttest.Engine) {
	unused := true
	used := false
	switch name {
	case "local":
		eng.AddImage(img("caddy:2", 45))
		eng.AddImage(img("nginx:1.27", 192))
		eng.SetResources(engine.ResourceInventory{Networks: []engine.NetworkResource{{ID: "cccccccccccc1111", Name: "bridge", Driver: "bridge", Scope: "local", Subnets: []string{"172.17.0.0/16"}, Containers: []string{"local-proxy"}, UnusedCandidate: &used}}, Volumes: []engine.VolumeResource{{Name: "caddy-data", Driver: "local", Scope: "local", Containers: []string{"local-proxy"}, UnusedCandidate: &used}}, AttachmentsComplete: true, StacksReported: true})
	case "alpha":
		for _, i := range []engine.ImageInfo{img("nginx:1.27", 192), img("alpine:3.20", 8), img("grafana/grafana:11", 410)} {
			eng.AddImage(i)
		}
		eng.SetResources(engine.ResourceInventory{
			Networks: []engine.NetworkResource{
				{ID: "aaaaaaaaaaaa1111", Name: "bridge", Driver: "bridge", Scope: "local", Subnets: []string{"172.17.0.0/16"}, Containers: []string{"web", "api"}, UnusedCandidate: &used},
				{ID: "aaaaaaaaaaaa2222", Name: "observability", Driver: "bridge", Scope: "local", Subnets: []string{"172.20.0.0/16"}, Containers: []string{"grafana", "tempo"}, UnusedCandidate: &used},
				{ID: "aaaaaaaaaaaa3333", Name: "leftover", Driver: "bridge", Scope: "local", Subnets: []string{}, Containers: []string{}, UnusedCandidate: &unused},
			},
			Volumes:             []engine.VolumeResource{{Name: "grafana-data", Driver: "local", Scope: "local", Containers: []string{"grafana"}, UnusedCandidate: &used}, {Name: "old-cache", Driver: "local", Scope: "local", Containers: []string{}, UnusedCandidate: &unused}},
			AttachmentsComplete: true,
			StacksReported:      true,
		})
	case "beta":
		for _, i := range []engine.ImageInfo{img("nginx:1.27", 188), img("postgres:16", 430), img("redis:7", 117)} {
			eng.AddImage(i)
		}
		// The volumes could not be read: unknown, not empty.
		eng.SetResources(engine.ResourceInventory{
			Networks: []engine.NetworkResource{{ID: "bbbbbbbbbbbb1111", Name: "bridge", Driver: "bridge", Scope: "local", Subnets: []string{"172.17.0.0/16"}, Containers: []string{"db", "queue"}, UnusedCandidate: &used}},
		})
	case "ephemeral":
		eng.AddImage(img("alpine:3.20", 8))
		eng.SetResources(engine.ResourceInventory{Networks: []engine.NetworkResource{}, Volumes: []engine.VolumeResource{}, AttachmentsComplete: true, StacksReported: true})
	case "slow":
		eng.AddImage(img("example/app:1", 55))
	case "gone":
		eng.AddImage(img("nginx:1.27", 192))
	case unicodeHost:
		eng.AddImage(img("alpine:3.20", 8))
		eng.SetResources(engine.ResourceInventory{Networks: []engine.NetworkResource{}, Volumes: []engine.VolumeResource{}, AttachmentsComplete: false})
	}
}
