package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/docker/go-connections/nat"
	"github.com/docker/go-units"

	dillhost "github.com/umayr/brine/dill/host"
)

// DockerEngine implements Engine using the Docker SDK.
type DockerEngine struct {
	cli *client.Client

	reads Reads

	restartMu    sync.Mutex
	restartCache map[string]restartSample

	// modes are the network modes of containers whose engine does not list them.
	modesMu  sync.Mutex
	modes    map[string]string
	killedMu sync.Mutex
	killed   map[string]killedAnswer
	// killedWait replaces killedTimeout, if set, so that a test's reads are
	// not cut off on a busy machine.
	killedWait time.Duration

	// podmanAskAfter is when the engine may next be asked for Podman's list
	// (Unix nanoseconds; 0: any time): notPodmanFor after it answered that it
	// has none (Docker), podmanBackoff after the list failed or stalled.
	podmanAskAfter atomic.Int64
}

// NewDockerEngineWithHost creates a Docker-compatible Engine using an explicit
// host URI. Docker and Podman both expose Docker-compatible API sockets. Every
// call to one that is too old fails (see [dillhost.NewDockerClient]).
func NewDockerEngineWithHost(host string) (*DockerEngine, error) {
	cli, err := dillhost.NewDockerClient(host)
	if err != nil {
		return nil, fmt.Errorf("container engine client: %w", err)
	}
	return &DockerEngine{cli: cli}, nil
}

func DefaultHost(kind string) string {
	switch kind {
	case "podman":
		if socket := os.Getenv("PODMAN_SOCKET"); socket != "" {
			return normalizeHost(socket)
		}
		if dockerHost := os.Getenv("DOCKER_HOST"); dockerHost != "" {
			return dockerHost
		}
		if socket := podmanMachineSocket(); socket != "" {
			return normalizeHost(socket)
		}
		return podmanSocket(os.Geteuid(), os.Getenv("XDG_RUNTIME_DIR"))
	default:
		if dockerHost := os.Getenv("DOCKER_HOST"); dockerHost != "" {
			return dockerHost
		}
		return "unix:///var/run/docker.sock"
	}
}

// InContainer reports whether this process runs in a container.
func InContainer() bool {
	for _, mark := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(mark); err == nil {
			return true
		}
	}
	return false
}

// podmanSocket is the system's socket for root, whose XDG_RUNTIME_DIR sudo may
// have kept from another user, and else the one in the user's runtime folder.
func podmanSocket(uid int, runtimeDir string) string {
	switch {
	case uid == 0:
		return "unix:///run/podman/podman.sock"
	case runtimeDir != "":
		return "unix://" + runtimeDir + "/podman/podman.sock"
	}
	return fmt.Sprintf("unix:///run/user/%d/podman/podman.sock", uid)
}

func normalizeHost(socket string) string {
	if strings.Contains(socket, "://") {
		return socket
	}
	return "unix://" + socket
}

