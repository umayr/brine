package hosttest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/composeproject"
	"github.com/umayr/brine/internal/engine"
)

// ContainerID is the full ID a synthetic container gets from its name.
func ContainerID(name string) string {
	sum := sha256.Sum256([]byte("hosttest/" + name))
	return hex.EncodeToString(sum[:])
}

// Engine is a synthetic container engine behind an agent. The agent in front of
// it is the real one, so access, the managed-container guard and the agent's own
// container behave as on a host. The zero value has no containers.
type Engine struct {
	agenthost.Engine // calls it does not define are not used

	// Busy gives a container's CPU by its name; one not named reads 1.5.
	Busy map[string]float64

	mu          sync.Mutex
	containers  []engine.ContainerInfo
	changes     []string
	lists       int
	calls       int
	logTails    []int
	images      []engine.ImageInfo
	resources   engine.ResourceInventory
	pulls       []string
	credPulls   []engine.RegistryPullCredentials
	removed     []string
	breakPulls  bool
	failPulls   bool
	refusePulls bool

	consoleOpens  []string
	consoleClosed int
	consoleSizes  []string

	// Projects are the Compose projects ReadComposeProjects answers, by name.
	Projects map[string]composeproject.Input
	// DaemonID is the engine's identity.
	DaemonID string
	// ListDelay holds back every list, as a slow host does. It ends when the
	// call's context does.
	ListDelay time.Duration
	// OnList runs as a list arrives, once it is counted, with no lock held.
	OnList func()
	// Down makes every read fail as an engine that is not answering.
	Down bool
	// OnChange runs when a change arrives, before it takes effect, and with no
	// lock held. A test can drop the connection here.
	OnChange func(change, id string)
	// ChangeDelay holds back a change.
	ChangeDelay time.Duration
}

// NewEngine returns an engine with these containers. A container with no ID gets
// one from its name.
func NewEngine(daemonID string, containers ...engine.ContainerInfo) *Engine {
	e := &Engine{DaemonID: daemonID}
	for _, c := range containers {
		e.Add(c)
	}
	return e
}

// Add puts a container on the engine.
func (e *Engine) Add(c engine.ContainerInfo) {
	if c.ID == "" {
		c.ID = ContainerID(c.Name)
	}
	if c.Ports == nil {
		c.Ports = []string{}
	}
	if c.Labels == nil {
		c.Labels = map[string]string{}
	}
	if c.Stack == "" {
		c.Stack = c.Labels["dill.stack"]
	}
	e.mu.Lock()
	e.containers = append(e.containers, c)
	e.mu.Unlock()
}

// Set replaces the container of the same name.
func (e *Engine) Set(c engine.ContainerInfo) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if i := e.find(c.Name); i >= 0 {
		c.ID, c.Ports = e.containers[i].ID, e.containers[i].Ports
		if c.Stack == "" {
			c.Stack = c.Labels["dill.stack"]
		}
		e.containers[i] = c
	}
}

// SetDown turns the engine off and on.
func (e *Engine) SetDown(down bool) { e.mu.Lock(); e.Down = down; e.mu.Unlock() }

// SetListDelay changes how long a list is held back.
func (e *Engine) SetListDelay(d time.Duration) { e.mu.Lock(); e.ListDelay = d; e.mu.Unlock() }

// Changes lists what the engine was asked to do, as "start id", "stop id" and
// "restart id".
func (e *Engine) Changes() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.changes...)
}

// Calls is how many reads of containers, images and resources the engine got.
func (e *Engine) Calls() int { e.mu.Lock(); defer e.mu.Unlock(); return e.calls }

// Lists is how many times the engine was asked for its containers.
func (e *Engine) Lists() int { e.mu.Lock(); defer e.mu.Unlock(); return e.lists }

// LogTails lists the tail of every log request the engine got.
func (e *Engine) LogTails() []int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]int(nil), e.logTails...)
}

// Container returns a copy of one container by ID or name.
func (e *Engine) Container(ref string) (engine.ContainerInfo, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if i := e.find(ref); i >= 0 {
		return e.containers[i], true
	}
	return engine.ContainerInfo{}, false
}

func (e *Engine) find(ref string) int {
	for i, c := range e.containers {
		if c.ID == ref || c.Name == ref {
			return i
		}
	}
	return -1
}

var errDown = fmt.Errorf("the engine is not answering: %w", cerrdefs.ErrUnavailable)

func (e *Engine) ListContainers(ctx context.Context) ([]engine.ContainerInfo, error) {
	e.mu.Lock()
	e.lists++
	e.calls++
	down, delay, arrived := e.Down, e.ListDelay, e.OnList
	e.mu.Unlock()
	if arrived != nil {
		arrived()
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if down {
		return nil, errDown
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]engine.ContainerInfo(nil), e.containers...), nil
}

