package orchestrator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/containers/podman/v5/libpod/define"
	"github.com/containers/podman/v5/pkg/bindings"
	"github.com/containers/podman/v5/pkg/bindings/containers"
	"github.com/containers/podman/v5/pkg/bindings/images"
	podmannetwork "github.com/containers/podman/v5/pkg/bindings/network"
	podmanvolumes "github.com/containers/podman/v5/pkg/bindings/volumes"
	"github.com/containers/podman/v5/pkg/domain/entities/reports"
	entitiesTypes "github.com/containers/podman/v5/pkg/domain/entities/types"
	"github.com/containers/podman/v5/pkg/errorhandling"
	"github.com/containers/podman/v5/pkg/specgen"
	"github.com/docker/go-units"
	specs "github.com/opencontainers/runtime-spec/specs-go"
	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/log"
	nettypes "go.podman.io/common/libnetwork/types"
	"go.podman.io/image/v5/manifest"
)

func podmanNotFound(err error) bool {
	var apiErr *errorhandling.ErrorModel
	return errors.As(err, &apiErr) && apiErr.Code() == http.StatusNotFound
}

// podmanVolumeListTries bounds how often a volume list is read again.
const podmanVolumeListTries = 10

// listVolumes reads Podman's volumes. Podman fails the whole list, with "no such
// volume", when any volume is removed while it reads them, so it is read again.
func (p *PodmanEngine) listVolumes(ctx context.Context, opts *podmanvolumes.ListOptions) ([]*entitiesTypes.VolumeListReport, error) {
	for try := 1; ; try++ {
		list, err := podmanvolumes.List(p.operationContext(ctx), opts)
		var apiErr *errorhandling.ErrorModel
		if err == nil || try == podmanVolumeListTries || !errors.As(err, &apiErr) || apiErr.Because != define.ErrNoSuchVolume.Error() {
			return list, err
		}
	}
}

type PodmanEngine struct {
	conn      context.Context
	socket    string
	networkMu sync.Mutex // serialises declared-network creation across services
}

func (p *PodmanEngine) EngineName() string { return "podman" }

func NewPodmanEngine(ctx context.Context, socket string) (*PodmanEngine, error) {
	if socket == "" {
		socket = os.Getenv("CONTAINER_HOST")
		if socket == "" {
			return nil, fmt.Errorf("podman endpoint unavailable: set PODMAN_SOCKET or CONTAINER_HOST")
		}
	}
	conn, err := bindings.NewConnection(ctx, socket)
	if err != nil {
		return nil, err
	}
	// Keep connection values, but do not tie later cleanup to this context's
	// lifetime. Each request gets cancellation and deadlines from its caller.
	return &PodmanEngine{conn: context.WithoutCancel(conn), socket: socket}, nil
}

// podmanOperationContext supplies SDK connection values without replacing the
// operation's deadline, cancellation, or request-scoped values.
type podmanOperationContext struct {
	context.Context
	connection context.Context
}

func (c podmanOperationContext) Value(key any) any {
	if value := c.Context.Value(key); value != nil {
		return value
	}
	return c.connection.Value(key)
}

func (p *PodmanEngine) operationContext(ctx context.Context) context.Context {
	return podmanOperationContext{Context: ctx, connection: p.conn}
}

func (p *PodmanEngine) PullImage(ctx context.Context, img string, o PullOptions, w io.Writer) error {
	if err := pullSlots.Acquire(ctx, 1); err != nil {
		return err
	}
	defer pullSlots.Release(1)
	logger.Debug("pulling image", "image", img)
	pullOptions := &images.PullOptions{}
	if l := o.Login; l != nil {
		pullOptions = pullOptions.WithUsername(l.Username).WithPassword(l.Password)
	}
	if o.Platform != "" {
		os, arch, variant := config.SplitPlatform(o.Platform)
		pullOptions = pullOptions.WithOS(os).WithArch(arch)
		if variant != "" {
			pullOptions = pullOptions.WithVariant(variant)
		}
	}
	_, err := images.Pull(p.operationContext(ctx), img, pullOptions)
	// The SDK can end a cancelled pull stream without returning an error.
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("pull %s: %w", img, err)
	}
	return nil
}

func (p *PodmanEngine) ImageExists(ctx context.Context, img, platform string) (bool, error) {
	exists, err := images.Exists(p.operationContext(ctx), img, nil)
	if err != nil || !exists || platform == "" {
		return exists, err
	}
	// A local image of another platform does not satisfy the requested one.
	id, err := p.LocalImageID(ctx, img, platform)
	return id != "", err
}

// LocalImageID returns the local image ID, or "" when the image is absent.
func (p *PodmanEngine) LocalImageID(ctx context.Context, img, platform string) (string, error) {
	data, err := images.GetImage(p.operationContext(ctx), img, nil)
	if podmanNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if data == nil || data.ImageData == nil || data.ID == "" {
		return "", fmt.Errorf("inspect image %q returned an empty ID; image may be retained", img)
	}
	if !platformMatches(platform, data.Os, data.Architecture, "", false) {
		return "", nil
	}
	return data.ID, nil
}

