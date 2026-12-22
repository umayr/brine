package orchestrator

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	imagetypes "github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/strslice"
	volumetypes "github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"
	"github.com/docker/docker/errdefs"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/docker/go-connections/nat"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/log"
)

type DockerEngine struct {
	cli            *client.Client
	disposable     bool
	broker         bool
	brokerEndpoint string
	brokerTarget   *coordination.Target
	preparedImages preparedImageConstraint
	networkMu      sync.Mutex // serialises declared-network creation across services
}

func (d *DockerEngine) EngineName() string { return "docker" }

// EnforceDisposableVolumes is configured before concurrent deployment begins.
func (d *DockerEngine) EnforceDisposableVolumes() error {
	if d.broker {
		return ErrDisposableUnsupported
	}
	d.disposable = true
	return nil
}

func (d *DockerEngine) EnforcePreparedImages(images map[string]PreparedImage) error {
	if !d.disposable && !d.broker {
		return ErrDisposableUnavailable
	}
	return d.preparedImages.install(images)
}

func NewDockerEngine() (*DockerEngine, error) {
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, err
	}
	return &DockerEngine{cli: cli}, nil
}

// NewDockerEngineAt uses an explicit endpoint without importing Docker's ambient
// host, API-version or TLS configuration. CLI callers validate local-only syntax
// before reaching this constructor.
func NewDockerEngineAt(endpoint string) (*DockerEngine, error) {
	cli, err := client.NewClientWithOpts(client.WithHost(endpoint), client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, err
	}
	return &DockerEngine{cli: cli}, nil
}

// NewDockerEngineWithClient uses an invocation-owned qualified HTTP client.
// No environment/socket fallback is imported. The caller retains transport
// ownership and must close it after the engine and operation are finished.
func NewDockerEngineWithClient(endpoint string, httpClient *http.Client) (*DockerEngine, error) {
	if httpClient == nil {
		return nil, fmt.Errorf("qualified client required")
	}
	cli, err := client.NewClientWithOpts(client.WithHost(endpoint), client.WithHTTPClient(httpClient), client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, err
	}
	return &DockerEngine{cli: cli}, nil
}

func (d *DockerEngine) PullImage(ctx context.Context, img string, w io.Writer) error {
	if err := pullSlots.Acquire(ctx, 1); err != nil {
		return err
	}
	defer pullSlots.Release(1)
	if d.disposable {
		return ErrDisposableUnsupported
	}
	logger.Debug("pulling image", "image", img)
	rc, err := d.cli.ImagePull(ctx, img, imagetypes.PullOptions{Platform: PlatformFrom(ctx)})
	if err != nil {
		return fmt.Errorf("pull %s: %w", img, err)
	}
	defer rc.Close()

	type layerState struct{ current, total int64 }
	layers := make(map[string]*layerState)

	dec := json.NewDecoder(rc)
	for {
		var msg struct {
			Status         string `json:"status"`
			Error          string `json:"error"`
			ID             string `json:"id"`
			ProgressDetail struct {
				Current int64 `json:"current"`
				Total   int64 `json:"total"`
			} `json:"progressDetail"`
		}
		if err := dec.Decode(&msg); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return fmt.Errorf("pull %s: %w", img, ctxErr)
			}
			if err == io.EOF {
				break
			}
			return err
		}
		if msg.Error != "" {
			return fmt.Errorf("pull %s: %s", img, msg.Error)
		}
		logger.Debug("pull", "image", img, "status", msg.Status)

		switch msg.Status {
		case "Downloading":
			if msg.ID != "" && msg.ProgressDetail.Total > 0 {
				if layers[msg.ID] == nil {
					layers[msg.ID] = &layerState{}
				}
				layers[msg.ID].current = msg.ProgressDetail.Current
				layers[msg.ID].total = msg.ProgressDetail.Total
				var cur, tot int64
				for _, lp := range layers {
					cur += lp.current
					tot += lp.total
				}
				if tot > 0 {
					fmt.Fprintf(w, "%s / %s\n", formatBytes(cur), formatBytes(tot))
				}
			}
		case "Pull complete", "Already exists":
			if lp := layers[msg.ID]; lp != nil {
				lp.current = lp.total
			}
		}
	}
	return nil
}

func formatBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

func (d *DockerEngine) ImageExists(ctx context.Context, img string) (bool, error) {
	inspect, _, err := d.cli.ImageInspectWithRaw(ctx, img)
	if err != nil {
		if client.IsErrNotFound(err) {
			return false, nil
		}
		return false, err
	}
	// A local image of another platform does not satisfy the requested one.
	return platformMatches(ctx, inspect.Os, inspect.Architecture, inspect.Variant, true), nil
}

// LocalImageID returns the local image ID, or "" when the image is absent.
func (d *DockerEngine) LocalImageID(ctx context.Context, img string) (string, error) {
	inspect, _, err := d.cli.ImageInspectWithRaw(ctx, img)
	if err != nil {
		if client.IsErrNotFound(err) {
			return "", nil
		}
		return "", err
	}
	if inspect.ID == "" {
		return "", fmt.Errorf("inspect image %q returned an empty ID; image may be retained", img)
	}
	if !platformMatches(ctx, inspect.Os, inspect.Architecture, inspect.Variant, true) {
		return "", nil
	}
	return inspect.ID, nil
}