func (e *Engine) InspectContainer(_ context.Context, ref string) (*engine.ContainerInfo, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls++
	if e.Down {
		return nil, errDown
	}
	i := e.find(ref)
	if i < 0 {
		return nil, cerrdefs.ErrNotFound
	}
	c := e.containers[i]
	return &c, nil
}

func (e *Engine) ReadContainerDetail(ctx context.Context, ref string) (engine.ContainerDetail, error) {
	c, err := e.InspectContainer(ctx, ref)
	if err != nil {
		return engine.ContainerDetail{}, err
	}
	c.Networks = []engine.NetworkAttachment{{Name: "bridge", IPv4: "172.17.0.2"}}
	c.Mounts = []engine.MountAttachment{}
	return engine.ContainerDetail{ContainerInfo: *c}, nil
}

func (e *Engine) ReadComposeProjects(_ context.Context, projects []string) ([]composeproject.Input, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls++
	if e.Down {
		return nil, errDown
	}
	var out []composeproject.Input
	for _, project := range projects {
		out = append(out, e.Projects[project])
	}
	return out, nil
}

func (e *Engine) change(ctx context.Context, verb, ref string) error {
	e.mu.Lock()
	down, delay, hook := e.Down, e.ChangeDelay, e.OnChange
	i := e.find(ref)
	e.mu.Unlock()
	if down {
		return errDown
	}
	if i < 0 {
		return cerrdefs.ErrNotFound
	}
	if hook != nil {
		hook(verb, ref)
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.changes = append(e.changes, verb+" "+ref)
	c := &e.containers[e.find(ref)]
	if verb == "stop" {
		c.State, c.Status = "exited", "Exited (0) 1 second ago"
	} else {
		c.State, c.Status = "running", "Up 1 second"
	}
	return nil
}

func (e *Engine) StartContainer(ctx context.Context, id string) error {
	return e.change(ctx, "start", id)
}
func (e *Engine) StopContainer(ctx context.Context, id string) error {
	return e.change(ctx, "stop", id)
}
func (e *Engine) RestartContainer(ctx context.Context, id string) error {
	return e.change(ctx, "restart", id)
}

// ContainerLogs gives a few lines, and with follow one more every 200 ms.
func (e *Engine) ContainerLogs(ctx context.Context, ref string, follow bool, tail int) (io.ReadCloser, error) {
	return e.logs(ctx, ref, follow, tail, func() string { return "" })
}

// ReadTimedLogs is ContainerLogs with the time before every line.
func (e *Engine) ReadTimedLogs(ctx context.Context, ref string, o engine.LogOptions) (io.ReadCloser, error) {
	return e.logs(ctx, ref, o.Follow, o.Tail, func() string { return time.Now().UTC().Format(time.RFC3339Nano) + " " })
}

func (e *Engine) logs(ctx context.Context, ref string, follow bool, tail int, stamp func() string) (io.ReadCloser, error) {
	e.mu.Lock()
	e.logTails = append(e.logTails, tail)
	i := e.find(ref)
	var name string
	if i >= 0 {
		name = e.containers[i].Name
	}
	e.mu.Unlock()
	if i < 0 {
		return nil, cerrdefs.ErrNotFound
	}
	var lines strings.Builder
	for n := 1; n <= 3; n++ {
		fmt.Fprintf(&lines, "%ssynthetic log line %d from %s\n", stamp(), n, name)
	}
	reader, writer := io.Pipe()
	go func() {
		_, _ = io.WriteString(writer, lines.String())
		if !follow {
			_ = writer.Close()
			return
		}
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		for n := 4; ; n++ {
			select {
			case <-ctx.Done():
				_ = writer.CloseWithError(ctx.Err())
				return
			case <-tick.C:
				if _, err := fmt.Fprintf(writer, "%ssynthetic log line %d from %s\n", stamp(), n, name); err != nil {
					return
				}
			}
		}
	}()
	return reader, nil
}

func (e *Engine) ReadHostDetails(context.Context) (engine.HostDetails, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.Down {
		return engine.HostDetails{}, errDown
	}
	return engine.HostDetails{ID: e.DaemonID, Version: "27.3.1", Hostname: "synthetic", OperatingSystem: "Debian 12", Architecture: "amd64", CPUCount: 2, MemoryTotal: 4 << 30}, nil
}

// ReadPodmanStorage is what tells a Podman engine from another.
func (e *Engine) ReadPodmanStorage(context.Context) (string, uint32, error) {
	return "/" + e.DaemonID, 0, nil
}

func (e *Engine) ReadRestartCounts(_ context.Context, containers []engine.ContainerInfo) map[string]uint64 {
	out := map[string]uint64{}
	for _, c := range containers {
		out[c.ID] = 0
	}
	return out
}

func (e *Engine) ReadContainerMetrics(_ context.Context, ref string) (engine.ContainerMetrics, error) {
	c, ok := e.Container(ref)
	if !ok {
		return engine.ContainerMetrics{}, errors.New("not found")
	}
	cpu, used, limit, rx, tx := 1.5, uint64(64<<20), uint64(512<<20), uint64(1024), uint64(2048)
	if v, ok := e.Busy[c.Name]; ok {
		cpu = v
	}
	return engine.ContainerMetrics{ID: c.ID, State: c.State, SampleAt: time.Now(), SampleAvailable: true,
		CPUPercent: &cpu, MemoryUsage: &used, MemoryLimit: &limit, NetworkRX: &rx, NetworkTX: &tx}, nil
}

func (e *Engine) Close() error { return nil }

// ImageID is the full ID a synthetic image gets from its name.
func ImageID(name string) string {
	sum := sha256.Sum256([]byte("hosttest/image/" + name))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// AddImage puts an image on the engine. An image with no IDs gets them from its
// first tag.
func (e *Engine) AddImage(img engine.ImageInfo) {
	if img.FullID == "" && len(img.Tags) > 0 {
		img.FullID = ImageID(img.Tags[0])
	}
	if img.ID == "" {
		img.ID = strings.TrimPrefix(img.FullID, "sha256:")[:12]
	}
	if img.Tags == nil {
		img.Tags = []string{}
	}
	e.mu.Lock()
	e.images = append(e.images, img)
	e.mu.Unlock()
}

// SetResources sets what the engine reports as its networks and volumes. A nil
// list is one it could not read.
func (e *Engine) SetResources(inv engine.ResourceInventory) {
	e.mu.Lock()
	e.resources = inv
	e.mu.Unlock()
}

// Pulls lists the references the engine was asked to pull.
func (e *Engine) Pulls() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.pulls...)
}