// addMounts puts a container's mounts on its spec. A probe creates nothing.
//
// Named volumes, bind mounts and tmpfs are modeled differently by the
// Podman API. Named volumes must go through specgen.Volumes so Podman
// registers them (auto-creating the volume if missing) and mounts the
// real volume path; the raw Mounts list is reserved for host paths.
// Previously named volumes were added to Mounts, which made crun treat
// the volume name as a host path and fail with "mount ... No such device".
func (p *PodmanEngine) addMounts(ctx context.Context, s *specgen.SpecGenerator, name string, volumes []config.VolumeMount, stackName, probe string) error {
	var err error
	for _, vm := range volumes {
		switch vm.Type {
		case "volume":
			source := vm.EngineName(stackName)
			options := volumeOptions(vm)
			if probe != "" {
				if source, err = probeVolume(ctx, p, vm, source, stackName); err != nil {
					return fmt.Errorf("service %s: %w", name, err)
				}
				// Never let a probe fill an empty volume from the image.
				options = append(options, "nocopy")
			} else if vm.Declaration != nil {
				if _, err := declared(ctx, p, source, stackName, *vm.Declaration, true); err != nil {
					return err
				}
			} else if !vm.External && source != "" {
				if err := p.EnsureVolume(ctx, source, stackName); err != nil {
					return fmt.Errorf("service %s: %w", name, err)
				}
			}
			s.Volumes = append(s.Volumes, &specgen.NamedVolume{
				Name:    source, // "" creates an anonymous volume
				Dest:    vm.Target,
				Options: options,
			})
		default:
			options := volumeOptions(vm)
			if vm.Type == "tmpfs" {
				options = tmpfsOptions(vm).EngineOptions()
			}
			s.Mounts = append(s.Mounts, specs.Mount{
				Type:        vm.Type,
				Source:      vm.Source,
				Destination: vm.Target,
				Options:     options,
			})
		}
	}
	return nil
}

// addSecretBinds mounts secret files read-only.
func addSecretBinds(s *specgen.SpecGenerator, secrets []config.ResolvedSecret) {
	for _, secret := range secrets {
		s.Mounts = append(s.Mounts, specs.Mount{Type: "bind", Source: secret.HostPath, Destination: secret.Target, Options: []string{"ro"}})
	}
}

func (p *PodmanEngine) StartService(ctx context.Context, name string, svc *config.Service, stackName string, o StartOptions) (string, error) {
	return p.startService(ctx, name, svc, stackName, o, "")
}

