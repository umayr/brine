package orchestrator

// What a take-over needs of containers Dill did not make: reading all of them,
// switching their restart policy and stopping them within a limit.

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/containers/podman/v5/pkg/bindings"
	"github.com/containers/podman/v5/pkg/bindings/containers"
	"github.com/containers/podman/v5/pkg/domain/entities/types"
	"github.com/docker/docker/api/types/container"

	"github.com/umayr/brine/dill/internal/config"
)

// HostContainer is a container of the engine, whoever made it.
type HostContainer struct {
	ID, Name, Image string
	Labels          map[string]string
	// Running is also true of a paused or restarting one.
	Running, AutoRemove bool
	StartedAt           time.Time
	Restarts            int           // times the engine has restarted it
	StopTimeout         time.Duration // ten seconds when none was set, or [NoStopLimit]
	Restart             string
	RestartRetries      int
	RestartFixed        bool // the engine cannot change its restart policy
	NetworkMode         string
	// Ports are the host ports it is set to publish, also while it is stopped.
	Ports []PublishedPort
	// Mounts have as Source the volume's name or the bind's path.
	Mounts []config.VolumeMount
}

// takenSuffix marks a container that gave way to a service's. Its labels cannot
// be changed, so the name says it.
const takenSuffix = ".dill-taken-over"

// TakenName is the name a taken over container has.
func TakenName(name string) string { return name + takenSuffix }

// IsTakenName reports whether a container was set aside by a take-over.
func IsTakenName(name string) bool { return strings.HasSuffix(name, takenSuffix) }

// SystemdUnit is the unit that runs a container, such as a Quadlet one, or "".
// podman-compose names a unit on every container, installed or not.
func SystemdUnit(labels map[string]string) string {
	if unit := labels[systemdUnitLabel]; !strings.HasPrefix(unit, "podman-compose@") {
		return unit
	}
	return ""
}

// Hiding is an engine as it is to plan a take-over with: the containers that
// are taken over are not there, so their services are created.
type Hiding struct {
	Engine
	IDs map[string]bool
}

// InspectConfig says of a hidden container that there is none.
func (h Hiding) InspectConfig(ctx context.Context, name string) (*LiveConfig, error) {
	live, err := h.Engine.InspectConfig(ctx, name)
	if err == nil && live != nil && h.IDs[live.ID] {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	return live, err
}

func (d *DockerEngine) ListHostContainers(ctx context.Context) ([]HostContainer, error) {
	list, err := d.cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, err
	}
	var out []HostContainer
	for _, c := range list {
		info, err := d.cli.ContainerInspect(ctx, c.ID)
		if cerrdefs.IsNotFound(err) {
			continue // gone since the list
		}
		if err != nil {
			return nil, err
		}
		if info.Config == nil || info.State == nil || info.HostConfig == nil {
			return nil, fmt.Errorf("container %s: the engine's answer is incomplete", c.ID)
		}
		item := HostContainer{ID: info.ID, Name: strings.TrimPrefix(info.Name, "/"), Image: info.Config.Image, Labels: info.Config.Labels,
			Running:    info.State.Running || info.State.Restarting || info.State.Paused,
			AutoRemove: info.HostConfig.AutoRemove, StopTimeout: stopGrace(info.Config.StopTimeout), Restarts: info.RestartCount,
			Restart: string(info.HostConfig.RestartPolicy.Name), RestartRetries: info.HostConfig.RestartPolicy.MaximumRetryCount,
			NetworkMode: string(info.HostConfig.NetworkMode)}
		item.StartedAt, _ = time.Parse(time.RFC3339Nano, info.State.StartedAt)
		for port, bindings := range info.HostConfig.PortBindings {
			for _, binding := range bindings {
				item.Ports = appendBound(item.Ports, item.Name, string(port), binding.HostPort)
			}
		}
		for _, m := range info.Mounts {
			item.Mounts = append(item.Mounts, hostMount(string(m.Type), m.Name, m.Source, m.Destination, m.RW))
		}
		out = append(out, item)
	}
	return out, nil
}

func (p *PodmanEngine) ListHostContainers(ctx context.Context) ([]HostContainer, error) {
	all := true
	list, err := containers.List(p.operationContext(ctx), &containers.ListOptions{All: &all})
	if err != nil {
		return nil, err
	}
	version := bindings.ServiceVersion(p.conn)
	fixed := version.Major < 5 || version.Major == 5 && version.Minor < 1 // see SetRestartPolicy
	var out []HostContainer
	for _, c := range list {
		data, err := p.inspectListed(ctx, c.ID)
		if podmanNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if data.Config == nil || data.State == nil || data.HostConfig == nil {
			return nil, fmt.Errorf("container %s: the engine's answer is incomplete", c.ID)
		}
		timeout := int(data.Config.StopTimeout)
		item := HostContainer{ID: data.ID, Name: data.Name, Image: data.ImageName, Labels: data.Config.Labels,
			Running:    data.State.Running || data.State.Restarting || data.State.Paused,
			AutoRemove: data.HostConfig.AutoRemove, StartedAt: data.State.StartedAt, StopTimeout: stopGrace(&timeout),
			NetworkMode: data.HostConfig.NetworkMode, Restarts: int(data.RestartCount)}
		for port, bindings := range data.HostConfig.PortBindings {
			for _, binding := range bindings {
				item.Ports = appendBound(item.Ports, item.Name, port, binding.HostPort)
			}
		}
		if policy := data.HostConfig.RestartPolicy; policy != nil {
			item.Restart, item.RestartRetries = policy.Name, int(policy.MaximumRetryCount)
			item.RestartFixed = fixed && cmp.Or(policy.Name, "no") != "no"
		}
		for _, m := range data.Mounts {
			item.Mounts = append(item.Mounts, hostMount(m.Type, m.Name, m.Source, m.Destination, m.RW))
		}
		out = append(out, item)
	}
	return out, nil
}