func podmanMachineSocket() string {
	out, err := exec.Command("podman", "machine", "inspect", "--format", "{{.ConnectionInfo.PodmanSocket.Path}}").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (e *DockerEngine) ListContainers(ctx context.Context) ([]ContainerInfo, error) {
	if !IsSharedRead(ctx) {
		return e.listContainers(ctx)
	}
	list, err := Share(&e.reads, ctx, "containers", e.listContainers)
	// Callers add to the rows they are given.
	return slices.Clone(list), err
}

func (e *DockerEngine) listContainers(ctx context.Context) ([]ContainerInfo, error) {
	asked := time.Now().Round(0)
	list, err := e.cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	out := make([]ContainerInfo, 0, len(list))
	modes := make([]string, 0, len(list))
	for _, c := range list {
		out = append(out, toContainerInfo(c))
		modes = append(modes, c.HostConfig.NetworkMode)
	}
	e.fillHealth(ctx, out)
	e.settleStates(ctx, out)
	e.explainKilled(ctx, out, asked)
	e.readNetworks(ctx, out, modes)
	return out, nil
}

// settleStates reads the restart count of each container that may be between
// restarts, which the list does not carry, and settles their states.
func (e *DockerEngine) settleStates(ctx context.Context, out []ContainerInfo) {
	var unsettled []ContainerInfo
	for _, c := range out {
		if c.State == "running" && startedRecently(c.Status) || c.State == "stopped" {
			unsettled = append(unsettled, c)
		}
	}
	if len(unsettled) == 0 {
		return
	}
	counts := e.ReadRestartCounts(ctx, unsettled)
	for i := range out {
		if n, ok := counts[out[i].ID]; ok {
			out[i].RestartCount = &n
		}
		settleState(&out[i])
	}
}

// fillHealth fills in the health of running containers the list's Status
// left without one, from Podman's own list: its Docker-compatible list leaves
// health out of Status, and sends it only to clients of a newer API than this
// one. An engine with no such list is Docker, where Status carries the health
// of every container that has a healthcheck, and it is not asked again. Any
// other failure leaves the health unknown, as it was.
func (e *DockerEngine) fillHealth(ctx context.Context, out []ContainerInfo) {
	if after := e.podmanAskAfter.Load(); after != 0 && time.Now().UnixNano() < after {
		return
	}
	if !slices.ContainsFunc(out, func(c ContainerInfo) bool { return c.State == "running" && c.HealthStatus == nil }) {
		return
	}
	// The list it adds to has already answered: a Podman list that stalls
	// leaves the health unknown, never the list waiting. Many callers have no
	// deadline of their own.
	ctx, cancel := context.WithTimeout(ctx, podmanHealthTimeout)
	defer cancel()
	// Until the list has been read, a failure or a stall holds off the next
	// ask, so a Podman engine whose list is slow costs one budget a minute,
	// not one on every list.
	ok := false
	defer func() {
		if !ok {
			e.podmanAskAfter.Store(time.Now().Add(podmanBackoff).UnixNano())
		}
	}()
	response, err := e.podmanGet(ctx, "containers/json?all=true")
	if err != nil {
		return
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		ok = true
		e.podmanAskAfter.Store(time.Now().Add(notPodmanFor).UnixNano())
		return
	}
	var list []struct {
		ID       string   `json:"Id"`
		Status   string   `json:"Status"` // Podman's list: the health, or empty
		Networks []string // none for one that shares a network or has the host's
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(response.Body, 32<<20)).Decode(&list) != nil {
		return
	}
	ok = true
	health := make(map[string]string, len(list))
	for _, c := range list {
		if c.Status == "healthy" || c.Status == "unhealthy" || c.Status == "starting" {
			health[c.ID] = c.Status
		}
		if len(c.Networks) > 0 {
			e.keepMode(c.ID, ownNetwork)
		}
	}
	for i := range out {
		if s, ok := health[out[i].ID]; ok && out[i].HealthStatus == nil {
			out[i].HealthStatus = &s
		}
	}
}

// podmanHealthTimeout bounds the Podman list that fillHealth asks for;
// podmanBackoff is how long it is not asked again after it failed or
// stalled, and notPodmanFor after the engine answered it has none (an address
// can come to serve another engine). Meanwhile health from it is unknown.
var (
	podmanHealthTimeout = time.Second
	podmanBackoff       = time.Minute
	notPodmanFor        = 10 * time.Minute
)

// healthOfStatus is the health a Docker list's Status carries, as in
// "Up 21 seconds (unhealthy)", "Up 2 hours (healthy)" or "Up 3 seconds
// (health: starting)". Nil when it carries none.
func healthOfStatus(status string) *string {
	var s string
	switch {
	case strings.HasSuffix(status, "(unhealthy)"):
		s = "unhealthy"
	case strings.HasSuffix(status, "(healthy)"):
		s = "healthy"
	case strings.HasSuffix(status, "(health: starting)"):
		s = "starting"
	default:
		return nil
	}
	return &s
}

func (e *DockerEngine) InspectContainer(ctx context.Context, id string) (*ContainerInfo, error) {
	info, got, err := e.inspect(ctx, id)
	if err != nil || got.ContainerJSONBase == nil || got.HostConfig == nil {
		return info, err
	}
	if ref, shares := strings.CutPrefix(string(got.HostConfig.NetworkMode), "container:"); shares {
		info.NetworkOf = ref
		var owner *ContainerInfo
		if other, _, err := e.inspect(ctx, ref); err == nil {
			info.NetworkOf, owner = other.ID, other
		} else if !cerrdefs.IsNotFound(err) {
			return info, nil // not known, so not said to be lost
		}
		info.CutOff = e.cutOff(ctx, info.ID, info.State, owner)
	}
	return info, nil
}

func (e *DockerEngine) inspect(ctx context.Context, id string) (*ContainerInfo, container.InspectResponse, error) {
	resp, err := e.cli.ContainerInspect(ctx, id)
	if err != nil {
		return nil, resp, fmt.Errorf("inspect container %s: %w", id, err)
	}
	if resp.ContainerJSONBase == nil || resp.Config == nil || resp.State == nil || resp.NetworkSettings == nil {
		return nil, resp, fmt.Errorf("container inspection unavailable")
	}
	info := &ContainerInfo{
		ImageID: resp.Image,
		ID:      resp.ID,
		Name:    strings.TrimPrefix(resp.Name, "/"),
		Image:   resp.Config.Image,
		State:   resp.State.Status,
		Status:  resp.State.Status,
		Ports:   inspectPorts(resp.NetworkSettings.Ports),
		Labels:  resp.Config.Labels,
		Stack:   resp.Config.Labels["dill.stack"],
	}
	if created, err := time.Parse(time.RFC3339Nano, resp.Created); err == nil {
		info.Created = created
	}
	if grace := resp.Config.StopTimeout; grace != nil {
		info.StopGrace = time.Duration(max(*grace, 0)) * time.Second
	}
	if networks := resp.NetworkSettings.Networks; networks != nil {
		info.Networks = make([]NetworkAttachment, 0, len(networks))
		for name, endpoint := range networks {
			attachment := NetworkAttachment{Name: name}
			if endpoint != nil {
				attachment.IPv4 = endpoint.IPAddress
				attachment.IPv6 = endpoint.GlobalIPv6Address
			}
			info.Networks = append(info.Networks, attachment)
		}
		sort.Slice(info.Networks, func(i, j int) bool { return info.Networks[i].Name < info.Networks[j].Name })
	}
	if resp.Mounts != nil {
		info.Mounts = make([]MountAttachment, 0, len(resp.Mounts))
		for _, mount := range resp.Mounts {
			info.HoldsStorage = info.HoldsStorage || holdsStorage(mount.Destination)
			info.Mounts = append(info.Mounts, MountAttachment{
				Destination: mount.Destination, Type: string(mount.Type), Volume: mount.Name, Writable: mount.RW, Source: mount.Source,
			})
		}
		sort.SliceStable(info.Mounts, func(i, j int) bool { return info.Mounts[i].Destination < info.Mounts[j].Destination })
	}
	// As settleState does for a listed one.
	since := resp.State.StartedAt
	if info.State == "stopped" {
		since = resp.State.FinishedAt
	}
	at, err := time.Parse(time.RFC3339Nano, since)
	switch again := err == nil && resp.RestartCount > 0 && time.Since(at) < steadyAfter; {
	case again && (info.State == "running" || info.State == "stopped"):
		info.State, info.Status = "restarting", "restarting"
	case info.State == "stopped":
		info.State, info.Status = "exited", "exited"
	}
	if info.State == "exited" {
		// In the words of the list, which every page and rule reads.
		info.Status = fmt.Sprintf("Exited (%d)", resp.State.ExitCode)
		if ended, err := time.Parse(time.RFC3339Nano, resp.State.FinishedAt); err == nil && !ended.IsZero() {
			info.Status += " " + units.HumanDuration(time.Since(ended)) + " ago"
		}
		one := []ContainerInfo{*info}
		e.explainKilled(ctx, one, time.Time{})
		info.Killed = one[0].Killed
	}
	configured := resp.Config.Healthcheck != nil && len(resp.Config.Healthcheck.Test) > 0 && resp.Config.Healthcheck.Test[0] != "NONE"
	info.HealthConfigured = &configured
	if resp.State.Health != nil {
		status := resp.State.Health.Status
		info.HealthStatus = &status
	}
	return info, resp, nil
}

func (e *DockerEngine) StartContainer(ctx context.Context, id string) error {
	defer Changing()()
	return e.cli.ContainerStart(ctx, id, container.StartOptions{})
}

func (e *DockerEngine) StopContainer(ctx context.Context, id string) error {
	defer Changing()()
	// No timeout: the engine gives a container the grace it was made with.
	return e.cli.ContainerStop(ctx, id, container.StopOptions{})
}

func (e *DockerEngine) RestartContainer(ctx context.Context, id string) error {
	defer Changing()()
	// Podman restarts without any grace when it is told none.
	made, err := e.cli.ContainerInspect(ctx, id)
	if err != nil {
		return err
	}
	return e.cli.ContainerRestart(ctx, id, container.StopOptions{Timeout: made.Config.StopTimeout})
}

func (e *DockerEngine) ContainerLogs(ctx context.Context, id string, follow bool, tail int) (io.ReadCloser, error) {
	return e.containerLogs(ctx, id, false, LogOptions{Follow: follow, Tail: tail})
}

// ReadTimedLogs implements TimedLogReader.
func (e *DockerEngine) ReadTimedLogs(ctx context.Context, id string, o LogOptions) (io.ReadCloser, error) {
	return e.containerLogs(ctx, id, true, o)
}

func (e *DockerEngine) containerLogs(ctx context.Context, id string, times bool, o LogOptions) (io.ReadCloser, error) {
	opts := container.LogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Follow:     o.Follow,
		Tail:       "all",
		Timestamps: times,
	}
	if o.Tail > 0 {
		opts.Tail = strconv.Itoa(o.Tail)
	}
	if !o.Since.IsZero() {
		opts.Since = o.Since.UTC().Format(time.RFC3339Nano)
	}
	if !o.Until.IsZero() {
		opts.Until = o.Until.UTC().Format(time.RFC3339Nano)
	}
	rc, err := e.cli.ContainerLogs(ctx, id, opts)
	if err != nil {
		return nil, err
	}

	inspect, err := e.cli.ContainerInspect(ctx, id)
	if err != nil {
		rc.Close()
		return nil, err
	}
	if inspect.Config != nil && inspect.Config.Tty {
		return rc, nil
	}

	pr, pw := io.Pipe()
	go func() {
		defer rc.Close()
		_, err := stdcopy.StdCopy(pw, pw, rc)
		_ = pw.CloseWithError(err)
	}()
	return pr, nil
}