// startService only tries the service as the container named probe, if there is
// one (ProbeService).
func (p *PodmanEngine) startService(ctx context.Context, name string, svc *config.Service, stackName string, o StartOptions, probe string) (string, error) {
	secrets, target, err := secretMounts(o.Files, name, svc)
	if err != nil {
		return "", err
	}
	if len(secrets) > 0 {
		if err := p.SecretFilesSupported(ctx); err != nil {
			return "", err
		}
	}
	if svc.RequiresPrivilege() && o.Privilege.engine != Engine(p) {
		return "", privilegeError(svc)
	}
	for key := range svc.Labels {
		if strings.HasPrefix(key, config.SystemLabelPrefix) {
			return "", config.ErrSecretUnavailable
		}
	}

	if err := ValidateCapabilities("podman", map[string]*config.Service{name: svc}); err != nil {
		return "", err
	}
	image := cmp.Or(svc.PinnedImage, svc.Image)
	logger.Debug("starting service", "service", name, "image", svc.Image)

	ports, err := config.NormalizePorts(svc.Ports)
	if err != nil {
		return "", fmt.Errorf("service %s: %w", name, err)
	}
	volumes, err := svc.NormalizedVolumes()
	if err != nil {
		return "", fmt.Errorf("service %s: %w", name, err)
	}
	resources, err := config.NormalizeResources(svc)
	if err != nil {
		return "", fmt.Errorf("service %s: %w", name, err)
	}

	s := specgen.NewSpecGenerator(image, false)
	if svc.Privileged {
		yes := true
		s.Privileged = &yes
	}

	containerName := svc.EffectiveContainerName(stackName, name)
	s.Name = containerName

	s.Labels = map[string]string{
		"dill.managed":     "true",
		"dill.service":     name,
		"dill.stack":       stackName,
		"dill.config-hash": "",
	}
	if hash, err := config.SecretServiceConfigHash(stackName, name, svc, target, secrets); err != nil {
		return "", fmt.Errorf("service %s: %w", name, err)
	} else {
		s.Labels["dill.config-hash"] = hash
		if svc.DownHookDigest != "" {
			s.Labels["dill.down-hooks-sha256"] = svc.DownHookDigest
		}
	}
	if target == config.SecretFileTarget {
		s.Labels[SecretFilesLabel] = "1"
		// containers.conf may default to a remapped namespace.
		s.UserNS = specgen.Namespace{NSMode: specgen.Host}
	}
	if len(svc.CarriedVolumes) > 0 {
		s.Labels[CarriedVolumesLabel] = "1"
	}
	for k, v := range svc.Labels {
		s.Labels[k] = v
	}

	s.Env = svc.Environment

	for _, pb := range ports {
		pm, err := toSpecPortMapping(pb)
		if err != nil {
			return "", fmt.Errorf("service %s: %w", name, err)
		}
		s.PortMappings = append(s.PortMappings, pm)
	}

	if err := p.addMounts(ctx, s, name, volumes, stackName, probe); err != nil {
		return "", err
	}

	if probe == "" {
		for _, v := range svc.CarriedVolumes {
			mode := "rw"
			if v.ReadOnly {
				mode = "ro"
			}
			s.Volumes = append(s.Volumes, &specgen.NamedVolume{Name: v.Source, Dest: v.Target, Options: []string{mode}})
		}
	}

	addSecretBinds(s, secrets)
	if probe == "" {
		p.addHolds(s, svc.Holds, stackName)
	}
	s.Entrypoint = svc.Entrypoint
	if svc.ReadOnlyRootFilesystem {
		s.ReadOnlyFilesystem = &svc.ReadOnlyRootFilesystem
	}
	s.Groups = groupEntries(svc)
	s.WorkDir = svc.WorkingDir
	s.Hostname = svc.NormalizedHostname()
	s.HostAdd = extraHostEntries(svc)
	if svc.Platform != "" {
		s.ImageOS, s.ImageArch, s.ImageVariant = config.SplitPlatform(svc.Platform)
	}
	if l := svc.Logging; l != nil {
		s.LogConfiguration = &specgen.LogConfig{Driver: l.Driver}
		if l.MaxSize != nil {
			s.LogConfiguration.Size = *l.MaxSize
		}
	}
	applyRuntimeFields(s, svc)
	if len(svc.Command) > 0 {
		s.Command = svc.Command
	}
	if svc.Restart != "" && svc.Restart != "no" {
		s.RestartPolicy = svc.Restart
	}
	if n := svc.RetryLimit(); n > 0 {
		retries := uint(n)
		s.RestartRetries = &retries
	}
	if svc.User != "" {
		s.User = svc.User
	}
	resolvedNets, err := svc.ResolveNetworks(stackName, name)
	if err != nil {
		return "", fmt.Errorf("service %s: %w", name, err)
	}
	if len(resolvedNets) > 0 {
		if err := p.CheckNetworkAttachments(name, len(resolvedNets)); err != nil {
			return "", err
		}
		if probe == "" {
			p.networkMu.Lock()
			err := ensureDeclaredNetworks(ctx, p, stackName, resolvedNets)
			p.networkMu.Unlock()
			if err != nil {
				return "", fmt.Errorf("service %s: %w", name, err)
			}
		}
	}
	if svc.NetworkOwner != "" && probe == "" {
		if svc.NamespaceID == "" {
			return "", fmt.Errorf("network namespace owner ID required")
		}
		s.NetNS = specgen.Namespace{NSMode: specgen.FromContainer, Value: svc.NamespaceID}
	} else if len(resolvedNets) > 0 {
		s.NetNS = specgen.Namespace{NSMode: specgen.Bridge}
		s.Networks = map[string]nettypes.PerNetworkOptions{}
		for _, r := range resolvedNets {
			options := nettypes.PerNetworkOptions{Aliases: r.Aliases}
			for _, address := range []string{r.IPv4Address, r.IPv6Address} {
				if address != "" {
					options.StaticIPs = append(options.StaticIPs, net.ParseIP(address))
				}
			}
			if r.MACAddress != "" {
				mac, err := net.ParseMAC(r.MACAddress)
				if err != nil {
					return "", fmt.Errorf("service %s: invalid macAddress", name)
				}
				options.StaticMAC = nettypes.HardwareAddr(mac)
			}
			s.Networks[r.EngineName] = options
		}
	} else if svc.NetworkMode != "" {
		s.NetNS = specgen.Namespace{NSMode: specgen.NamespaceMode(svc.NetworkMode)}
	} else {
		s.NetNS = specgen.Namespace{NSMode: specgen.Bridge}
		s.Networks = map[string]nettypes.PerNetworkOptions{
			stackName: {Aliases: []string{name}},
		}
	}
	if svc.Init != nil {
		s.Init = svc.Init
	}
	s.CapAdd = svc.CapAdd
	s.CapDrop = svc.CapDrop
	s.Devices = podmanDevices(svc.Devices, svc.GPUs)
	if svc.NoNewPrivileges {
		yes := true
		s.NoNewPrivileges = &yes
	}
	if svc.PidMode == "host" {
		s.PidNS = specgen.Namespace{NSMode: specgen.Host}
	}
	linuxRes := &specs.LinuxResources{}
	hasResources := false
	if resources.Memory != 0 || resources.MemoryReservation != 0 {
		mem := &specs.LinuxMemory{}
		if resources.Memory != 0 {
			limit := resources.Memory
			mem.Limit = &limit
		}
		if resources.MemoryReservation != 0 {
			reservation := resources.MemoryReservation
			mem.Reservation = &reservation
		}
		linuxRes.Memory = mem
		hasResources = true
	}
	if resources.CPUShares != 0 || resources.NanoCPUs != 0 || svc.Cpuset != "" {
		cpu := &specs.LinuxCPU{}
		if resources.CPUShares != 0 {
			shares := uint64(resources.CPUShares)
			cpu.Shares = &shares
		}
		if resources.NanoCPUs != 0 {
			period := uint64(100000)
			quota := resources.NanoCPUs / 10000
			cpu.Period = &period
			cpu.Quota = &quota
		}
		if svc.Cpuset != "" {
			cpu.Cpus = string(svc.Cpuset)
		}
		linuxRes.CPU = cpu
		hasResources = true
	}
	if resources.PidsLimit != 0 {
		linuxRes.Pids = &specs.LinuxPids{Limit: resources.PidsLimit}
		hasResources = true
	}
	if hasResources {
		s.ResourceLimits = linuxRes
	}
	if svc.HealthCheck != nil {
		s.HealthConfig = podmanHealth(svc.HealthCheck)
	}

	if probe != "" {
		// A probe joins no network, so network settings are left out.
		s.Name = probe
		s.Labels = map[string]string{ProbeLabel: stackName}
		s.NetNS = specgen.Namespace{NSMode: specgen.NoNetwork}
		s.Networks, s.PortMappings, s.HostAdd = nil, nil, nil
		s.DNSServers, s.DNSSearch, s.DNSOptions = nil, nil, nil
		_, err := containers.CreateWithSpec(p.operationContext(ctx), s, nil)
		if err == nil {
			err = checkMarkers(ctx, name, stackName, volumes, p.openProbe(probe, stackName))
		}
		if err := finishProbe(ctx, name, svc, volumes, probe, err, p.removeProbe); err != nil {
			return "", err
		}
		return "", p.tryDevices(ctx, name, image, svc, stackName)
	}
	res, err := containers.CreateWithSpec(p.operationContext(ctx), s, nil)
	if err != nil {
		return "", propagationRejected(name, volumes, fmt.Errorf("create %s: outcome may be unknown; container %q may be retained: %w", name, containerName, err))
	}
	removeFailed := func(cleanupCtx context.Context, id string) error {
		force := true
		result, err := containers.Remove(p.operationContext(cleanupCtx), id, &containers.RemoveOptions{Force: &force})
		return errors.Join(err, errors.Join(reports.RmReportsErrs(result)...))
	}
	keep := len(svc.CarriedVolumes) > 0 && !svc.CarriedHeld
	if keep {
		removeFailed = nil
	}
	if err := startCreated(ctx, ctx, name, containerName, res.ID, func() error {
		if err := o.beforeStart(ctx, res.ID); err != nil {
			return err
		}
		return propagationRejected(name, volumes, containers.Start(p.operationContext(ctx), res.ID, nil))
	}, removeFailed); err != nil {
		if keep {
			stopKept(ctx, func(ctx context.Context) error { return p.StopService(ctx, res.ID) })
			return "", &KeptError{err}
		}
		return "", err
	}
	logger.Debug("container started", "service", name, "id", res.ID[:12])
	return res.ID, nil
}