// DisposableImage rejects missing metadata instead of assuming no implicit volumes.
func (d *DockerEngine) DisposableImage(ctx context.Context, image string) (string, []string, error) {
	data, _, err := d.cli.ImageInspectWithRaw(ctx, image)
	if err != nil || data.ID == "" || data.Config == nil {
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

// volumeMounts builds a container's mounts. Named volumes are stack-scoped and
// created with ownership labels; external volumes are mounted as-is. A probe
// creates nothing. Tmpfs mounts the mount API cannot express are returned apart.
func (d *DockerEngine) volumeMounts(ctx context.Context, name string, volumes []config.VolumeMount, stackName, probe string) ([]mount.Mount, map[string]string, error) {
	mounts := make([]mount.Mount, 0, len(volumes))
	var tmpfsMap map[string]string
	var err error
	for _, v := range volumes {
		source := v.Source
		if v.Type == "volume" {
			source = v.EngineName(stackName)
			if probe != "" {
				if source, err = probeVolume(ctx, d, v, source, stackName); err != nil {
					return nil, nil, fmt.Errorf("service %s: %w", name, err)
				}
			} else if v.Declaration != nil {
				if _, err := declared(ctx, d, source, stackName, *v.Declaration, true); err != nil {
					return nil, nil, err
				}
			} else if !v.External && source != "" {
				if err := d.EnsureVolume(ctx, source, stackName); err != nil {
					return nil, nil, fmt.Errorf("service %s: %w", name, err)
				}
			}
		}
		mt := mount.TypeVolume
		switch v.Type {
		case "bind":
			mt = mount.TypeBind
		case "tmpfs":
			mt = mount.TypeTmpfs
			opts := tmpfsOptions(v)
			// The mount API of this Docker version cannot clear noexec, nosuid
			// or nodev, nor express mode 0: such mounts use HostConfig.Tmpfs,
			// which takes mount options and applies the engine's noexec, nosuid
			// and nodev defaults before them.
			if !(opts.NoExec && opts.NoSuid && opts.NoDev) || (opts.Mode != nil && *opts.Mode == 0) {
				if tmpfsMap == nil {
					tmpfsMap = map[string]string{}
				}
				tmpfsMap[v.Target] = strings.Join(opts.EngineOptions(), ",")
				continue
			}
			m := mount.Mount{Type: mt, Target: v.Target}
			if opts.Size > 0 || opts.Mode != nil {
				m.TmpfsOptions = &mount.TmpfsOptions{SizeBytes: opts.Size}
				if opts.Mode != nil {
					m.TmpfsOptions.Mode = os.FileMode(*opts.Mode)
				}
			}
			mounts = append(mounts, m)
			continue
		}
		m := mount.Mount{
			Type:     mt,
			Source:   source,
			Target:   v.Target,
			ReadOnly: v.ReadOnly,
		}
		if probe != "" && v.Type == "volume" {
			// Never let a probe fill an empty volume from the image.
			m.VolumeOptions = &mount.VolumeOptions{NoCopy: true}
			// Docker refuses a read-only anonymous volume.
			m.ReadOnly = m.ReadOnly && source != ""
		}
		if v.Propagation != "" {
			m.BindOptions = &mount.BindOptions{Propagation: mount.Propagation(v.Propagation)}
		}
		mounts = append(mounts, m)
	}
	return mounts, tmpfsMap, nil
}

// secretBinds mounts secret files read-only.
func secretBinds(secrets []config.ResolvedSecret) []mount.Mount {
	var mounts []mount.Mount
	for _, secret := range secrets {
		mounts = append(mounts, mount.Mount{Type: mount.TypeBind, Source: secret.HostPath, Target: secret.Target, ReadOnly: true})
	}
	return mounts
}

func (d *DockerEngine) StartService(ctx context.Context, name string, svc *config.Service, stackName string) (string, error) {
	secrets, target, err := secretMounts(ctx, name, svc)
	if err != nil {
		return "", err
	}
	if len(secrets) > 0 {
		if err := d.secretFilesSupported(ctx); err != nil {
			return "", err
		}
	}
	return d.startService(ctx, name, svc, stackName, secrets, target)
}

func (d *DockerEngine) startService(ctx context.Context, name string, svc *config.Service, stackName string, secrets []config.ResolvedSecret, target string) (string, error) {
	if svc.RequiresPrivilege() && !privilegeAuthorized(ctx, d) {
		return "", privilegeError(svc)
	}
	image, constrained, err := d.preparedImages.resolve(name, svc.Image)
	retainOnFailure, _ := ctx.Value(savedReplacementStartKey{}).(bool)
	if err != nil || (constrained && !d.disposable && !d.broker) || (retainOnFailure && (!constrained || !d.disposable || d.broker)) {
		return "", ErrDisposableUnavailable
	}
	if d.disposable || d.broker {
		var profileErr error
		if d.broker {
			profileErr = validateBrokerService(svc)
		} else {
			profileErr = ValidateDisposableProfile(ctx, &config.DillConfig{Services: map[string]*config.Service{name: svc}})
		}
		if err := profileErr; err != nil {
			return "", err
		}
		id, volumes, err := d.DisposableImage(ctx, image)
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

	// Build port bindings.
	portBindings := nat.PortMap{}
	exposedPorts := nat.PortSet{}
	for _, p := range ports {
		proto := p.Protocol
		if proto == "" {
			proto = "tcp"
		}
		containerPort := nat.Port(fmt.Sprintf("%s/%s", p.Target, proto))
		exposedPorts[containerPort] = struct{}{}
		if p.Published != "" {
			hostBinding := nat.PortBinding{HostIP: p.HostIP, HostPort: p.Published}
			portBindings[containerPort] = append(portBindings[containerPort], hostBinding)
		}
	}

	probe := probing(ctx)
	mounts, tmpfsMap, err := d.volumeMounts(ctx, name, volumes, stackName, probe)
	if err != nil {
		return "", err
	}

	if probe == "" {
		for _, v := range svc.CarriedVolumes {
			mounts = append(mounts, mount.Mount{Type: mount.TypeVolume, Source: v.Source, Target: v.Target, ReadOnly: v.ReadOnly})
		}
	}

	mounts = append(mounts, secretBinds(secrets)...)

	// Build env slice.
	env := make([]string, 0, len(svc.Environment))
	for k, v := range svc.Environment {
		env = append(env, k+"="+v)
	}

	labels := map[string]string{
		"dill.managed":     "true",
		"dill.service":     name,
		"dill.stack":       stackName,
		"dill.config-hash": "",
	}
	if hash, err := config.SecretServiceConfigHash(stackName, name, svc, target, secrets); err != nil {
		return "", fmt.Errorf("service %s: %w", name, err)
	} else {
		labels["dill.config-hash"] = hash
		if svc.DownHookDigest != "" {
			labels["dill.down-hooks-sha256"] = svc.DownHookDigest
		}
	}
	if target == config.SecretFileTarget {
		labels[SecretFilesLabel] = "1"
	} else if len(secrets) > 0 {
		labels[SecretEnabledLabel] = "true"
	}
	applyBrokerLabels(ctx, labels)
	if len(svc.CarriedVolumes) > 0 {
		labels[CarriedVolumesLabel] = "1"
	}
	for k, v := range svc.Labels {
		labels[k] = v
	}

	containerName := svc.EffectiveContainerName(stackName, name)

	containerCfg := &container.Config{
		Image:        image,
		Env:          env,
		Labels:       labels,
		ExposedPorts: exposedPorts,
		Entrypoint:   strslice.StrSlice(svc.Entrypoint),
		Cmd:          strslice.StrSlice(svc.Command),
	}
	if svc.User != "" {
		containerCfg.User = svc.User
	}
	containerCfg.WorkingDir = svc.WorkingDir
	containerCfg.Hostname = svc.NormalizedHostname()
	containerCfg.StopSignal = svc.StopSignal
	if g := svc.StopGracePeriod; g != nil {
		seconds := int(*g)
		containerCfg.StopTimeout = &seconds
	}
	containerCfg.Tty, containerCfg.OpenStdin = svc.TTY, svc.StdinOpen
	if svc.HealthCheck != nil {
		containerCfg.Healthcheck = toDockerHealthCheck(svc.HealthCheck)
	}

	hostResources := container.Resources{
		Devices:           toDeviceMappings(svc.Devices),
		CpusetCpus:        string(svc.Cpuset),
		Memory:            resources.Memory,
		MemoryReservation: resources.MemoryReservation,
		NanoCPUs:          resources.NanoCPUs,
		CPUShares:         resources.CPUShares,
	}
	if resources.PidsLimit != 0 {
		pids := resources.PidsLimit
		hostResources.PidsLimit = &pids
	}

	hostResources.Ulimits = dockerUlimits(svc)

	hostCfg := &container.HostConfig{
		Privileged:    svc.Privileged,
		PortBindings:  portBindings,
		Mounts:        mounts,
		RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyMode(svc.Restart), MaximumRetryCount: svc.RetryLimit()},
		CapAdd:        strslice.StrSlice(svc.CapAdd),
		CapDrop:       strslice.StrSlice(svc.CapDrop),
		SecurityOpt:   securityOptions(svc),
		PidMode:       container.PidMode(svc.PidMode),
		Resources:     hostResources,
		Tmpfs:         tmpfsMap,

		ReadonlyRootfs: svc.ReadOnlyRootFilesystem,
		GroupAdd:       groupEntries(svc),
		ExtraHosts:     extraHostEntries(svc),

		Sysctls:    maps.Clone(svc.Sysctls),
		DNS:        svc.NormalizedDNS(),
		DNSSearch:  svc.DNSSearch,
		DNSOptions: svc.DNSOptions,
	}
	if svc.ShmSize != nil {
		hostCfg.ShmSize = *svc.ShmSize
	}
	if l := svc.Logging; l != nil {
		hostCfg.LogConfig = container.LogConfig{Type: l.Driver, Config: l.Options()}
	}
	resolvedNets, err := svc.ResolveNetworks(stackName, name)
	if err != nil {
		return "", fmt.Errorf("service %s: %w", name, err)
	}
	if len(resolvedNets) > 0 {
		if d.disposable || d.broker {
			return "", ErrDisposableUnsupported
		}
		if probe == "" {
			d.networkMu.Lock()
			err := ensureDeclaredNetworks(ctx, d, stackName, resolvedNets)
			d.networkMu.Unlock()
			if err != nil {
				return "", fmt.Errorf("service %s: %w", name, err)
			}
		}
	}
	if svc.NetworkOwner != "" && probe == "" {
		if svc.NamespaceID == "" {
			return "", fmt.Errorf("network namespace owner ID required")
		}
		hostCfg.NetworkMode = container.NetworkMode("container:" + svc.NamespaceID)
	} else if len(resolvedNets) > 0 {
		// The first network (sorted by engine name) is the primary one.
		hostCfg.NetworkMode = container.NetworkMode(resolvedNets[0].EngineName)
	} else if svc.NetworkMode != "" {
		hostCfg.NetworkMode = container.NetworkMode(svc.NetworkMode)
	}
	if svc.Init != nil {
		hostCfg.Init = svc.Init
	}

	// Attach to the per-stack user-defined network (enables DNS by service name).
	// Skip if the service uses a special network mode (host, container:X, etc.).
	var netCfg *network.NetworkingConfig
	if len(resolvedNets) > 0 {
		endpoints := make(map[string]*network.EndpointSettings, len(resolvedNets))
		for _, r := range resolvedNets {
			endpoints[r.EngineName] = &network.EndpointSettings{Aliases: r.Aliases}
		}
		netCfg = &network.NetworkingConfig{EndpointsConfig: endpoints}
	} else if svc.NetworkMode == "" && svc.NetworkOwner == "" {
		netCfg = &network.NetworkingConfig{
			EndpointsConfig: map[string]*network.EndpointSettings{
				stackName: {Aliases: []string{name}},
			},
		}
	}

	var platform *ocispec.Platform
	if svc.Platform != "" {
		os, arch, variant := config.SplitPlatform(svc.Platform)
		platform = &ocispec.Platform{OS: os, Architecture: arch, Variant: variant}
	}
	if probe != "" {
		// A probe joins no network, so network settings are left out.
		containerCfg.Labels = map[string]string{ProbeLabel: stackName}
		containerCfg.ExposedPorts = nil
		hostCfg.NetworkMode = "none"
		hostCfg.PortBindings, hostCfg.ExtraHosts = nil, nil
		hostCfg.DNS, hostCfg.DNSSearch, hostCfg.DNSOptions = nil, nil, nil
		_, err := d.cli.ContainerCreate(ctx, containerCfg, hostCfg, nil, platform, probe)
		if err == nil {
			err = checkMarkers(ctx, name, stackName, volumes, d.openProbe(probe))
		}
		return "", finishProbe(ctx, name, svc, volumes, probe, err, d.removeProbe)
	}
	resp, err := d.cli.ContainerCreate(ctx, containerCfg, hostCfg, netCfg, platform, containerName)
	if err != nil {
		return "", propagationRejected(name, volumes, fmt.Errorf("create %s: outcome may be unknown; container %q may be retained: %w", name, containerName, err))
	}
	// A prepared replacement must stop on the first uncertain response.
	// In particular, do not delete its new container to compensate for start.
	removeFailed := func(cleanupCtx context.Context, id string) error {
		return d.cli.ContainerRemove(cleanupCtx, id, container.RemoveOptions{Force: true})
	}
	if retainOnFailure {
		if _, valid := checkedPreparedID(resp.ID); !valid || len(resp.ID) != 64 {
			return "", fmt.Errorf("create %s did not return an immutable container ID; result may be retained", name)
		}
		removeFailed = nil
	}
	keep := len(svc.CarriedVolumes) > 0 && !svc.CarriedHeld
	if keep {
		removeFailed = nil
	}
	if err := startCreated(ctx, ctx, name, containerName, resp.ID, func() error {
		if err := beforeStart(ctx, resp.ID); err != nil {
			return err
		}
		return propagationRejected(name, volumes, d.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}))
	}, removeFailed); err != nil {
		if retainOnFailure {
			return resp.ID, err
		}
		if keep {
			stopKept(ctx, func(ctx context.Context) error { return d.StopService(ctx, resp.ID) })
			return "", &KeptError{err}
		}
		return "", err
	}
	logger.Debug("container started", "service", name, "id", resp.ID[:12])
	return resp.ID, nil
}

