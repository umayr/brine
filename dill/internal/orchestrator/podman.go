package orchestrator

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	specs "github.com/opencontainers/runtime-spec/specs-go"
	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/log"
	nettypes "go.podman.io/common/libnetwork/types"
	"go.podman.io/image/v5/manifest"
)

func podmanNotFound(err error) bool {
	var apiErr *errorhandling.ErrorModel
	return errors.As(err, &apiErr) && apiErr.Code() == http.StatusNotFound
}

type PodmanEngine struct {
	conn            context.Context
	socket          string
	disposable      bool
	broker          bool
	brokerEndpoint  string
	qualifiedBroker *coordination.PodmanTarget
	preparedImages  preparedImageConstraint
	networkMu       sync.Mutex // serialises declared-network creation across services
}

func (p *PodmanEngine) EngineName() string { return "podman" }

// EnforceDisposableVolumes is configured before concurrent deployment begins.
func (p *PodmanEngine) EnforceDisposableVolumes() error {
	if p.broker {
		return ErrDisposableUnsupported
	}
	p.disposable = true
	return nil
}

func (p *PodmanEngine) EnforcePreparedImages(images map[string]PreparedImage) error {
	if !p.disposable && !p.broker {
		return ErrDisposableUnavailable
	}
	return p.preparedImages.install(images)
}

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