func (p *PodmanEngine) StopService(ctx context.Context, name string) error {
	logger.Debug("stopping service", "service", name)
	// No timeout: Podman waits for the container's own stop grace period
	// (10 seconds when none was set).
	//
	// Podman can start a crash-looping container again just as it is stopped, and
	// then answers that it had stopped already. Stopped means seen not running.
	for range podmanStopTries {
		if err := containers.Stop(p.operationContext(ctx), name, nil); podmanNotFound(err) {
			return nil
		} else if err != nil {
			return err
		}
		if running, err := p.running(ctx, name); err != nil || !running {
			return err
		}
	}
	return fmt.Errorf("container %s was started again after each of %d stops", name, podmanStopTries)
}

// podmanStopTries bounds how often a container that Podman restarts is stopped.
const podmanStopTries = 5

// running reports whether a container runs now. One that is gone does not.
func (p *PodmanEngine) running(ctx context.Context, name string) (bool, error) {
	live, err := containers.Inspect(p.operationContext(ctx), name, nil)
	if podmanNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return live.State != nil && live.State.Running, nil
}

func (p *PodmanEngine) RemoveService(ctx context.Context, name string) error {
	logger.Debug("removing container", "name", name)
	// Removed by full ID: a name that is gone could be the start of another
	// container's ID.
	live, err := containers.Inspect(p.operationContext(ctx), name, nil)
	if podmanNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if live.ID == "" || live.ID != name && live.Name != name {
		return nil
	}
	force := false
	remove := func() error {
		result, err := containers.Remove(p.removalContext(ctx), live.ID, &containers.RemoveOptions{Force: &force})
		if podmanNotFound(err) {
			err = nil
		}
		return errors.Join(err, errors.Join(reports.RmReportsErrs(result)...))
	}
	err = remove()
	// A crash-looping container that was stopped can still be started once more
	// before it is removed. See StopService.
	for try := 1; err != nil && try < podmanStopTries; try++ {
		if running, inspectErr := p.running(ctx, live.ID); inspectErr != nil || !running {
			break
		}
		if stopErr := p.StopService(ctx, live.ID); stopErr != nil {
			return errors.Join(err, stopErr)
		}
		err = remove()
	}
	return err
}

func (p *PodmanEngine) IsReady(ctx context.Context, name string, hasHealthCheck bool) (bool, error) {
	data, err := containers.Inspect(p.operationContext(ctx), name, nil)
	if err != nil {
		return false, err
	}
	if data.State == nil || !data.State.Running || data.State.Restarting {
		if data.State != nil && data.State.ExitCode != 0 && data.RestartCount > 0 {
			return false, fmt.Errorf("%w: container %s is crash-looping (exit %d, %d restart(s))", ErrConditionFailed,
				name, data.State.ExitCode, data.RestartCount)
		}
		if data.State != nil && data.HostConfig != nil && data.HostConfig.RestartPolicy != nil {
			return false, exitedForGood(name, data.State.Status, data.HostConfig.RestartPolicy.Name, int(data.State.ExitCode))
		}
		return false, nil
	}
	if hasHealthCheck {
		if data.State.Health == nil {
			return false, nil
		}
		if data.State.Health.Status == "unhealthy" {
			return false, fmt.Errorf("%w: container %s is unhealthy", ErrConditionFailed, name)
		}
		return data.State.Health.Status == "healthy", nil
	}
	return true, nil
}

func (p *PodmanEngine) ListStack(ctx context.Context, stackName string) ([]string, error) {
	filter := map[string][]string{
		"label": {
			"dill.managed=true",
			"dill.stack=" + stackName,
		},
	}
	all := true
	list, err := containers.List(p.operationContext(ctx), &containers.ListOptions{
		All:     &all,
		Filters: filter,
	})
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(list))
	for _, c := range list {
		if len(c.Names) > 0 {
			names = append(names, strings.TrimPrefix(c.Names[0], "/"))
		}
	}
	return names, nil
}

func (p *PodmanEngine) ListStacks(ctx context.Context) ([]StackStatus, error) {
	filter := map[string][]string{
		"label": {"dill.managed=true"},
	}
	all := true
	list, err := containers.List(p.operationContext(ctx), &containers.ListOptions{
		All:     &all,
		Filters: filter,
	})
	if err != nil {
		return nil, err
	}
	byName := make(map[string]*StackStatus)
	for _, c := range list {
		name := c.Labels["dill.stack"]
		if name == "" {
			continue
		}
		st := byName[name]
		if st == nil {
			st = &StackStatus{Name: name, Engine: "podman"}
			byName[name] = st
		}
		st.Containers++
		if c.State == "running" {
			st.Running++
		} else {
			st.Stopped++
		}
	}
	out := make([]StackStatus, 0, len(byName))
	for _, st := range byName {
		out = append(out, *st)
	}
	return out, nil
}

func (p *PodmanEngine) StartExisting(ctx context.Context, name string) error {
	err := containers.Start(p.operationContext(ctx), name, nil)
	if err != nil && podmanNotFound(err) {
		return fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	return err
}

func (p *PodmanEngine) ServiceStatus(ctx context.Context, name string) (*ContainerStatus, error) {
	data, err := containers.Inspect(p.operationContext(ctx), name, nil)
	if err != nil {
		if podmanNotFound(err) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, name)
		}
		return nil, err
	}
	id := data.ID
	if len(id) > 12 {
		id = id[:12]
	}
	state, startedAt := "", ""
	if data.State != nil {
		state, startedAt = data.State.Status, data.State.StartedAt.Format(time.RFC3339Nano)
	}
	var ports []string
	if data.NetworkSettings != nil {
		for portProto, binds := range data.NetworkSettings.Ports {
			for _, b := range binds {
				if b.HostPort != "" && b.HostPort != "0" {
					ports = append(ports, fmt.Sprintf("%s:%s->%s", b.HostIP, b.HostPort, portProto))
				}
			}
		}
	}
	sort.Strings(ports)
	return &ContainerStatus{
		StartedAt: startedAt,
		Name:      strings.TrimPrefix(data.Name, "/"),
		ID:        id,
		State:     state,
		Status:    podmanStatusText(data.State),
		Image:     data.ImageName,
		Ports:     ports,
	}, nil
}