func (d *DockerEngine) StopService(ctx context.Context, name string) error {
	logger.Debug("stopping service", "service", name)
	// No timeout: the engine waits for the container's own stop grace period
	// (10 seconds when none was set).
	err := d.cli.ContainerStop(ctx, name, container.StopOptions{})
	if client.IsErrNotFound(err) || errdefs.IsNotModified(err) {
		return nil
	}
	return err
}

func (d *DockerEngine) RemoveService(ctx context.Context, name string) error {
	logger.Debug("removing container", "name", name)
	err := d.cli.ContainerRemove(ctx, name, container.RemoveOptions{})
	if client.IsErrNotFound(err) {
		return nil
	}
	return err
}

func (d *DockerEngine) IsReady(ctx context.Context, name string, hasHealthCheck bool) (bool, error) {
	info, err := d.cli.ContainerInspect(ctx, name)
	if err != nil {
		return false, err
	}
	// Docker reports a container waiting for its next restart as running too.
	if !info.State.Running || info.State.Restarting {
		// Crash-loop detection: exited non-zero and already restarted at least once.
		if info.State.ExitCode != 0 && info.RestartCount > 0 {
			return false, fmt.Errorf("%w: container %s is crash-looping (exit %d, %d restart(s))", ErrConditionFailed,
				name, info.State.ExitCode, info.RestartCount)
		}
		if info.HostConfig != nil {
			return false, exitedForGood(name, info.State.Status, string(info.HostConfig.RestartPolicy.Name), info.State.ExitCode)
		}
		return false, nil
	}
	if hasHealthCheck {
		if info.State.Health == nil {
			return false, nil
		}
		if info.State.Health.Status == "unhealthy" {
			return false, fmt.Errorf("%w: container %s is unhealthy", ErrConditionFailed, name)
		}
		return info.State.Health.Status == "healthy", nil
	}
	return true, nil
}