func (e *DockerEngine) ListImages(ctx context.Context) ([]ImageInfo, error) {
	if !IsSharedRead(ctx) {
		return e.listImages(ctx)
	}
	images, err := Share(&e.reads, ctx, "images", e.listImages)
	return slices.Clone(images), err
}

func (e *DockerEngine) listImages(ctx context.Context) ([]ImageInfo, error) {
	list, err := e.cli.ImageList(ctx, image.ListOptions{All: false})
	if err != nil {
		return nil, fmt.Errorf("list images: %w", err)
	}
	out := make([]ImageInfo, 0, len(list))
	for _, img := range list {
		id, full := img.ID, img.ID
		if strings.HasPrefix(id, "sha256:") {
			id = id[7:min(19, len(id))]
		}
		out = append(out, ImageInfo{
			ID:      id,
			FullID:  full,
			Tags:    img.RepoTags,
			Size:    img.Size,
			Created: time.Unix(img.Created, 0),
			Version: imageVersion(img.Labels["org.opencontainers.image.version"]),
		})
	}
	return out, nil
}

// imageVersion keeps a label to what can be shown as a version.
func imageVersion(label string) string {
	if len(label) > 64 || strings.ContainsFunc(label, unicode.IsControl) {
		return ""
	}
	return label
}