// podmanStatusText says a container's state in the words of Docker's list.
func podmanStatusText(s *define.InspectContainerState) string {
	if s == nil {
		return ""
	}
	since := func(t time.Time) string { return units.HumanDuration(time.Since(t)) }
	switch s.Status {
	case "running", "paused":
		text := "Up " + since(s.StartedAt)
		switch {
		case s.Status == "paused":
			text += " (Paused)"
		case s.Health == nil || s.Health.Status == "":
		case s.Health.Status == define.HealthCheckStarting:
			text += " (health: starting)"
		default:
			text += " (" + s.Health.Status + ")"
		}
		return text
	case "exited", "stopped":
		return fmt.Sprintf("Exited (%d) %s ago", s.ExitCode, since(s.FinishedAt))
	case "created":
		return "Created"
	}
	return s.Status
}

func (p *PodmanEngine) Logs(ctx context.Context, name string, logOpts LogOptions, w io.Writer) error {
	since, err := normalizeLogSince(logOpts.Since)
	if err != nil {
		return err
	}
	tailStr := "all"
	if logOpts.Tail > 0 {
		tailStr = strconv.Itoa(logOpts.Tail)
	}
	opts := new(containers.LogOptions).
		WithFollow(logOpts.Follow).
		WithTail(tailStr).
		WithStdout(true).
		WithStderr(true)
	if logOpts.Since != "" {
		opts.WithSince(since)
	}
	if logOpts.Timestamps {
		opts.WithTimestamps(true)
	}

	// One channel for both streams, so that their lines stay in order.
	lines, written := make(chan string, 64), make(chan struct{})
	go func() {
		defer close(written)
		for line := range lines {
			fmt.Fprint(w, line)
		}
	}()
	err = containers.Logs(p.operationContext(ctx), name, opts, lines, lines)
	close(lines)
	<-written
	if err == nil {
		err = ctx.Err()
	}
	return err
}

