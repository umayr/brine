package engine

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/docker/go-connections/nat"
)

// DockerEngine implements Engine using the Docker SDK.
type DockerEngine struct {
	cli *client.Client

	restartMu    sync.Mutex
	restartCache map[string]restartSample
}

// NewDockerEngineWithHost creates a Docker-compatible Engine using an explicit
// host URI. Docker and Podman both expose Docker-compatible API sockets.
func NewDockerEngineWithHost(host string) (*DockerEngine, error) {
	opts := []client.Opt{client.WithAPIVersionNegotiation()}
	if host != "" {
		opts = append(opts, client.WithHost(host))
	} else {
		opts = append(opts, client.FromEnv)
	}
	cli, err := client.NewClientWithOpts(opts...)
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
		if runtimeDir := os.Getenv("XDG_RUNTIME_DIR"); runtimeDir != "" {
			return "unix://" + runtimeDir + "/podman/podman.sock"
		}
		return fmt.Sprintf("unix:///run/user/%d/podman/podman.sock", os.Getuid())
	default:
		if dockerHost := os.Getenv("DOCKER_HOST"); dockerHost != "" {
			return dockerHost
		}
		return "unix:///var/run/docker.sock"
	}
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
	list, err := e.cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	out := make([]ContainerInfo, 0, len(list))
	for _, c := range list {
		out = append(out, toContainerInfo(c))
	}
	return out, nil
}

func (e *DockerEngine) InspectContainer(ctx context.Context, id string) (*ContainerInfo, error) {
	info, _, err := e.inspect(ctx, id)
	return info, err
}

// BindSources is the host paths a container bind mounts, and nothing else of its
// mounts. They are not part of what Brine shows: only the check of where a stack's
// data is reads them.
func (e *DockerEngine) BindSources(ctx context.Context, id string) ([]string, error) {
	resp, err := e.cli.ContainerInspect(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("inspect container %s: %w", id, err)
	}
	var sources []string
	for _, m := range resp.Mounts {
		if m.Type == "bind" && m.Source != "" {
			sources = append(sources, m.Source)
		}
	}
	sort.Strings(sources)
	return sources, nil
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
			info.Mounts = append(info.Mounts, MountAttachment{
				Destination: mount.Destination, Type: string(mount.Type), Volume: mount.Name, Writable: mount.RW,
			})
		}
		sort.SliceStable(info.Mounts, func(i, j int) bool { return info.Mounts[i].Destination < info.Mounts[j].Destination })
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
	return e.cli.ContainerStart(ctx, id, container.StartOptions{})
}

func (e *DockerEngine) StopContainer(ctx context.Context, id string) error {
	timeout := 10
	return e.cli.ContainerStop(ctx, id, container.StopOptions{Timeout: &timeout})
}

func (e *DockerEngine) RestartContainer(ctx context.Context, id string) error {
	timeout := 10
	return e.cli.ContainerRestart(ctx, id, container.StopOptions{Timeout: &timeout})
}

func (e *DockerEngine) ContainerLogs(ctx context.Context, id string, follow bool, tail int) (io.ReadCloser, error) {
	tailStr := "all"
	if tail > 0 {
		tailStr = fmt.Sprintf("%d", tail)
	}
	opts := container.LogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Follow:     follow,
		Tail:       tailStr,
		Timestamps: false,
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
		})
	}
	return out, nil
}

func (e *DockerEngine) PullImage(ctx context.Context, ref string) (io.ReadCloser, error) {
	return e.cli.ImagePull(ctx, ref, image.PullOptions{})
}

func (e *DockerEngine) RemoveImage(ctx context.Context, id string, force bool) error {
	_, err := e.cli.ImageRemove(ctx, id, image.RemoveOptions{Force: force, PruneChildren: false})
	return err
}

func (e *DockerEngine) Close() error {
	return e.cli.Close()
}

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
	return ContainerInfo{
		Created: created,
		ImageID: c.ImageID,
		ID:      c.ID,
		Name:    name,
		Image:   c.Image,
		State:   c.State,
		Status:  c.Status,
		Ports:   ports,
		Labels:  c.Labels,
		Stack:   c.Labels["dill.stack"],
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
	return stackContainers(ctx, e.cli, stackName)
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