// NoStopLimit is the stop time of a container that is waited for as long as it
// takes.
const NoStopLimit time.Duration = -1

// stopGrace is a container's own stop time, ten seconds, as the engines have it,
// when none was set.
func stopGrace(seconds *int) time.Duration {
	switch {
	case seconds == nil:
		return 10 * time.Second
	case *seconds < 0 || *seconds > math.MaxInt32:
		return NoStopLimit
	}
	return time.Duration(*seconds) * time.Second
}

// appendBound adds the host port of a binding of "80/tcp", if it names one.
func appendBound(ports []PublishedPort, name, inside, host string) []PublishedPort {
	n, err := strconv.Atoi(host)
	if err != nil || n == 0 {
		return ports
	}
	_, protocol, _ := strings.Cut(inside, "/")
	return append(ports, PublishedPort{Container: name, Port: n, Protocol: cmp.Or(protocol, "tcp")})
}

// SystemFolder reports a host folder that holds the system, not an app's data.
// Containers ordinarily share these.
func SystemFolder(source string) bool {
	source = path.Clean(source)
	return slices.ContainsFunc([]string{"/dev", "/etc", "/proc", "/run", "/sys", "/usr", "/var/run"}, func(folder string) bool {
		return source == folder || strings.HasPrefix(source, folder+"/")
	})
}

func hostMount(kind, name, source, target string, writable bool) config.VolumeMount {
	if kind != "volume" {
		// An engine in a virtual machine reports the machine's folders under /host_mnt.
		name = path.Clean(strings.TrimPrefix(source, "/host_mnt"))
	}
	return config.VolumeMount{Type: kind, Source: name, Target: target, ReadOnly: !writable}
}

// SetRestartPolicy changes when the engine starts a container by itself. An
// empty policy is "no".
func (d *DockerEngine) SetRestartPolicy(ctx context.Context, id, policy string, retries int) error {
	restart := container.RestartPolicy{Name: container.RestartPolicyMode(cmp.Or(policy, "no"))}
	if restart.Name == container.RestartPolicyOnFailure {
		restart.MaximumRetryCount = retries
	}
	_, err := d.cli.ContainerUpdate(ctx, id, container.UpdateConfig{RestartPolicy: restart})
	return err
}

// SetRestartPolicy needs Podman 5.1, unless the container has the policy. An
// older one ignores the change, which is an error here: its container would start
// again at the next boot. It also cannot update a container that is stopped.
func (p *PodmanEngine) SetRestartPolicy(ctx context.Context, id, policy string, retries int) error {
	policy = cmp.Or(policy, "no")
	set := func() (bool, error) {
		data, err := containers.Inspect(p.operationContext(ctx), id, nil)
		if err != nil {
			return false, err
		}
		now, max := "no", 0
		if data.HostConfig != nil && data.HostConfig.RestartPolicy != nil {
			now, max = cmp.Or(data.HostConfig.RestartPolicy.Name, "no"), int(data.HostConfig.RestartPolicy.MaximumRetryCount)
		}
		return now == policy && (policy != "on-failure" || max == retries), nil
	}
	if done, err := set(); done || err != nil {
		return err
	}
	options := &types.ContainerUpdateOptions{NameOrID: id, RestartPolicy: &policy}
	if policy == "on-failure" {
		n := uint(retries)
		options.RestartRetries = &n
	}
	if _, err := containers.Update(p.operationContext(ctx), options); err != nil {
		return err
	}
	done, err := set()
	if err == nil && !done {
		err = fmt.Errorf("the engine did not change the restart policy; Podman 5.1 or later can")
	}
	return err
}

// StopWithin stops a container that has at most limit to end by itself.
func (d *DockerEngine) StopWithin(ctx context.Context, id string, limit time.Duration) error {
	seconds := int(limit / time.Second)
	err := d.cli.ContainerStop(ctx, id, container.StopOptions{Timeout: &seconds})
	if cerrdefs.IsNotFound(err) || cerrdefs.IsNotModified(err) {
		return nil
	}
	return err
}

func (p *PodmanEngine) StopWithin(ctx context.Context, id string, limit time.Duration) error {
	seconds := uint(limit / time.Second)
	return p.stop(ctx, id, &containers.StopOptions{Timeout: &seconds})
}

// Unnamed reports a volume the engine named itself.
func Unnamed(volume string) bool { return dockerAnonymous(volume, nil) }