func (p *PodmanEngine) InspectConfig(ctx context.Context, name string) (*LiveConfig, error) {
	data, err := containers.Inspect(p.operationContext(ctx), name, nil)
	if err != nil {
		if podmanNotFound(err) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, name)
		}
		return nil, err
	}

	startError := ""
	if data.State != nil && !data.State.Running {
		startError = data.State.Error
	}

	// Env: split "KEY=VAL" pairs into a map.
	var env map[string]string
	if data.Config != nil {
		env = envMap(data.Config.Env)
	}
	// Podman gives every container these.
	imageEnv := map[string]string{}
	for _, k := range []string{"PATH", "container", "TERM", "HOME", "HOSTNAME"} {
		if v, ok := env[k]; ok {
			imageEnv[k] = v
		}
	}

	// Ports: map["port/proto"][]InspectHostPort → []config.PortBinding.
	// A container sharing another's network namespace reports that container's
	// ports, but publishes none of its own.
	var ports []config.PortBinding
	if data.NetworkSettings != nil && !(data.HostConfig != nil && strings.HasPrefix(data.HostConfig.NetworkMode, "container:")) {
		for portProto, binds := range data.NetworkSettings.Ports {
			target, proto, _ := strings.Cut(portProto, "/")
			if len(binds) == 0 {
				ports = append(ports, config.PortBinding{Target: target, Protocol: proto})
				continue
			}
			for _, b := range binds {
				ports = append(ports, config.PortBinding{
					HostIP:    b.HostIP,
					Published: b.HostPort,
					Target:    target,
					Protocol:  proto,
				})
			}
		}
		sortPorts(ports)
	}

	var networks []string
	networksKnown := data.NetworkSettings != nil && data.NetworkSettings.Networks != nil
	attached := map[string]NetworkAttachment{}
	if networksKnown {
		for name, ep := range data.NetworkSettings.Networks {
			networks = append(networks, name)
			var a NetworkAttachment
			if ep != nil {
				a = NetworkAttachment{Aliases: ep.Aliases, IPv4Address: ep.IPAddress, IPv6Address: ep.GlobalIPv6Address, MACAddress: ep.MacAddress}
			}
			attached[name] = a
		}
	}
	sort.Strings(networks)

	// Mounts → []config.VolumeMount.
	// Same normalisation as Docker: use Name for named volumes so comparisons
	// against the desired config (volume name) work correctly.
	var volumes, anonymous []config.VolumeMount
	unread := false
	for _, m := range data.Mounts {
		if holdTarget(m.Destination) {
			continue
		}
		source := m.Source
		if m.Type == "volume" && m.Name != "" {
			source = m.Name
		}
		vm := config.VolumeMount{
			Type:     m.Type,
			Source:   source,
			Target:   m.Destination,
			ReadOnly: !m.RW,
		}
		if m.Type == "bind" {
			vm.Propagation = m.Propagation
		}
		volumes = append(volumes, vm)
		if m.Type == "volume" && m.Name != "" {
			switch volume, err := podmanvolumes.Inspect(p.operationContext(ctx), m.Name, nil); {
			case err != nil:
				unread = true
			case volume.Anonymous:
				anonymous = append(anonymous, vm)
			}
		}
	}
	sortMounts(volumes)
	sortMounts(anonymous)

	// Labels: strip dill.* system labels.
	userLabels := make(map[string]string)
	systemLabels := make(map[string]string)
	if data.Config != nil {
		for k, v := range data.Config.Labels {
			if strings.HasPrefix(k, config.SystemLabelPrefix) {
				systemLabels[k] = v
			} else {
				userLabels[k] = v
			}
		}
	}

	var healthTest []string
	if data.Config != nil && data.Config.Healthcheck != nil {
		healthTest = data.Config.Healthcheck.Test
	}

	restartPolicy := ""
	restartRetries := 0
	networkMode := ""
	capAdd := []string(nil)
	cpuset := ""
	init := false
	if data.HostConfig != nil {
		if data.HostConfig.RestartPolicy != nil {
			restartPolicy = data.HostConfig.RestartPolicy.Name
			restartRetries = int(data.HostConfig.RestartPolicy.MaximumRetryCount)
		}
		networkMode = data.HostConfig.NetworkMode
		// Podman reports capabilities with a CAP_ prefix.
		capAdd = normalizeCaps(data.HostConfig.CapAdd)
		cpuset = data.HostConfig.CpusetCpus
		init = data.HostConfig.Init
	}
	user := ""
	var command, entrypoint []string
	if data.Config != nil {
		user = data.Config.User
		command = data.Config.Cmd
		entrypoint = data.Config.Entrypoint
		// Older Podman servers flatten Config.Entrypoint to a string, losing
		// argument boundaries. OCI Path + Args still preserves the actual argv.
		if len(entrypoint) > 0 && data.Path != "" {
			argv := append([]string{data.Path}, data.Args...)
			if n := len(argv) - len(command); n > 0 && slices.Equal(argv[n:], command) {
				entrypoint = argv[:n]
			}
		}
		// Podman prefixes the entrypoint of an init container with its own init binary.
		if init && len(entrypoint) >= 2 && entrypoint[0] == "/run/podman-init" && entrypoint[1] == "--" {
			entrypoint = entrypoint[2:]
		}
	}

	res := config.ResourceLimits{}
	if data.HostConfig != nil {
		res = config.ResourceLimits{
			Memory:            data.HostConfig.Memory,
			MemoryReservation: data.HostConfig.MemoryReservation,
			NanoCPUs:          data.HostConfig.NanoCpus,
			CPUShares:         int64(data.HostConfig.CpuShares),
			PidsLimit:         data.HostConfig.PidsLimit,
		}
	}

	var uidMap, gidMap []string
	if data.HostConfig != nil && data.HostConfig.IDMappings != nil {
		uidMap = data.HostConfig.IDMappings.UIDMap
		gidMap = data.HostConfig.IDMappings.GIDMap
	}
	userNS := ""
	hasDevices := false
	privileged := false
	hasTmpfs := false
	pidMode, ipcMode, utsMode, cgroupNSMode := "", "", "", ""
	if data.HostConfig != nil {
		userNS = data.HostConfig.UsernsMode
		hasDevices = len(data.HostConfig.Devices) > 0
		privileged = data.HostConfig.Privileged
		hasTmpfs = len(data.HostConfig.Tmpfs) > 0
		pidMode, ipcMode, utsMode, cgroupNSMode = data.HostConfig.PidMode, data.HostConfig.IpcMode, data.HostConfig.UTSMode, data.HostConfig.CgroupMode
	}
	var (
		readOnly                       bool
		groupAdd, extraHosts           []string
		noNewPrivileges                bool
		logDriver, logSize, workingDir string
		tmpfs                          []LiveTmpfs
		platform, hostname             string
	)
	if data.HostConfig != nil {
		readOnly = data.HostConfig.ReadonlyRootfs
		groupAdd = slices.Clone(data.HostConfig.GroupAdd)
		noNewPrivileges = parseNoNewPrivileges(data.HostConfig.SecurityOpt)
		extraHosts = slices.Clone(data.HostConfig.ExtraHosts)
		if data.HostConfig.LogConfig != nil {
			logDriver, logSize = data.HostConfig.LogConfig.Type, data.HostConfig.LogConfig.Size
		}
		// Podman reports the options after adding nosuid and nodev, so an
		// absent flag means the filesystem allows it.
		for target, opts := range data.HostConfig.Tmpfs {
			var list []string
			if opts != "" {
				list = strings.Split(opts, ",")
			}
			tmpfs = append(tmpfs, LiveTmpfs{Target: target, Options: config.ParseTmpfsOptions(list, false, false, false)})
		}
		sortedTmpfs(tmpfs)
	}
	if data.Config != nil {
		workingDir = data.Config.WorkingDir
		hostname = data.Config.Hostname
	}
	imageUser := ""
	var imageHealthTest, imageVolumes []string
	var imageLabels map[string]string
	if data.Image != "" {
		image, err := images.GetImage(p.operationContext(ctx), data.Image, nil)
		switch {
		case err == nil && image != nil && image.ImageData != nil:
			platform = livePlatform(image.Os, image.Architecture, "", false)
			imageUser = image.User
			if image.Config != nil {
				imageVolumes = slices.Sorted(maps.Keys(image.Config.Volumes))
				maps.Copy(imageEnv, envMap(image.Config.Env))
				imageLabels = image.Config.Labels
			}
			// An undeclared check is inherited from the image; the live container
			// check is compared against it.
			if image.HealthCheck != nil && healthTest != nil {
				imageHealthTest = image.HealthCheck.Test
			}
		case err != nil && !podmanNotFound(err):
			return nil, err
		}
	}
	capSets, capDrop := podmanCapabilities(data)
	live := &LiveConfig{
		HostConfigKnown: data.Config != nil && data.HostConfig != nil,
		ReadOnlyRootFS:  readOnly,
		CapDrop:         capDrop,
		CapDropKnown:    capSets != nil,
		CapSets:         capSets,
		NoNewPrivileges: noNewPrivileges,
		Hostname:        hostname,
		GroupAdd:        groupAdd,
		Platform:        platform,
		WorkingDir:      workingDir,
		ExtraHosts:      extraHosts,
		LogDriver:       logDriver,
		LogSizeText:     logSize,
		Tmpfs:           tmpfs,
		HasDevices:      hasDevices,
		Privileged:      privileged,
		HasTmpfs:        hasTmpfs,
		PIDMode:         pidMode, IPCMode: ipcMode, UTSMode: utsMode, CgroupNSMode: cgroupNSMode,
		UserNSMode: userNS, UIDMap: uidMap, GIDMap: gidMap,
		MountsKnown:      data.Config != nil && data.HostConfig != nil,
		ID:               data.ID,
		InspectedName:    strings.TrimPrefix(data.Name, "/"),
		Image:            data.ImageName,
		ImageID:          data.Image,
		Created:          data.Created,
		Env:              env,
		Ports:            ports,
		Volumes:          volumes,
		Holds:            podmanHolds(data.Mounts),
		StartError:       startError,
		AnonymousVolumes: anonymous,
		VolumesUnread:    unread,
		RestartPolicy:    restartPolicy,
		RestartRetries:   restartRetries,
		UserLabels:       userLabels,
		SystemLabels:     systemLabels,
		NetworkMode:      networkMode,
		NetworksKnown:    networksKnown,
		Networks:         networks,
		Attachments:      sortedAttachments(attached),
		User:             user,
		HealthTest:       healthTest,
		ImageHealthTest:  imageHealthTest,
		ImageUser:        imageUser,
		ImageVolumes:     imageVolumes,
		ImageEnv:         imageEnv,
		ImageLabels:      imageLabels,
		Entrypoint:       entrypoint,
		Command:          command,
		CapAdd:           capAdd,
		Init:             init,
		Cpuset:           cpuset,
		Resources:        res,
	}
	p.readRuntimeFields(data, live)
	return live, nil
}