func (e *DockerEngine) PullImage(ctx context.Context, ref string) (io.ReadCloser, error) {
	Changed()
	progress, err := e.cli.ImagePull(ctx, ref, image.PullOptions{})
	if err != nil {
		return nil, err
	}
	// The pull has ended when its progress is closed.
	return pulling(progress), nil
}

// lastPull is when this process last began or ended a pull, for a removal to
// tell that an image may have been pulled since its review.
var lastPull atomic.Int64

// LastPull is when this process last began or ended a pull, or zero.
func LastPull() time.Time {
	if n := lastPull.Load(); n != 0 {
		return time.Unix(0, n)
	}
	return time.Time{}
}

func notePull() { lastPull.Store(time.Now().UnixNano()) }

func pulling(stream io.ReadCloser) io.ReadCloser {
	notePull()
	return changedOnClose{stream}
}

type changedOnClose struct{ io.ReadCloser }

func (c changedOnClose) Close() error {
	defer Changed()
	defer notePull()
	return c.ReadCloser.Close()
}

func (e *DockerEngine) RemoveImage(ctx context.Context, id string, force bool) error {
	defer Changing()()
	_, err := e.cli.ImageRemove(ctx, id, image.RemoveOptions{Force: force, PruneChildren: false})
	return err
}

func (e *DockerEngine) Close() error {
	return e.cli.Close()
}