// Removed lists the image IDs the engine was asked to remove.
func (e *Engine) Removed() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.removed...)
}

// BreakPulls makes a pull's progress stream fail after its first line, as a
// connection that drops does.
func (e *Engine) BreakPulls(on bool) { e.mu.Lock(); e.breakPulls = on; e.mu.Unlock() }

// RefusePulls makes the engine answer a pull with a refusal, as it does for a
// wrong login: the request fails with no progress.
func (e *Engine) RefusePulls(on bool) { e.mu.Lock(); e.refusePulls = on; e.mu.Unlock() }

// FailPulls makes pulls fail as Docker and Podman report a refused pull: a normal
// answer with an error record in the progress.
func (e *Engine) FailPulls(on bool) { e.mu.Lock(); e.failPulls = on; e.mu.Unlock() }

func (e *Engine) ListImages(ctx context.Context) ([]engine.ImageInfo, error) {
	e.mu.Lock()
	e.calls++
	delay, down := e.ListDelay, e.Down
	e.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if down {
		return nil, errDown
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]engine.ImageInfo{}, e.images...), nil
}

func (e *Engine) PullImage(_ context.Context, ref string) (io.ReadCloser, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.Down {
		return nil, errDown
	}
	e.pulls = append(e.pulls, ref)
	if e.refusePulls {
		return nil, fmt.Errorf("refused synthetic-registry-text: %w", cerrdefs.ErrUnauthenticated)
	}
	if e.failPulls {
		return io.NopCloser(strings.NewReader("{\"status\":\"Trying to pull\"}\n{\"errorDetail\":{\"message\":\"synthetic-registry-text\"},\"error\":\"synthetic-registry-text\"}\n")), nil
	}
	if e.breakPulls {
		reader, writer := io.Pipe()
		go func() {
			_, _ = io.WriteString(writer, "{\"status\":\"Pulling from synthetic\"}\n")
			_ = writer.CloseWithError(errors.New("connection lost"))
		}()
		return reader, nil
	}
	e.images = append(e.images, engine.ImageInfo{ID: strings.TrimPrefix(ImageID(ref), "sha256:")[:12], FullID: ImageID(ref), Tags: []string{ref}, Size: 7 << 20, Created: time.Now()})
	return io.NopCloser(strings.NewReader("{\"status\":\"Pulling from synthetic\"}\n{\"status\":\"Download complete\"}\n")), nil
}