func (d *DockerEngine) ListStack(ctx context.Context, stackName string) ([]string, error) {
	f := filters.NewArgs(
		filters.Arg("label", "dill.managed=true"),
		filters.Arg("label", "dill.stack="+stackName),
	)
	cs, err := d.cli.ContainerList(ctx, container.ListOptions{
		All:     true,
		Filters: f,
	})
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(cs))
	for _, c := range cs {
		if len(c.Names) > 0 {
			names = append(names, strings.TrimPrefix(c.Names[0], "/"))
		}
	}
	return names, nil
}

func (d *DockerEngine) ListStacks(ctx context.Context) ([]StackStatus, error) {
	f := filters.NewArgs(filters.Arg("label", "dill.managed=true"))
	cs, err := d.cli.ContainerList(ctx, container.ListOptions{
		All:     true,
		Filters: f,
	})
	if err != nil {
		return nil, err
	}
	byName := make(map[string]*StackStatus)
	for _, c := range cs {
		name := c.Labels["dill.stack"]
		if name == "" {
			continue
		}
		st := byName[name]
		if st == nil {
			st = &StackStatus{Name: name, Engine: "docker"}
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

func (d *DockerEngine) InspectConfig(ctx context.Context, name string) (*LiveConfig, error) {
	info, err := d.cli.ContainerInspect(ctx, name)
	if err != nil {
		if client.IsErrNotFound(err) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, name)
		}
		return nil, err
	}

	if info.Config == nil || info.HostConfig == nil || info.NetworkSettings == nil {
		return nil, config.ErrSecretUnavailable
	}

	created, _ := time.Parse(time.RFC3339Nano, info.Created) // information only

	// Env: split "KEY=VAL" pairs into a map.
	env := make(map[string]string, len(info.Config.Env))
	for _, e := range info.Config.Env {
		if k, v, ok := strings.Cut(e, "="); ok {
			env[k] = v
		}
	}

	ports := dockerPorts(info.HostConfig.NetworkMode, info.HostConfig.PortBindings, info.Config.ExposedPorts)

	var networks []string
	networksKnown := info.NetworkSettings.Networks != nil
	netAliases := map[string][]string{}
	for name, ep := range info.NetworkSettings.Networks {
		networks = append(networks, name)
		if ep != nil {
			netAliases[name] = ep.Aliases
		} else {
			netAliases[name] = nil
		}
	}
	sort.Strings(networks)

	// Mounts → []config.VolumeMount.
	// For named volumes Docker resolves Source to the host path
	// (/var/lib/docker/volumes/<name>/_data). Use the Name field instead so
	// comparisons against the desired config (which uses the volume name) work.
	var volumes, anonymous []config.VolumeMount
	unread := false
	for _, m := range info.Mounts {
		source := m.Source
		if m.Type == "volume" && m.Name != "" {
			source = m.Name
		}
		vm := config.VolumeMount{
			Type:     string(m.Type),
			Source:   source,
			Target:   m.Destination,
			ReadOnly: !m.RW,
		}
		if m.Type == mount.TypeBind {
			vm.Propagation = string(m.Propagation)
		}
		volumes = append(volumes, vm)
		if m.Type == mount.TypeVolume && m.Name != "" {
			switch volume, err := d.cli.VolumeInspect(ctx, m.Name); {
			case err != nil:
				unread = true
			default:
				if dockerAnonymous(m.Name, volume.Labels) {
					anonymous = append(anonymous, vm)
				}
			}
		}
	}
	sortMounts(volumes)
	sortMounts(anonymous)

	// Labels: strip dill.* system labels.
	userLabels := make(map[string]string)
	systemLabels := make(map[string]string)
	for k, v := range info.Config.Labels {
		if strings.HasPrefix(k, config.SystemLabelPrefix) {
			systemLabels[k] = v
		} else {
			userLabels[k] = v
		}
	}

	var healthTest []string
	if info.Config.Healthcheck != nil {
		healthTest = info.Config.Healthcheck.Test
	}
	// An undeclared check is inherited from the image. If the image cannot be
	// inspected the inherited check stays unknown, so the caller sees a difference.
	var imageHealthTest []string
	if healthTest != nil {
		if img, _, err := d.cli.ImageInspectWithRaw(ctx, info.Image); err == nil && img.Config != nil && img.Config.Healthcheck != nil {
			imageHealthTest = img.Config.Healthcheck.Test
		}
	}

	init := info.HostConfig.Init != nil && *info.HostConfig.Init

	res := config.ResourceLimits{
		Memory:            info.HostConfig.Resources.Memory,
		MemoryReservation: info.HostConfig.Resources.MemoryReservation,
		NanoCPUs:          info.HostConfig.Resources.NanoCPUs,
		CPUShares:         info.HostConfig.Resources.CPUShares,
	}
	if info.HostConfig.Resources.PidsLimit != nil {
		res.PidsLimit = *info.HostConfig.Resources.PidsLimit
	}

	platform := ""
	if info.Image != "" {
		image, _, err := d.cli.ImageInspectWithRaw(ctx, info.Image)
		switch {
		case err == nil:
			platform = livePlatform(image.Os, image.Architecture, image.Variant, true)
		case !client.IsErrNotFound(err):
			return nil, err
		}
	}
	tmpfs := parseDockerTmpfs(info.HostConfig.Tmpfs)
	for _, m := range info.HostConfig.Mounts {
		if m.Type != mount.TypeTmpfs {
			continue
		}
		opts := config.TmpfsOptions{NoExec: true, NoSuid: true, NoDev: true}
		if m.TmpfsOptions != nil {
			opts.Size = m.TmpfsOptions.SizeBytes
			if mode := int(m.TmpfsOptions.Mode); mode != 0 {
				opts.Mode = &mode
			}
		}
		tmpfs = append(tmpfs, LiveTmpfs{Target: m.Target, Options: opts})
	}
	sortedTmpfs(tmpfs)

	ulimits := map[string]config.Ulimit{}
	for _, u := range info.HostConfig.Resources.Ulimits {
		if u != nil {
			ulimits[u.Name] = config.Ulimit{Soft: u.Soft, Hard: u.Hard}
		}
	}

	return &LiveConfig{
		StopSignal:   info.Config.StopSignal,
		StopTimeout:  info.Config.StopTimeout,
		Ulimits:      ulimits,
		Sysctls:      maps.Clone(info.HostConfig.Sysctls),
		SysctlsKnown: true,
		TTY:          info.Config.Tty,
		StdinOpen:    info.Config.OpenStdin,
		ShmSize:      info.HostConfig.ShmSize,
		DNS:          slices.Clone(info.HostConfig.DNS),
		DNSSearch:    slices.Clone(info.HostConfig.DNSSearch),
		DNSOptions:   slices.Clone(info.HostConfig.DNSOptions),

		HostConfigKnown: true,
		Privileged:      info.HostConfig.Privileged,
		HasTmpfs:        len(tmpfs) > 0,
		ReadOnlyRootFS:  info.HostConfig.ReadonlyRootfs,
		CapDrop:         normalizeCaps(info.HostConfig.CapDrop),
		CapDropKnown:    true,
		NoNewPrivileges: parseNoNewPrivileges(info.HostConfig.SecurityOpt),
		Hostname:        info.Config.Hostname,
		GroupAdd:        slices.Clone([]string(info.HostConfig.GroupAdd)),
		Platform:        platform,
		WorkingDir:      info.Config.WorkingDir,
		ExtraHosts:      slices.Clone(info.HostConfig.ExtraHosts),
		LogDriver:       info.HostConfig.LogConfig.Type,
		LogOptions:      maps.Clone(info.HostConfig.LogConfig.Config),
		Tmpfs:           tmpfs,
		PIDMode:         string(info.HostConfig.PidMode), IPCMode: string(info.HostConfig.IpcMode), UTSMode: string(info.HostConfig.UTSMode), CgroupNSMode: string(info.HostConfig.CgroupnsMode),
		HasDevices:       len(info.HostConfig.Devices) > 0 || len(info.HostConfig.DeviceRequests) > 0 || len(info.HostConfig.DeviceCgroupRules) > 0,
		MountsKnown:      true,
		UserNSMode:       string(info.HostConfig.UsernsMode),
		ID:               info.ID,
		InspectedName:    strings.TrimPrefix(info.Name, "/"),
		Image:            info.Config.Image,
		ImageID:          info.Image,
		Created:          created,
		Env:              env,
		Ports:            ports,
		Volumes:          volumes,
		AnonymousVolumes: anonymous,
		VolumesUnread:    unread,
		RestartPolicy:    string(info.HostConfig.RestartPolicy.Name),
		RestartRetries:   info.HostConfig.RestartPolicy.MaximumRetryCount,
		UserLabels:       userLabels,
		SystemLabels:     systemLabels,
		NetworkMode:      string(info.HostConfig.NetworkMode),
		NetworksKnown:    networksKnown,
		Networks:         networks,
		Attachments:      attachmentsFromAliases(netAliases),
		User:             info.Config.User,
		HealthTest:       healthTest,
		ImageHealthTest:  imageHealthTest,
		Entrypoint:       []string(info.Config.Entrypoint),
		Command:          []string(info.Config.Cmd),
		CapAdd:           normalizeCaps(info.HostConfig.CapAdd),
		Init:             init,
		Cpuset:           info.HostConfig.Resources.CpusetCpus,
		Resources:        res,
	}, nil
}

func (d *DockerEngine) StartExisting(ctx context.Context, name string) error {
	err := d.cli.ContainerStart(ctx, name, container.StartOptions{})
	if err != nil && client.IsErrNotFound(err) {
		return fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	return err
}

func (d *DockerEngine) ServiceStatus(ctx context.Context, name string) (*ContainerStatus, error) {
	inspected, err := d.cli.ContainerInspect(ctx, name)
	if client.IsErrNotFound(err) {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	if err != nil {
		return nil, err
	}
	list, err := d.cli.ContainerList(ctx, container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("id", inspected.ID))})
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	c := list[0]
	id := c.ID
	if len(id) > 12 {
		id = id[:12]
	}
	var ports []string
	for _, p := range c.Ports {
		if p.PublicPort != 0 {
			ports = append(ports, fmt.Sprintf("%s:%d->%d/%s", p.IP, p.PublicPort, p.PrivatePort, p.Type))
		}
	}
	sort.Strings(ports)
	cname := name
	if len(c.Names) > 0 {
		cname = strings.TrimPrefix(c.Names[0], "/")
	}
	startedAt := ""
	if inspected.ContainerJSONBase != nil && inspected.State != nil {
		startedAt = inspected.State.StartedAt
	}
	return &ContainerStatus{
		StartedAt: startedAt,
		Name:      cname,
		ID:        id,
		State:     c.State,
		Status:    c.Status,
		Image:     c.Image,
		Ports:     ports,
	}, nil
}

func (d *DockerEngine) Logs(ctx context.Context, name string, opts LogOptions, w io.Writer) error {
	since, err := normalizeLogSince(opts.Since)
	if err != nil {
		return err
	}
	tailStr := "all"
	if opts.Tail > 0 {
		tailStr = strconv.Itoa(opts.Tail)
	}
	// A container with a TTY has one raw stream; without one the engine
	// multiplexes stdout and stderr.
	info, err := d.cli.ContainerInspect(ctx, name)
	if err != nil {
		return fmt.Errorf("logs %s: %w", name, err)
	}
	rc, err := d.cli.ContainerLogs(ctx, name, container.LogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Follow:     opts.Follow,
		Tail:       tailStr,
		Since:      since,
		Timestamps: opts.Timestamps,
	})
	if err != nil {
		return fmt.Errorf("logs %s: %w", name, err)
	}
	defer rc.Close()
	if info.Config != nil && info.Config.Tty {
		_, err = io.Copy(w, rc)
	} else {
		_, err = stdcopy.StdCopy(w, w, rc)
	}
	return err
}