// holdsStorage reports whether a mount is a marker file that Dill gives a
// container so that it does not start without its storage.
func holdsStorage(target string) bool { return strings.HasPrefix(target, "/.dill/storage/") }

// toContainerInfo converts a Docker API container summary to our ContainerInfo type.
func toContainerInfo(c container.Summary) ContainerInfo {
	name := ""
	if len(c.Names) > 0 {
		name = strings.TrimPrefix(c.Names[0], "/")
	}
	ports := make([]string, 0, len(c.Ports))
	for _, p := range c.Ports {
		if p.PublicPort != 0 {
			ports = append(ports, fmt.Sprintf("%s:%d->%d/%s", p.IP, p.PublicPort, p.PrivatePort, p.Type))
		}
	}
	var created time.Time
	if c.Created > 0 {
		created = time.Unix(c.Created, 0)
	}
	var mounted []string
	holds, writes := false, false
	for _, m := range c.Mounts {
		holds = holds || holdsStorage(m.Destination)
		writes = writes || writesStorage(m)
		if m.Type == mount.TypeImage {
			mounted = append(mounted, cmp.Or(m.Name, m.Source))
		}
	}
	return ContainerInfo{
		Created:       created,
		ImageID:       c.ImageID,
		ImageMounts:   mounted,
		HoldsStorage:  holds,
		WritesStorage: writes,
		ID:            c.ID,
		Name:          name,
		Image:         c.Image,
		State:         c.State,
		Status:        c.Status,
		Ports:         ports,
		Labels:        c.Labels,
		Stack:         c.Labels["dill.stack"],
		// This API version's list has no health field; Docker puts it in
		// Status.
		HealthStatus: healthOfStatus(c.Status),
	}
}

func inspectPorts(ports nat.PortMap) []string {
	out := make([]string, 0, len(ports))
	for port, bindings := range ports {
		if len(bindings) == 0 {
			out = append(out, string(port))
			continue
		}
		for _, binding := range bindings {
			host := binding.HostIP
			if host == "" {
				host = "0.0.0.0"
			}
			if binding.HostPort != "" {
				out = append(out, fmt.Sprintf("%s:%s->%s", host, binding.HostPort, port))
			} else {
				out = append(out, string(port))
			}
		}
	}
	return out
}

// stackContainers returns containers filtered by dill.stack label.
func stackContainers(ctx context.Context, cli *client.Client, stackName string) ([]ContainerInfo, error) {
	f := filters.NewArgs(filters.Arg("label", "dill.stack="+stackName))
	list, err := cli.ContainerList(ctx, container.ListOptions{All: true, Filters: f})
	if err != nil {
		return nil, err
	}
	out := make([]ContainerInfo, 0, len(list))
	for _, c := range list {
		out = append(out, toContainerInfo(c))
	}
	return out, nil
}

// StackContainers returns containers belonging to a dill stack.
func (e *DockerEngine) StackContainers(ctx context.Context, stackName string) ([]ContainerInfo, error) {
	out, err := stackContainers(ctx, e.cli, stackName)
	if err == nil {
		e.fillHealth(ctx, out)
	}
	return out, err
}