// podmanCapabilities returns the sets behind Podman's reported CapAdd and
// CapDrop, and the latter. Both are nil where the sets do not reflect the
// request: a privileged container ignores capDrop, and an image with the
// io.containers.capabilities label can replace the default set.
func podmanCapabilities(data *define.InspectContainerData) (*CapabilitySets, []string) {
	if data.Config == nil || data.HostConfig == nil || data.HostConfig.Privileged {
		return nil, nil
	}
	if _, labelled := data.Config.Labels["io.containers.capabilities"]; labelled {
		return nil, nil
	}
	bounding := normalizeCaps(data.BoundingCaps)
	added, dropped := normalizeCaps(data.HostConfig.CapAdd), normalizeCaps(data.HostConfig.CapDrop)
	// added = bounding - default and dropped = default - bounding, which gives
	// back the default set the engine compared against (its containers.conf).
	defaults := slices.Clone(dropped)
	for _, c := range bounding {
		if !slices.Contains(added, c) {
			defaults = append(defaults, c)
		}
	}
	slices.Sort(defaults)
	return &CapabilitySets{Bounding: bounding, Default: defaults}, dropped
}

func (p *PodmanEngine) EnsureNetwork(ctx context.Context, name string) error {
	exists, err := podmannetwork.Exists(p.operationContext(ctx), name, nil)
	if err != nil {
		return fmt.Errorf("checking network: %w", err)
	}
	if exists {
		logger.Debug("network already exists", "name", name)
		return nil
	}
	// DNS must be enabled explicitly: the REST API defaults it to off, which
	// would leave service names unresolvable on the implicit stack network.
	_, err = podmannetwork.Create(p.operationContext(ctx), &nettypes.Network{
		Name:       name,
		Driver:     "bridge",
		DNSEnabled: true,
		Labels: map[string]string{
			"dill.managed": "true",
			"dill.stack":   name,
		},
	})
	if err != nil {
		return fmt.Errorf("creating network %s: %w", name, err)
	}
	logger.Debug("network created", "name", name)
	return nil
}

func (p *PodmanEngine) RemoveImage(ctx context.Context, image string, force bool) error {
	if force {
		// podman rmi --force removes every container that uses the image. That
		// is not the caller's to take, so a forced removal is refused while any
		// container uses the image, and callers name the tag they own.
		data, err := images.GetImage(p.operationContext(ctx), image, nil)
		if podmanNotFound(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("removing image %s: %w", image, err)
		}
		if data == nil || data.ImageData == nil || data.ID == "" {
			return fmt.Errorf("removing image %s: inspect returned an empty ID", image)
		}
		all := true
		users, err := containers.List(p.operationContext(ctx), &containers.ListOptions{
			All:     &all,
			Filters: map[string][]string{"ancestor": {data.ID}},
		})
		if err != nil {
			return fmt.Errorf("removing image %s: %w", image, err)
		}
		if len(users) > 0 {
			return fmt.Errorf("removing image %s: %w: container %s still uses it", image, ErrImageKept, users[0].ID)
		}
	}
	// By full ID or full name: Podman looks a short name up in every registry,
	// so one that is gone could name another image.
	target, err := p.removalTarget(ctx, image)
	if podmanNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("removing image %s: %w", image, err)
	}
	opts := new(images.RemoveOptions).WithForce(force)
	report, errs := images.Remove(p.removalContext(ctx), []string{target}, opts)
	var failures []error
	for _, err := range errs {
		if err != nil && !podmanNotFound(err) {
			failures = append(failures, err)
		}
	}
	if err := errors.Join(failures...); err != nil {
		// Podman answers a removal with 200 and puts the outcome in the
		// report's exit code, as podman rmi documents it: 1 when the image is
		// not there, 2 when a container or a child image still uses it. One
		// image is removed here, so the code is about that image.
		switch {
		case report != nil && report.ExitCode == 1:
			return nil
		case report != nil && report.ExitCode == 2:
			return fmt.Errorf("removing image %s: %w: %w", image, ErrImageKept, err)
		}
		// By ID, an image with more than one name is refused with a plain
		// error that asks for force and carries no exit code of its own. The
		// image is still there under its names, which is what keeping it is.
		if !force {
			if data, ierr := images.GetImage(p.operationContext(ctx), image, nil); ierr == nil && data != nil && data.ImageData != nil &&
				strings.HasPrefix(data.ID, image) && len(data.RepoTags) > 1 {
				return fmt.Errorf("removing image %s: %w: %w", image, ErrImageKept, err)
			}
		}
		return fmt.Errorf("removing image %s: %w", image, err)
	}
	logger.Debug("image removed", "image", image)
	return nil
}