func (d *DockerEngine) EnsureNetwork(ctx context.Context, name string) error {
	list, err := d.cli.NetworkList(ctx, network.ListOptions{
		Filters: filters.NewArgs(filters.Arg("name", name)),
	})
	if err != nil {
		return fmt.Errorf("listing networks: %w", err)
	}
	for _, n := range list {
		if n.Name == name {
			logger.Debug("network already exists", "name", name)
			return nil
		}
	}
	_, err = d.cli.NetworkCreate(ctx, name, network.CreateOptions{
		Driver: "bridge",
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

func (d *DockerEngine) RemoveNetwork(ctx context.Context, name string) error {
	live, err := d.cli.NetworkInspect(ctx, name, network.InspectOptions{})
	if client.IsErrNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect network %s: %w", name, err)
	}
	if live.Labels["dill.managed"] != "true" || live.Labels["dill.stack"] != name || live.ID == "" {
		return fmt.Errorf("network %q is not owned by stack %q", name, name)
	}
	return fmt.Errorf("network %q retained: Docker resolves deletion targets as names or IDs and cannot guarantee identity-safe removal; remove manually after verifying ownership", name)
}

func (d *DockerEngine) RemoveImage(ctx context.Context, image string, force bool) error {
	if force {
		// Docker's force removes an image that stopped containers use, and
		// by ID it untags every name the image has. Neither is the caller's
		// to take, so a forced removal is refused while any container uses
		// the image and callers name the tag they own, which Docker untags
		// alone.
		inspect, _, err := d.cli.ImageInspectWithRaw(ctx, image)
		if err != nil {
			if client.IsErrNotFound(err) {
				return nil
			}
			return fmt.Errorf("removing image %s: %w", image, err)
		}
		users, err := d.cli.ContainerList(ctx, container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("ancestor", inspect.ID))})
		if err != nil {
			return fmt.Errorf("removing image %s: %w", image, err)
		}
		if len(users) > 0 {
			return fmt.Errorf("removing image %s: %w: container %s still uses it", image, ErrImageKept, users[0].ID)
		}
	}
	_, err := d.cli.ImageRemove(ctx, image, imagetypes.RemoveOptions{Force: force})
	if err != nil {
		if client.IsErrNotFound(err) {
			return nil
		}
		if errdefs.IsConflict(err) {
			return fmt.Errorf("removing image %s: %w: %w", image, ErrImageKept, err)
		}
		return fmt.Errorf("removing image %s: %w", image, err)
	}
	logger.Debug("image removed", "image", image)
	return nil
}