// PullImageWithRegistryCredentials is a pull that carries credentials. It keeps
// what it was given so a test can check what reached the engine.
func (e *Engine) PullImageWithRegistryCredentials(ctx context.Context, ref string, c engine.RegistryPullCredentials) (io.ReadCloser, error) {
	e.mu.Lock()
	e.credPulls = append(e.credPulls, c)
	e.mu.Unlock()
	return e.PullImage(ctx, ref)
}

// CredentialPulls is the credentials engine pulls were given, in order.
func (e *Engine) CredentialPulls() []engine.RegistryPullCredentials {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]engine.RegistryPullCredentials(nil), e.credPulls...)
}

func (e *Engine) RemoveImage(_ context.Context, ref string, _ bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.Down {
		return errDown
	}
	for i, img := range e.images {
		if img.FullID == ref || img.ID == ref {
			e.removed = append(e.removed, img.FullID)
			e.images = append(e.images[:i], e.images[i+1:]...)
			return nil
		}
	}
	return cerrdefs.ErrNotFound
}

func (e *Engine) ReadResourceInventory(context.Context) engine.ResourceInventory {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls++
	if e.Down {
		return engine.ResourceInventory{}
	}
	out := e.resources
	out.Networks = slices.Clone(out.Networks)
	return out
}

// Routes are the host routes the engine reports, besides its networks.
func (e *Engine) HostRoutes(context.Context, string) ([]engine.Route, error) {
	return []engine.Route{{Prefix: netip.MustParsePrefix("192.168.1.0/24"), Interface: "eth0"}}, nil
}

func (e *Engine) CreateNetwork(_ context.Context, spec engine.NetworkSpec) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	made := engine.NetworkResource{ID: ContainerID(spec.Name), Name: spec.Name, Driver: "bridge", Scope: "local", Containers: []string{}, MadeByBrine: true}
	if spec.Subnet != "" {
		made.Subnets = []string{spec.Subnet}
	}
	e.resources.Networks = append(slices.Clone(e.resources.Networks), made)
	return nil
}

func (e *Engine) RemoveNetwork(_ context.Context, id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	before := len(e.resources.Networks)
	e.resources.Networks = slices.DeleteFunc(slices.Clone(e.resources.Networks), func(n engine.NetworkResource) bool { return n.ID == id })
	if len(e.resources.Networks) == before {
		return cerrdefs.ErrNotFound
	}
	return nil
}

// ConsoleOpens is the ID of every container the engine opened a console in. The
// shell answers with what it is sent, in upper case, so that a test can tell the
// two directions apart.
func (e *Engine) ConsoleOpens() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.consoleOpens...)
}

// ConsoleClosed is the number of consoles that were closed.
func (e *Engine) ConsoleClosed() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.consoleClosed
}

// OpenContainerConsole opens a console, or refuses as the real engine does,
// for a container that is not running or that mounts the engine socket.
func (e *Engine) OpenContainerConsole(ctx context.Context, id string) (io.ReadWriteCloser, error) {
	c, err := e.InspectContainer(ctx, id)
	if err != nil || c.ID != id {
		return nil, engine.ErrConsoleUnavailable
	}
	if !engine.ConsoleCandidate(c) {
		return nil, engine.ErrConsoleNotRunning
	}
	for _, m := range c.Mounts {
		if m.Destination == "/var/run/docker.sock" {
			return nil, engine.ErrConsoleEngineSocket
		}
	}
	client, shell := net.Pipe()
	e.mu.Lock()
	e.consoleOpens = append(e.consoleOpens, id)
	e.mu.Unlock()
	go func() {
		defer shell.Close()
		buf := make([]byte, 512)
		for {
			n, err := shell.Read(buf)
			if n > 0 {
				if _, werr := shell.Write([]byte(strings.ToUpper(string(buf[:n])))); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	return &countedConsole{Conn: client, e: e}, nil
}

type countedConsole struct {
	net.Conn
	e    *Engine
	once sync.Once
}

// ConsoleSizes is every terminal size a console was given, as "COLUMNSxROWS".
func (e *Engine) ConsoleSizes() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.consoleSizes...)
}

func (c *countedConsole) ResizeConsole(_ context.Context, columns, rows uint) error {
	c.e.mu.Lock()
	defer c.e.mu.Unlock()
	c.e.consoleSizes = append(c.e.consoleSizes, fmt.Sprintf("%dx%d", columns, rows))
	return nil
}

func (c *countedConsole) Close() error {
	c.once.Do(func() {
		c.e.mu.Lock()
		c.e.consoleClosed++
		c.e.mu.Unlock()
	})
	return c.Conn.Close()
}