// EnsureVolume creates a stack-owned volume with dill labels if it does not
// exist. Existing volumes (including Compose-created ones) are left untouched.
func (p *PodmanEngine) EnsureVolume(ctx context.Context, name, stackName string) error {
	exists, err := podmanvolumes.Exists(p.operationContext(ctx), name, nil)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	_, err = podmanvolumes.Create(p.operationContext(ctx), entitiesTypes.VolumeCreateOptions{
		Name: name,
		Labels: map[string]string{
			"dill.managed": "true",
			"dill.stack":   stackName,
		},
		IgnoreIfExists: true,
	}, nil)
	if err != nil {
		return fmt.Errorf("creating volume %s: %w", name, err)
	}
	logger.Debug("volume created", "name", name, "stack", stackName)
	return nil
}

// CreateSnapshotMarker creates a marker. One that is there already is an
// error: the create would leave its labels, which name another run.
func (p *PodmanEngine) CreateSnapshotMarker(ctx context.Context, name string, labels map[string]string) error {
	v, err := p.InspectVolume(ctx, name)
	if err != nil {
		return err
	}
	if v != nil {
		return fmt.Errorf("volume %s is there already", name)
	}
	_, err = podmanvolumes.Create(p.operationContext(ctx), entitiesTypes.VolumeCreateOptions{Name: name, Labels: labels}, nil)
	return err
}

// ListSnapshotMarkers lists the volumes of a stack's markers.
func (p *PodmanEngine) ListSnapshotMarkers(ctx context.Context, stack string) ([]VolumeInfo, error) {
	reports, err := p.listVolumes(ctx, new(podmanvolumes.ListOptions).WithFilters(map[string][]string{
		"label": {JobStackLabel + "=" + stack},
	}))
	if err != nil {
		return nil, err
	}
	out := make([]VolumeInfo, 0, len(reports))
	for _, v := range reports {
		out = append(out, VolumeInfo{Name: v.Name, Labels: v.Labels})
	}
	return out, nil
}

// RemoveSnapshotMarker removes the marker of a restore or a move, and no other
// volume.
func (p *PodmanEngine) RemoveSnapshotMarker(ctx context.Context, name string) error {
	v, err := p.InspectVolume(ctx, name)
	if err != nil || v == nil {
		return err
	}
	if v.Labels[SnapshotRunLabel] == "" && v.Labels[MoveMarkLabel] == "" {
		return fmt.Errorf("volume %s is not a marker; retained", name)
	}
	if err := removeMarker(p.DeleteVolume(ctx, name)); err != nil {
		return fmt.Errorf("removing marker %s: %w", name, err)
	}
	return nil
}

// ListStackVolumes returns volumes labelled as owned by the stack.
func (p *PodmanEngine) ListStackVolumes(ctx context.Context, stackName string) ([]string, error) {
	opts := new(podmanvolumes.ListOptions).WithFilters(map[string][]string{
		"label": {"dill.stack=" + stackName, "dill.managed=true"},
	})
	reports, err := p.listVolumes(ctx, opts)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(reports))
	for _, r := range reports {
		names = append(names, r.Name)
	}
	sort.Strings(names)
	return names, nil
}

// CLIEndpoint is the exact endpoint used by this adapter.
func (p *PodmanEngine) CLIEndpoint() string { return p.socket }

func (p *PodmanEngine) Close() error { return nil }

func toSpecPortMapping(pb config.PortBinding) (nettypes.PortMapping, error) {
	var containerPort uint16
	if _, err := fmt.Sscan(pb.Target, &containerPort); err != nil {
		return nettypes.PortMapping{}, fmt.Errorf("invalid container port %q", pb.Target)
	}
	pm := nettypes.PortMapping{
		ContainerPort: containerPort,
		HostIP:        pb.HostIP,
		Protocol:      pb.Protocol,
	}
	if pb.Published != "" {
		var hostPort uint16
		if _, err := fmt.Sscan(pb.Published, &hostPort); err != nil {
			return nettypes.PortMapping{}, fmt.Errorf("invalid host port %q", pb.Published)
		}
		pm.HostPort = hostPort
	}
	return pm, nil
}

func volumeOptions(vm config.VolumeMount) []string {
	var opts []string
	if vm.ReadOnly {
		opts = append(opts, "ro")
	}
	if vm.Type == "bind" && vm.Propagation != "" {
		opts = append(opts, vm.Propagation)
	}
	if vm.Relabel != "" {
		opts = append(opts, vm.RelabelOption())
	}
	return opts
}

// podmanHealth is a declared health check as Podman takes it. Docker gives what
// is left out its defaults. Podman takes the zero as it is: a run fails at once
// without a timeout, is never made without an interval, and one failure is
// enough without retries. So Docker's defaults are sent.
func podmanHealth(hc *config.HealthCheck) *manifest.Schema2HealthConfig {
	test, err := config.NormalizeHealthCheckTest(hc.Test)
	if err != nil || len(test) == 0 {
		return nil
	}
	out := &manifest.Schema2HealthConfig{Test: test, Interval: 30 * time.Second, Timeout: 30 * time.Second, Retries: 3}
	if hc.Retries != nil {
		out.Retries = *hc.Retries
	}
	if d, err := config.ParsePklDuration(hc.Interval); err == nil && d > 0 {
		out.Interval = d
	}
	if d, err := config.ParsePklDuration(hc.Timeout); err == nil && d > 0 {
		out.Timeout = d
	}
	if d, err := config.ParsePklDuration(hc.StartPeriod); err == nil && d > 0 {
		out.StartPeriod = d
	}
	return out
}