// EnsureVolume creates a stack-owned volume with dill labels if it does not
// exist. Existing volumes (including Compose-created ones) are left untouched.
func (d *DockerEngine) EnsureVolume(ctx context.Context, name, stackName string) error {
	if (d.disposable || d.broker) && (stackName == "" || name == "") {
		return ErrDisposableOwnership
	}
	live, err := d.cli.VolumeInspect(ctx, name)
	if err == nil {
		if d.disposable || d.broker {
			if live.Name != name {
				return ErrDisposableUnavailable
			}
			return checkDisposableSettings(stackName, "local", disposableSettings{live.Driver, live.Options, live.Labels})
		}
		return nil
	}
	if !client.IsErrNotFound(err) {
		if d.disposable || d.broker {
			return ErrDisposableUnavailable
		}
		return err
	}
	live, err = d.cli.VolumeCreate(ctx, volumetypes.CreateOptions{
		Name: name,
		Labels: map[string]string{
			"dill.managed": "true",
			"dill.stack":   stackName,
		},
	})
	if err != nil {
		if d.disposable || d.broker {
			return ErrDisposableUnavailable
		}
		return fmt.Errorf("creating volume %s: %w", name, err)
	}
	if d.disposable || d.broker {
		if live.Name != name {
			return ErrDisposableUnavailable
		}
		if err := checkDisposableSettings(stackName, "local", disposableSettings{live.Driver, live.Options, live.Labels}); err != nil {
			return err
		}
	}
	logger.Debug("volume created", "name", name, "stack", stackName)
	return nil
}

