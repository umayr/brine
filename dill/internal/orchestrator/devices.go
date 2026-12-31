package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/containers/podman/v5/pkg/bindings/containers"
	"github.com/containers/podman/v5/pkg/specgen"
	"github.com/docker/docker/api/types/container"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/umayr/brine/dill/internal/config"
)

// dockerGPUs is the request `docker run --gpus` makes.
func dockerGPUs(gpus *config.GPUs) []container.DeviceRequest {
	if gpus == nil {
		return nil
	}
	return []container.DeviceRequest{{Count: gpus.Count, DeviceIDs: gpus.IDs, Capabilities: [][]string{{"gpu"}}}}
}

// describeRequests is config.GPUs.String of a container's device requests. What
// Dill does not ask for shows as well, so that it differs.
func describeRequests(requests []container.DeviceRequest) string {
	var out []string
	for _, r := range requests {
		text := config.GPUs{Count: r.Count, IDs: slices.Sorted(slices.Values(r.DeviceIDs))}.String()
		if len(r.Capabilities) != 1 || !slices.Equal(r.Capabilities[0], []string{"gpu"}) || r.Driver != "" && r.Driver != "nvidia" || len(r.Options) > 0 {
			text += fmt.Sprintf(" driver=%q capabilities=%v options=%v", r.Driver, r.Capabilities, r.Options)
		}
		out = append(out, text)
	}
	return strings.Join(out, "; ")
}

// podmanDevices are devices as `podman run --device` takes them, and GPUs by the
// names the NVIDIA Container Toolkit gives them in its CDI file. As on Docker, a
// number of GPUs is the first ones.
func podmanDevices(devices []config.Device, gpus *config.GPUs) []specs.LinuxDevice {
	var out []specs.LinuxDevice
	for _, d := range devices {
		out = append(out, specs.LinuxDevice{Path: d.String()})
	}
	if gpus == nil {
		return out
	}
	ids := gpus.IDs
	if gpus.Count == config.AllGPUs {
		ids = []string{"all"}
	}
	for i := range max(gpus.Count, 0) {
		ids = append(ids, strconv.Itoa(i))
	}
	for _, id := range ids {
		out = append(out, specs.LinuxDevice{Path: "nvidia.com/gpu=" + id})
	}
	return out
}

// CheckDevices is a no-op: Docker holds a container to the permissions given.
func (d *DockerEngine) CheckDevices(context.Context, string, []config.Device) error { return nil }

// CheckDevices refuses, before any change, device permissions the engine would
// not hold the container to. Rootless Podman binds the node, so what the user
// may do with it the container may too; nobody can make nodes there.
func (p *PodmanEngine) CheckDevices(ctx context.Context, service string, devices []config.Device) error {
	for _, d := range devices {
		if perms := d.Normalized().Permissions; !strings.HasPrefix(perms, "rw") {
			rootless, err := p.rootless(ctx)
			if err != nil {
				return fmt.Errorf("cannot tell whether the engine is rootless: %w", err)
			}
			if !rootless {
				return nil
			}
			return &CapabilityError{Limits: []CapabilityLimit{{ID: LimitDevices, Service: service,
				Message: fmt.Sprintf("service %q: rootless Podman cannot limit the device %s to %q; use \"rw\" or a rootful engine", service, d.HostPath, perms)}}}
		}
	}
	return nil
}

// noProgram is what a container made to try devices is told to run. It does not
// exist, so nothing ever runs in one.
const noProgram = "/dill-no-such-program"

func triesStart(svc *config.Service) bool {
	return len(svc.Devices) > 0 || svc.GPUs != nil || len(svc.Ulimits) > 0 || len(triedSysctls(svc)) > 0
}

// triedSysctls are svc's without those of a network, which can name an interface
// that a container without a network lacks. Its own network lets them be set.
func triedSysctls(svc *config.Service) map[string]string {
	out := maps.Clone(svc.Sysctls)
	maps.DeleteFunc(out, func(name, _ string) bool { return strings.HasPrefix(name, "net.") })
	return out
}

// tryStart has Docker give svc's devices, GPUs, ulimits and sysctls to a container
// of the image. Docker looks for devices at a start, not at a create, and an
// engine without all of root's rights, as inside an LXC, learns only then what it
// may not give. It gets as far as looking for the program only when it has given
// all.
func (d *DockerEngine) tryStart(ctx context.Context, name, image string, svc *config.Service, stack string) error {
	if !triesStart(svc) {
		return nil
	}
	probe := probeName()
	_, err := d.cli.ContainerCreate(ctx,
		&container.Config{Image: image, Entrypoint: []string{noProgram}, User: "0", Labels: map[string]string{ProbeLabel: stack}},
		&container.HostConfig{NetworkMode: "none", Sysctls: triedSysctls(svc), Resources: container.Resources{Devices: toDeviceMappings(svc.Devices), DeviceRequests: dockerGPUs(svc.GPUs), Ulimits: dockerUlimits(svc)}},
		nil, dockerPlatform(svc), probe)
	if err == nil {
		err = d.cli.ContainerStart(ctx, probe, container.StartOptions{})
	}
	return finishTry(ctx, name, svc, probe, err, d.removeProbe)
}

// tryStart is DockerEngine.tryStart for Podman, which gives these when it prepares
// a start.
func (p *PodmanEngine) tryStart(ctx context.Context, name, image string, svc *config.Service, stack string) error {
	if !triesStart(svc) {
		return nil
	}
	s := specgen.NewSpecGenerator(image, false)
	s.Name, s.Labels = probeName(), map[string]string{ProbeLabel: stack}
	s.Entrypoint, s.User = []string{noProgram}, "0"
	s.NetNS = specgen.Namespace{NSMode: specgen.NoNetwork}
	s.Devices = podmanDevices(svc.Devices, svc.GPUs)
	s.Rlimits, s.Sysctl = podmanUlimits(svc), triedSysctls(svc)
	if svc.Platform != "" {
		s.ImageOS, s.ImageArch, s.ImageVariant = config.SplitPlatform(svc.Platform)
	}
	_, err := containers.CreateWithSpec(p.operationContext(ctx), s, nil)
	if err == nil {
		err = containers.ContainerInit(p.operationContext(ctx), s.Name, nil)
	}
	return finishTry(ctx, name, svc, s.Name, err, p.removeProbe)
}

// finishTry removes the container and says what the engine could not give.
func finishTry(ctx context.Context, name string, svc *config.Service, probe string, err error, remove func(context.Context, string) error) error {
	if err != nil && strings.Contains(err.Error(), noProgram) {
		err = nil
	}
	err = finishProbe(ctx, name, svc, nil, probe, err, remove)
	var rejected *ProbeError
	if svc.GPUs != nil && errors.As(err, &rejected) && rejected.Field != "ulimits" && !strings.HasPrefix(rejected.Field, "devices[") {
		rejected.Field = gpuField
	}
	return err
}