func (p *PodmanEngine) PullImage(ctx context.Context, img string, w io.Writer) error {
	if err := pullSlots.Acquire(ctx, 1); err != nil {
		return err
	}
	defer pullSlots.Release(1)
	if p.disposable {
		return ErrDisposableUnsupported
	}
	logger.Debug("pulling image", "image", img)
	var pullOptions *images.PullOptions
	if platform := PlatformFrom(ctx); platform != "" {
		os, arch, variant := config.SplitPlatform(platform)
		pullOptions = (&images.PullOptions{}).WithOS(os).WithArch(arch)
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

func (p *PodmanEngine) ImageExists(ctx context.Context, img string) (bool, error) {
	exists, err := images.Exists(p.operationContext(ctx), img, nil)
	if err != nil || !exists || PlatformFrom(ctx) == "" {
		return exists, err
	}
	// A local image of another platform does not satisfy the requested one.
	id, err := p.LocalImageID(ctx, img)
	return id != "", err
}

// LocalImageID returns the local image ID, or "" when the image is absent.
func (p *PodmanEngine) LocalImageID(ctx context.Context, img string) (string, error) {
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
	if !platformMatches(ctx, data.Os, data.Architecture, "", false) {
		return "", nil
	}
	return data.ID, nil
}

// DisposableImage rejects missing metadata instead of assuming no implicit volumes.
func (p *PodmanEngine) DisposableImage(ctx context.Context, image string) (string, []string, error) {
	data, err := images.GetImage(p.operationContext(ctx), image, nil)
	if err != nil || data == nil || data.ImageData == nil || data.ID == "" || data.Config == nil {
		if err != nil && ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		return "", nil, ErrDisposableUnavailable
	}
	volumes := make([]string, 0, len(data.Config.Volumes))
	for target := range data.Config.Volumes {
		volumes = append(volumes, target)
	}
	sort.Strings(volumes)
	return data.ID, volumes, nil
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

func (p *PodmanEngine) StartService(ctx context.Context, name string, svc *config.Service, stackName string) (string, error) {
	secrets, target, err := secretMounts(ctx, name, svc)
	if err != nil {
		return "", err
	}
	if len(secrets) > 0 {
		if err := p.secretFilesSupported(ctx); err != nil {
			return "", err
		}
	}
	return p.startService(ctx, name, svc, stackName, secrets, target)
}

func (p *PodmanEngine) startService(ctx context.Context, name string, svc *config.Service, stackName string, secrets []config.ResolvedSecret, target string) (string, error) {
	if svc.RequiresPrivilege() && !privilegeAuthorized(ctx, p) {
		return "", privilegeError(svc)
	}
	image, constrained, err := p.preparedImages.resolve(name, svc.Image)
	if err != nil || (constrained && !p.disposable && !p.broker) {
		return "", ErrDisposableUnavailable
	}
	if p.disposable || p.broker {
		var profileErr error
		if p.broker {
			profileErr = validateBrokerService(svc)
		} else {
			profileErr = ValidateDisposableProfile(ctx, &config.DillConfig{Services: map[string]*config.Service{name: svc}})
		}
		if err := profileErr; err != nil {
			return "", err
		}
		id, volumes, err := p.DisposableImage(ctx, image)
		if err != nil {
			return "", err
		}
		if len(volumes) > 0 {
			return "", ErrDisposableUnsupported
		}
		if constrained && !preparedImageMatches(id, image) {
			return "", ErrDisposableUnavailable
		}
		if !constrained {
			image = id
		} // otherwise preserve the compared canonical ID
	}
	for key := range svc.Labels {
		if strings.HasPrefix(key, config.SystemLabelPrefix) {
			return "", config.ErrSecretUnavailable
		}
	}

	if err := ValidateCapabilities("podman", map[string]*config.Service{name: svc}); err != nil {
		return "", err
	}
	image = cmp.Or(svc.PinnedImage, image)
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
	applyBrokerPodmanNamespace(ctx, s)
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
	} else if len(secrets) > 0 {
		s.Labels[SecretEnabledLabel] = "true"
	}
	applyBrokerLabels(ctx, s.Labels)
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

	probe := probing(ctx)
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
		if p.disposable || p.broker {
			return "", ErrDisposableUnsupported
		}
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
			s.Networks[r.EngineName] = nettypes.PerNetworkOptions{Aliases: r.Aliases}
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
			err = checkMarkers(ctx, name, stackName, volumes, p.openProbe(probe))
		}
		return "", finishProbe(ctx, name, svc, volumes, probe, err, p.removeProbe)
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
		if err := beforeStart(ctx, res.ID); err != nil {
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
	err := containers.Stop(p.operationContext(ctx), name, nil)
	if podmanNotFound(err) {
		return nil
	}
	return err
}

func (p *PodmanEngine) RemoveService(ctx context.Context, name string) error {
	logger.Debug("removing container", "name", name)
	force := false
	result, err := containers.Remove(p.operationContext(ctx), name, &containers.RemoveOptions{Force: &force})
	if podmanNotFound(err) {
		err = nil
	}
	return errors.Join(err, errors.Join(reports.RmReportsErrs(result)...))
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
		Status:    state,
		Image:     data.ImageName,
		Ports:     ports,
	}, nil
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

	stdoutCh := make(chan string, 64)
	stderrCh := make(chan string, 64)

	var wg sync.WaitGroup
	var writeMu sync.Mutex
	wg.Add(2)
	writeLines := func(ch <-chan string) {
		defer wg.Done()
		for line := range ch {
			writeMu.Lock()
			fmt.Fprint(w, line)
			writeMu.Unlock()
		}
	}
	go writeLines(stdoutCh)
	go writeLines(stderrCh)

	err = containers.Logs(p.operationContext(ctx), name, opts, stdoutCh, stderrCh)
	close(stdoutCh)
	close(stderrCh)
	wg.Wait()
	if err == nil {
		err = ctx.Err()
	}
	return err
}

func (p *PodmanEngine) InspectConfig(ctx context.Context, name string) (*LiveConfig, error) {
	data, err := p.inspectConfigData(ctx, name)
	if err != nil {
		if podmanNotFound(err) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, name)
		}
		return nil, err
	}

	// Env: split "KEY=VAL" pairs into a map.
	env := make(map[string]string)
	if data.Config != nil {
		for _, e := range data.Config.Env {
			if k, v, ok := strings.Cut(e, "="); ok {
				env[k] = v
			}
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
	netAliases := map[string][]string{}
	if networksKnown {
		for name, ep := range data.NetworkSettings.Networks {
			networks = append(networks, name)
			if ep != nil {
				netAliases[name] = ep.Aliases
			} else {
				netAliases[name] = nil
			}
		}
	}
	sort.Strings(networks)

	// Mounts → []config.VolumeMount.
	// Same normalisation as Docker: use Name for named volumes so comparisons
	// against the desired config (volume name) work correctly.
	var volumes, anonymous []config.VolumeMount
	unread := false
	for _, m := range data.Mounts {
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
	var imageHealthTest []string
	if data.Image != "" {
		image, err := images.GetImage(p.operationContext(ctx), data.Image, nil)
		switch {
		case err == nil && image != nil && image.ImageData != nil:
			platform = livePlatform(image.Os, image.Architecture, "", false)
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
		AnonymousVolumes: anonymous,
		VolumesUnread:    unread,
		RestartPolicy:    restartPolicy,
		RestartRetries:   restartRetries,
		UserLabels:       userLabels,
		SystemLabels:     systemLabels,
		NetworkMode:      networkMode,
		NetworksKnown:    networksKnown,
		Networks:         networks,
		Attachments:      attachmentsFromAliases(netAliases),
		User:             user,
		HealthTest:       healthTest,
		ImageHealthTest:  imageHealthTest,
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

func (p *PodmanEngine) RemoveNetwork(ctx context.Context, name string) error {
	live, err := podmannetwork.Inspect(p.operationContext(ctx), name, nil)
	if err != nil {
		if podmanNotFound(err) {
			return nil
		}
		return fmt.Errorf("inspect network %s: %w", name, err)
	}
	if live.Labels["dill.managed"] != "true" || live.Labels["dill.stack"] != name || live.ID == "" {
		return fmt.Errorf("network %q is not owned by stack %q", name, name)
	}
	return fmt.Errorf("network %q retained: Podman resolves deletion targets as names or IDs and cannot guarantee identity-safe removal; remove manually after verifying ownership", name)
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
	opts := new(images.RemoveOptions).WithForce(force)
	report, errs := images.Remove(p.operationContext(ctx), []string{image}, opts)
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
	if p.disposable || p.broker {
		if stackName == "" || name == "" {
			return ErrDisposableOwnership
		}
		live, err := podmanvolumes.Inspect(p.operationContext(ctx), name, nil)
		if err == nil {
			if live == nil || live.Name != name {
				return ErrDisposableUnavailable
			}
			return checkDisposableSettings(stackName, "local", disposableSettings{live.Driver, live.Options, live.Labels})
		}
		if !podmanNotFound(err) {
			return ErrDisposableUnavailable
		}
		created, err := podmanvolumes.Create(p.operationContext(ctx), entitiesTypes.VolumeCreateOptions{
			Name:           name,
			Labels:         map[string]string{"dill.managed": "true", "dill.stack": stackName},
			IgnoreIfExists: false,
		}, nil)
		if err != nil || created == nil || created.Name != name {
			return ErrDisposableUnavailable
		}
		return checkDisposableSettings(stackName, "local", disposableSettings{created.Driver, created.Options, created.Labels})
	}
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
	reports, err := podmanvolumes.List(p.operationContext(ctx), new(podmanvolumes.ListOptions).WithFilters(map[string][]string{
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

// RemoveSnapshotMarker removes a marker, and no other volume.
func (p *PodmanEngine) RemoveSnapshotMarker(ctx context.Context, name string) error {
	v, err := p.InspectVolume(ctx, name)
	if err != nil || v == nil {
		return err
	}
	if v.Labels[SnapshotRunLabel] == "" {
		return fmt.Errorf("volume %s is not a snapshot marker; retained", name)
	}
	if err := podmanvolumes.Remove(p.operationContext(ctx), name, nil); err != nil && !podmanNotFound(err) {
		return fmt.Errorf("removing snapshot marker %s: %w", name, err)
	}
	return nil
}

// ListStackVolumes returns volumes labelled as owned by the stack.
func (p *PodmanEngine) ListStackVolumes(ctx context.Context, stackName string) ([]string, error) {
	opts := new(podmanvolumes.ListOptions).WithFilters(map[string][]string{
		"label": {"dill.stack=" + stackName, "dill.managed=true"},
	})
	reports, err := podmanvolumes.List(p.operationContext(ctx), opts)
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

func (p *PodmanEngine) RemoveVolume(ctx context.Context, name, stackName string, force bool) error {
	live, err := podmanvolumes.Inspect(p.operationContext(ctx), name, nil)
	if podmanNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect volume %s: %w", name, err)
	}
	if live == nil {
		return fmt.Errorf("inspect volume %s: empty response", name)
	}
	if live.Labels["dill.managed"] != "true" || live.Labels["dill.stack"] != stackName || stackName == "" {
		return fmt.Errorf("volume %q is not owned by stack %q; retained", name, stackName)
	}
	return fmt.Errorf("volume %q retained: safe deletion by immutable identity is unavailable; remove manually after verifying ownership", name)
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
	return opts
}

func (p *PodmanEngine) PreviewResources(ctx context.Context, stack string, names []string) ([]PreviewResource, error) {
	out := []PreviewResource{}
	n, err := podmannetwork.Inspect(p.operationContext(ctx), stack, nil)
	if err != nil && !podmanNotFound(err) {
		return nil, err
	}
	fact := PreviewResource{Kind: "network", Name: stack, Exists: err == nil}
	if err == nil {
		fact.ID = n.ID
		fact.ActualName = n.Name
		// The inspect report also contains runtime container/IP/MAC attachments.
		// Bind the complete network configuration, not that endpoint census.
		settings := n.Network
		settings.Created = time.Time{}
		fact.Settings, err = json.Marshal(settings)
		if err != nil {
			return nil, err
		}
	}
	out = append(out, fact)
	for _, name := range previewNames(names) {
		v, err := podmanvolumes.Inspect(p.operationContext(ctx), name, nil)
		if err != nil && !podmanNotFound(err) {
			return nil, err
		}
		f := PreviewResource{Kind: "volume", Name: name, Exists: err == nil}
		if err == nil {
			f.ActualName = v.Name
			f.Settings, err = json.Marshal(struct {
				Name, Driver, CreatedAt, Mountpoint string
				Options, Labels                     map[string]string
			}{v.Name, v.Driver, v.CreatedAt.UTC().Format(time.RFC3339Nano), v.Mountpoint, v.Options, v.Labels})
			if err != nil {
				return nil, err
			}
		}
		out = append(out, f)
	}
	return out, nil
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