// CreateSnapshotMarker creates a marker. One that is there already is an
// error: the create would leave its labels, which name another run.
func (d *DockerEngine) CreateSnapshotMarker(ctx context.Context, name string, labels map[string]string) error {
	v, err := d.InspectVolume(ctx, name)
	if err != nil {
		return err
	}
	if v != nil {
		return fmt.Errorf("volume %s is there already", name)
	}
	_, err = d.cli.VolumeCreate(ctx, volumetypes.CreateOptions{Name: name, Labels: labels})
	return err
}

// ListSnapshotMarkers lists the volumes of a stack's markers.
func (d *DockerEngine) ListSnapshotMarkers(ctx context.Context, stack string) ([]VolumeInfo, error) {
	resp, err := d.cli.VolumeList(ctx, volumetypes.ListOptions{Filters: filters.NewArgs(filters.Arg("label", JobStackLabel+"="+stack))})
	if err != nil {
		return nil, err
	}
	out := make([]VolumeInfo, 0, len(resp.Volumes))
	for _, v := range resp.Volumes {
		out = append(out, VolumeInfo{Name: v.Name, Labels: v.Labels})
	}
	return out, nil
}

// RemoveSnapshotMarker removes a marker, and no other volume.
func (d *DockerEngine) RemoveSnapshotMarker(ctx context.Context, name string) error {
	v, err := d.InspectVolume(ctx, name)
	if err != nil || v == nil {
		return err
	}
	if v.Labels[SnapshotRunLabel] == "" {
		return fmt.Errorf("volume %s is not a snapshot marker; retained", name)
	}
	if err := d.cli.VolumeRemove(ctx, name, false); err != nil && !client.IsErrNotFound(err) {
		return fmt.Errorf("removing snapshot marker %s: %w", name, err)
	}
	return nil
}

