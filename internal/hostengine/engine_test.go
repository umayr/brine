package hostengine_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/enginefake"
	"github.com/umayr/brine/internal/hostengine"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/testutil"
)

// These tests run the same calls on an engine directly and through an agent.
//
// By default the engine is a fake. To use a real one, set
// BRINE_ENGINE_TEST_HOST (such as tcp://127.0.0.1:2375) to a throwaway engine
// and BRINE_ENGINE_TEST_KIND to docker or podman, after making these running
// containers on it: "web", which has printed something; "managed", labelled
// dill.managed=true, dill.stack=app and dill.service=web; and "slow", which
// ignores a stop signal. The tests stop, start and restart them.
type rig struct {
	local  *engine.DockerEngine
	remote *hostengine.Engine
	fake   *enginefake.Engine // nil with a real engine
	cut    func()             // drops the agent's connection; it comes back by itself
	down   func()             // drops it and keeps the agent away
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{}
	address, kind := os.Getenv("BRINE_ENGINE_TEST_HOST"), agentapi.EngineKind_ENGINE_KIND_DOCKER
	if os.Getenv("BRINE_ENGINE_TEST_KIND") == "podman" {
		kind = agentapi.EngineKind_ENGINE_KIND_PODMAN
	}
	if address == "" {
		r.fake = enginefake.New()
		api := httptest.NewServer(r.fake)
		t.Cleanup(api.Close)
		// The agent finishes a change it was asked for, even a hung one.
		t.Cleanup(api.CloseClientConnections)
		address = "tcp://" + strings.TrimPrefix(api.URL, "http://")
	}
	open := func() *engine.DockerEngine {
		e, err := engine.NewDockerEngineWithHost(address)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { e.Close() })
		return e
	}
	r.local = open()

	manager, err := hosts.Open(t.TempDir(), hosts.Options{Image: "image", Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	brine := httptest.NewServer(manager)
	t.Cleanup(brine.Close)
	t.Cleanup(manager.Close)
	link := newProxy(t, strings.TrimPrefix(brine.URL, "http://"))
	r.cut, r.down = link.cut, link.stop

	join, err := manager.CreateJoin(t.Context(), hosts.JoinRequest{Name: "host", Access: agentapi.Access_ACCESS_DEPLOY, Engine: kind, BrineURL: "http://" + link.address})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := agentlink.OpenAgent(t.TempDir(), regexp.MustCompile(`BRINE_JOIN=(\S+)`).FindStringSubmatch(join.Command)[1], t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	service := &agenthost.Service{Version: "test", Engine: open(), Kind: kind, Access: agent.Access}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { defer close(ended); _ = agent.Run(ctx, service) }()
	t.Cleanup(func() { cancel(); <-ended })
	testutil.Eventually(t, "the host connects", func() bool { l := manager.List(); return len(l) == 1 && l[0].Connected })
	r.remote = hostengine.New(manager, manager.List()[0].ID)
	return r
}

// proxy stands between the agent and Brine so that a test can cut them apart.
type proxy struct {
	address  string
	listener net.Listener
	mu       sync.Mutex
	open     []net.Conn
}

func newProxy(t *testing.T, to string) *proxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{address: listener.Addr().String(), listener: listener}
	t.Cleanup(p.stop)
	go func() {
		for {
			in, err := listener.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", to)
			if err != nil {
				in.Close()
				continue
			}
			p.mu.Lock()
			p.open = append(p.open, in, out)
			p.mu.Unlock()
			go func() { _, _ = io.Copy(out, in); out.Close() }()
			go func() { _, _ = io.Copy(in, out); in.Close() }()
		}
	}()
	return p
}

func (p *proxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.open {
		c.Close()
	}
	p.open = nil
}

func (p *proxy) stop() {
	p.listener.Close()
	p.cut()
}

// same fails unless both engines answered alike.
func same(t *testing.T, what string, local, remote any) {
	t.Helper()
	if !reflect.DeepEqual(local, remote) {
		a, _ := json.Marshal(local)
		b, _ := json.Marshal(remote)
		t.Errorf("%s differs\nlocal  %#v\nremote %#v\nlocal  %s\nremote %s", what, local, remote, a, b)
	}
}

// comparable drops what changes between two calls, and the order of what the
// engine does not order.
func comparable(c engine.ContainerInfo) engine.ContainerInfo {
	c.Status, _, _ = strings.Cut(c.Status, " ")
	sort.Strings(c.Ports)
	c.Created = c.Created.UTC()
	return c
}

func containers(t *testing.T, e engine.Engine) []engine.ContainerInfo {
	t.Helper()
	list, err := e.ListContainers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	engine.AttachRestartCounts(t.Context(), e, list)
	for i := range list {
		list[i] = comparable(list[i])
	}
	slices.SortFunc(list, func(a, b engine.ContainerInfo) int { return strings.Compare(a.ID, b.ID) })
	return list
}

func named(t *testing.T, e engine.Engine, name string) engine.ContainerInfo {
	t.Helper()
	for _, c := range containers(t, e) {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no container %q", name)
	return engine.ContainerInfo{}
}

func readAll(rc io.ReadCloser, err error) (string, error) {
	if err != nil {
		return "", err
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	return string(data), err
}

func TestBothEnginesAnswerAlike(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	local := containers(t, r.local)
	same(t, "containers", local, containers(t, r.remote))

	for _, c := range local {
		for _, ref := range []string{c.ID, c.Name, c.ID[:12]} {
			a, err := r.local.InspectContainer(ctx, ref)
			if err != nil {
				t.Fatal(ref, err)
			}
			b, err := r.remote.InspectContainer(ctx, ref)
			if err != nil {
				t.Fatal(ref, err)
			}
			// Pages read the counts this way; only the agent's inspect has them.
			both := []engine.ContainerInfo{*a, *b}
			engine.AttachRestartCounts(ctx, r.local, both[:1])
			engine.AttachRestartCounts(ctx, r.remote, both[1:])
			same(t, "inspect "+ref, comparable(both[0]), comparable(both[1]))
		}
	}

	images := func(e engine.Engine) []engine.ImageInfo {
		list, err := e.ListImages(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for i := range list {
			list[i].Tags = append([]string{}, slices.DeleteFunc(list[i].Tags, func(s string) bool { return s == "<none>:<none>" })...)
			sort.Strings(list[i].Tags)
			list[i].Created = list[i].Created.UTC()
		}
		slices.SortFunc(list, func(a, b engine.ImageInfo) int { return strings.Compare(a.FullID, b.FullID) })
		return list
	}
	same(t, "images", images(r.local), images(r.remote))

	resources := func(e engine.ResourceInventoryReader) engine.ResourceInventory {
		out := e.ReadResourceInventory(ctx)
		for _, n := range out.Networks {
			sort.Strings(n.Containers)
		}
		for _, v := range out.Volumes {
			sort.Strings(v.Containers)
		}
		slices.SortFunc(out.Networks, func(a, b engine.NetworkResource) int { return strings.Compare(a.ID, b.ID) })
		slices.SortFunc(out.Volumes, func(a, b engine.VolumeResource) int { return strings.Compare(a.Name, b.Name) })
		return out
	}
	same(t, "resources", resources(r.local), resources(r.remote))

	web := named(t, r.local, "web")
	// Which readings there are must match; their values move between calls.
	readings := func(e engine.ContainerMetricsReader) any {
		m, err := e.ReadContainerMetrics(ctx, web.ID)
		if err != nil {
			t.Fatal(err)
		}
		return []any{m.ID, m.State, m.HealthStatus, m.HealthConfigured, m.RestartCount, m.SampleAvailable, m.SampleAt.IsZero(),
			m.CPUPercent == nil, m.MemoryUsage == nil, m.MemoryLimit == nil, m.NetworkRX == nil, m.NetworkTX == nil}
	}
	same(t, "metrics", readings(r.local), readings(r.remote))

	a, errA := readAll(r.local.ContainerLogs(ctx, web.ID, false, 5))
	b, errB := readAll(r.remote.ContainerLogs(ctx, "web", false, 5))
	if errA != nil || errB != nil || a == "" {
		t.Fatal("logs", errA, errB)
	}
	same(t, "logs", a, b)

	// With the engine's times, which the fields added to the call ask for.
	since := engine.LogOptions{Since: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	a, errA = readAll(r.local.ReadTimedLogs(ctx, web.ID, since))
	b, errB = readAll(r.remote.ReadTimedLogs(ctx, "web", since))
	if errA != nil || errB != nil || !strings.HasPrefix(a, "2026-01-02T03:04:05") {
		t.Fatal("timed logs", a, errA, errB)
	}
	same(t, "timed logs", a, b)

	// A missing container fails when it is asked for, in the same way.
	missing := strings.Repeat("d", 64)
	for _, e := range []engine.Engine{r.local, r.remote} {
		if _, err := e.InspectContainer(ctx, missing); !cerrdefs.IsNotFound(err) {
			t.Errorf("%T inspect: %v", e, err)
		}
		if rc, err := e.ContainerLogs(ctx, missing, true, 5); err == nil {
			rc.Close()
			t.Errorf("%T opened the logs of a missing container", e)
		}
		if err := e.RemoveImage(ctx, imageOf(t, r.local, "web"), false); !cerrdefs.IsConflict(err) {
			t.Errorf("%T removing an image in use: %v", e, err)
		}
	}
}

func imageOf(t *testing.T, e engine.Engine, name string) string {
	t.Helper()
	c, err := e.InspectContainer(t.Context(), named(t, e, name).ID)
	if err != nil {
		t.Fatal(err)
	}
	return c.ImageID
}

func (r *rig) pullable() string {
	if r.fake != nil {
		return "nginx:1.27"
	}
	return "docker.io/library/busybox:1.37"
}

func TestChangesAndPulls(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	web := named(t, r.local, "web")
	for _, change := range []struct {
		do    func(context.Context, string) error
		state string
	}{{r.remote.StopContainer, "exited"}, {r.remote.StartContainer, "running"}, {r.remote.RestartContainer, "running"}} {
		if err := change.do(ctx, "web"); err != nil {
			t.Fatal(err)
		}
		if r.fake == nil {
			if got := named(t, r.local, "web").State; got != change.state {
				t.Fatalf("state %q, want %q", got, change.state)
			}
		}
	}
	if r.fake != nil {
		r.fake.Set(func(f *enginefake.Engine) {
			if strings.Join(f.Changes, ",") != "stop,start,restart" || web.ID != enginefake.ContainerID {
				t.Error(f.Changes)
			}
		})
	} else if err := r.remote.RestartContainer(ctx, "managed"); !cerrdefs.IsNotImplemented(err) || errors.Is(err, hostengine.ErrResultUnknown) {
		t.Error("restart of a Dill container:", err)
	}

	for _, e := range []engine.Engine{r.local, r.remote} {
		progress, err := readAll(e.PullImage(ctx, r.pullable()))
		if err != nil || !strings.Contains(progress, `"status"`) || strings.Contains(progress, `"error"`) {
			t.Fatalf("%T pull: %q %v", e, progress, err)
		}
	}

	if r.fake == nil {
		for _, e := range []engine.Engine{r.local, r.remote} {
			if progress, err := readAll(e.PullImage(ctx, "docker.io/library/busybox:no-such-tag-brine")); err == nil && !strings.Contains(progress, `"error"`) {
				t.Errorf("%T pulled a missing tag: %q", e, progress)
			}
		}
	}
	if err := r.remote.RemoveImage(ctx, "nginx:latest", true); !cerrdefs.IsInvalidArgument(err) {
		t.Error("removal by tag:", err)
	}
}

func TestClosingAReaderEndsTheCall(t *testing.T) {
	r := newRig(t)
	web := named(t, r.local, "web")
	// The agent allows 32 log streams at once, so 40 need each to be ended.
	for i := range 40 {
		testutil.Eventually(t, "a place for another stream", func() bool {
			rc, err := r.remote.ContainerLogs(t.Context(), web.ID, true, 1)
			if cerrdefs.IsConflict(err) {
				return false
			}
			if err != nil {
				t.Fatal(i, err)
			}
			rc.Close()
			return true
		})
	}
	if r.fake != nil {
		r.fake.Set(func(f *enginefake.Engine) { f.PullHangs = true })
		for i := range 5 { // the agent allows 3 pulls
			testutil.Eventually(t, "a place for another pull", func() bool {
				rc, err := r.remote.PullImage(t.Context(), r.pullable())
				if cerrdefs.IsConflict(err) {
					return false
				}
				if err != nil {
					t.Fatal(i, err)
				}
				rc.Close()
				return true
			})
		}
	}
}

// failsAfterCut reads until the first data, cuts the connection and returns how
// the stream ended.
func failsAfterCut(t *testing.T, r *rig, rc io.ReadCloser, err error) error {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	buffer := make([]byte, 4096)
	if _, err := rc.Read(buffer); err != nil {
		t.Fatal("before the cut:", err)
	}
	r.cut()
	_, err = io.ReadAll(rc)
	if err == nil {
		t.Fatal("a cut stream ended as if it were complete")
	}
	return err
}

func (r *rig) back(t *testing.T) {
	t.Helper()
	testutil.Eventually(t, "the agent is back", func() bool {
		_, err := r.remote.ListContainers(t.Context())
		return err == nil
	})
}

func TestCutConnection(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	web := named(t, r.local, "web")

	rc, err := r.remote.ContainerLogs(ctx, web.ID, true, 5)
	if err := failsAfterCut(t, r, rc, err); !cerrdefs.IsUnavailable(err) || errors.Is(err, hostengine.ErrResultUnknown) {
		t.Error("cut logs:", err)
	}
	r.back(t) // the same engine works again

	ref := "docker.io/library/postgres:17-alpine"
	if r.fake != nil {
		ref = r.pullable()
		r.fake.Set(func(f *enginefake.Engine) { f.PullHangs = true })
	}
	rc, err = r.remote.PullImage(ctx, ref)
	if err := failsAfterCut(t, r, rc, err); !errors.Is(err, hostengine.ErrResultUnknown) {
		t.Error("cut pull:", err)
	}
	r.back(t)

	slow, changes := web.ID, 0
	if r.fake != nil {
		r.fake.Set(func(f *enginefake.Engine) { f.StopHangs, changes = true, len(f.Changes) })
	} else {
		slow = named(t, r.local, "slow").ID
	}
	stopped := make(chan error, 1)
	go func() { stopped <- r.remote.StopContainer(ctx, slow) }()
	time.Sleep(2 * time.Second) // the engine gives a container 10 to stop
	r.cut()
	if err := <-stopped; !errors.Is(err, hostengine.ErrResultUnknown) {
		t.Error("cut stop:", err)
	}
	r.back(t)
	if r.fake != nil {
		time.Sleep(time.Second)
		r.fake.Set(func(f *enginefake.Engine) {
			if len(f.Changes) != changes+1 {
				t.Error("the stop was repeated:", f.Changes)
			}
		})
	}
}

func TestHostThatIsNotConnected(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	web := named(t, r.local, "web")
	r.down()
	testutil.Eventually(t, "the host is gone", func() bool {
		_, err := r.remote.ListContainers(ctx)
		return errors.Is(err, hosts.ErrNotConnected)
	})
	list, err := r.remote.ListContainers(ctx)
	if list != nil || !cerrdefs.IsUnavailable(err) {
		t.Error("containers:", list, err)
	}
	if _, err := r.remote.ListImages(ctx); !errors.Is(err, hosts.ErrNotConnected) {
		t.Error("images:", err)
	}
	// Nothing was sent, so nothing is unknown.
	if err := r.remote.StopContainer(ctx, web.ID); !errors.Is(err, hosts.ErrNotConnected) || errors.Is(err, hostengine.ErrResultUnknown) {
		t.Error("stop:", err)
	}
	if inventory := r.remote.ReadResourceInventory(ctx); inventory.Networks != nil || inventory.Volumes != nil {
		t.Error("an unreachable host has no lists, not empty ones:", inventory)
	}
}

// Credentials for another registry never leave Brine: the pull is refused before
// the host is asked. This engine has no host to ask, so asking would panic.
func TestCredentialedPullIsCheckedBeforeAnythingIsSent(t *testing.T) {
	remote := hostengine.New(nil, "")
	for name, c := range map[string]engine.RegistryPullCredentials{
		"other registry": {Registry: "other.example.com", Username: "u", Password: "p"},
		"upper case":     {Registry: "Registry.example.com", Username: "u", Password: "p"},
		"docker hub":     {Registry: "docker.io", Username: "u", Password: "p"},
		"an address":     {Registry: "10.0.0.1", Username: "u", Password: "p"},
		"no password":    {Registry: "registry.example.com", Username: "u"},
	} {
		rc, err := remote.PullImageWithRegistryCredentials(t.Context(), "registry.example.com/team/app:1", c)
		if rc != nil || !cerrdefs.IsInvalidArgument(err) {
			t.Errorf("%s: %v %v", name, rc, err)
		}
	}
}

// The pages offer a console and registry credentials only where these say so.
func TestRemoteEngineOffersCredentialsAndTheAgentsConsole(t *testing.T) {
	remote := &engine.LifecycleGuard{Engine: hostengine.New(nil, "")}
	local := &engine.LifecycleGuard{Engine: &engine.DockerEngine{}}
	if !engine.Offers[engine.ContainerConsoleOpener](remote) || !engine.Offers[engine.RegistryCredentialPuller](remote) {
		t.Error("the remote engine lost the console or credentials")
	}
	if !engine.Offers[engine.ContainerConsoleOpener](local) || !engine.Offers[engine.RegistryCredentialPuller](local) {
		t.Error("the local engine lost a capability")
	}
	if !engine.Offers[engine.ContainerMetricsReader](remote) || !engine.Offers[engine.ResourceInventoryReader](remote) || !engine.Offers[engine.RestartCountReader](remote) {
		t.Error("the remote engine is missing a reader")
	}
}

// A container's health comes with the list, on this host and through the
// agent, whether the engine reports it in Status (Docker) or in a list of its
// own (Podman).
func TestListHealthLocalAndThroughTheAgent(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*enginefake.Engine)
		want string
	}{
		{"docker unhealthy", func(f *enginefake.Engine) { f.Health = "unhealthy" }, "unhealthy"},
		{"docker starting", func(f *enginefake.Engine) { f.Health = "starting" }, "starting"},
		{"podman unhealthy", func(f *enginefake.Engine) { f.PodmanHealth = "unhealthy" }, "unhealthy"},
		{"podman healthy", func(f *enginefake.Engine) { f.PodmanHealth = "healthy" }, "healthy"},
		{"no healthcheck", func(*enginefake.Engine) {}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			if r.fake == nil {
				t.Skip("a real engine's health is not set by the test")
			}
			r.fake.Set(tc.set)
			for side, e := range map[string]engine.Engine{"local": r.local, "remote": r.remote} {
				list, err := e.ListContainers(t.Context())
				if err != nil {
					t.Fatal(side, err)
				}
				got := ""
				if list[0].HealthStatus != nil {
					got = *list[0].HealthStatus
				}
				if got != tc.want {
					t.Errorf("%s: health %q, want %q", side, got, tc.want)
				}
			}
		})
	}
}

// What a paired host's containers can write to reaches Brine as a yes or no,
// and no path of the host does.
func TestAPairedHostSaysWhichContainersWriteStorage(t *testing.T) {
	r := newRig(t)
	if r.fake == nil {
		t.Skip("needs the fake engine")
	}
	for _, tc := range []struct {
		mount map[string]any
		want  bool
	}{
		{map[string]any{"Type": "bind", "Source": "/srv/app", "Destination": "/data", "RW": true}, true},
		{map[string]any{"Type": "bind", "Source": "/srv/app", "Destination": "/data", "RW": false}, false},
		{map[string]any{"Type": "volume", "Name": "data", "Destination": "/data", "RW": true}, true},
	} {
		r.fake.Set(func(f *enginefake.Engine) { f.Mounts = []map[string]any{tc.mount} })
		list := containers(t, r.remote)
		if len(list) != 1 || list[0].WritesStorage != tc.want || list[0].Mounts != nil {
			t.Errorf("%v: %+v", tc.mount, list)
		}
		same(t, "containers", containers(t, r.local), list)
	}
}