// ListStackVolumes returns volumes labelled as owned by the stack.
func (d *DockerEngine) ListStackVolumes(ctx context.Context, stackName string) ([]string, error) {
	f := filters.NewArgs(filters.Arg("label", "dill.stack="+stackName), filters.Arg("label", "dill.managed=true"))
	resp, err := d.cli.VolumeList(ctx, volumetypes.ListOptions{Filters: f})
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(resp.Volumes))
	for _, v := range resp.Volumes {
		names = append(names, v.Name)
	}
	sort.Strings(names)
	return names, nil
}

func (d *DockerEngine) RemoveVolume(ctx context.Context, name, stackName string, force bool) error {
	live, err := d.cli.VolumeInspect(ctx, name)
	if client.IsErrNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect volume %s: %w", name, err)
	}
	if live.Labels["dill.managed"] != "true" || live.Labels["dill.stack"] != stackName || stackName == "" {
		return fmt.Errorf("volume %q is not owned by stack %q; retained", name, stackName)
	}
	return fmt.Errorf("volume %q retained: safe deletion by immutable identity is unavailable; remove manually after verifying ownership", name)
}

// CLIEndpoint is the exact endpoint used by this adapter.
func (d *DockerEngine) CLIEndpoint() string { return d.cli.DaemonHost() }

func (d *DockerEngine) Close() error { return d.cli.Close() }

func isPortConflict(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "address already in use") ||
		strings.Contains(msg, "port is already allocated") ||
		strings.Contains(msg, "bind: address already in use")
}

func toDeviceMappings(devices []config.Device) []container.DeviceMapping {
	out := make([]container.DeviceMapping, 0, len(devices))
	for _, d := range devices {
		d = d.Normalized()
		out = append(out, container.DeviceMapping{PathOnHost: d.HostPath, PathInContainer: d.ContainerPath, CgroupPermissions: d.Permissions})
	}
	return out
}

func toDockerHealthCheck(hc *config.HealthCheck) *container.HealthConfig {
	test, err := config.NormalizeHealthCheckTest(hc.Test)
	if err != nil || len(test) == 0 {
		return nil
	}
	cfg := &container.HealthConfig{Test: test}
	if hc.Retries != nil {
		cfg.Retries = *hc.Retries
	}
	if d, err := config.ParsePklDuration(hc.Interval); err == nil && d > 0 {
		cfg.Interval = d
	}
	if d, err := config.ParsePklDuration(hc.Timeout); err == nil && d > 0 {
		cfg.Timeout = d
	}
	if d, err := config.ParsePklDuration(hc.StartPeriod); err == nil && d > 0 {
		cfg.StartPeriod = d
	}
	return cfg
}

func (d *DockerEngine) PreviewResources(ctx context.Context, stack string, names []string) ([]PreviewResource, error) {
	out := []PreviewResource{}
	n, err := d.cli.NetworkInspect(ctx, stack, network.InspectOptions{})
	if err != nil && !client.IsErrNotFound(err) {
		return nil, err
	}
	fact := PreviewResource{Kind: "network", Name: stack, Exists: err == nil, ID: n.ID}
	if err == nil {
		fact.ActualName = n.Name
		fact.Settings, err = json.Marshal(struct {
			Driver, Scope                       string
			Internal, IPv6, Attachable, Ingress bool
			IPAM                                network.IPAM
			Options, Labels                     map[string]string
		}{n.Driver, n.Scope, n.Internal, n.EnableIPv6, n.Attachable, n.Ingress, n.IPAM, n.Options, n.Labels})
		if err != nil {
			return nil, err
		}
	}
	out = append(out, fact)
	for _, name := range previewNames(names) {
		v, err := d.cli.VolumeInspect(ctx, name)
		if err != nil && !client.IsErrNotFound(err) {
			return nil, err
		}
		f := PreviewResource{Kind: "volume", Name: name, Exists: err == nil}
		if err == nil {
			f.ActualName = v.Name
			f.Settings, err = json.Marshal(struct {
				Name, Driver, Scope, CreatedAt, Mountpoint string
				Options, Labels                            map[string]string
			}{v.Name, v.Driver, v.Scope, v.CreatedAt, v.Mountpoint, v.Options, v.Labels})
			if err != nil {
				return nil, err
			}
		}
		out = append(out, f)
	}
	return out, nil
}
