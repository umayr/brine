// Package composeproject describes a running Compose project, as an engine
// reports it, as Compose data for Brine's converter. It reads nothing itself.
//
// Only what differs from the image's own settings is written. What Compose data
// cannot say is a note, and what the app may not work without is a blocker:
// nothing is left out silently.
package composeproject

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"gopkg.in/yaml.v3"
)

// Labels Compose puts on what it makes.
const (
	ProjectLabel = "com.docker.compose.project"
	serviceLabel = "com.docker.compose.service"
	numberLabel  = "com.docker.compose.container-number"
	oneOffLabel  = "com.docker.compose.oneoff"
	dependsLabel = "com.docker.compose.depends_on"
	networkLabel = "com.docker.compose.network"
)

// ownLabels are prefixes of the labels tools put on containers for themselves.
var ownLabels = []string{"com.docker.compose.", "io.portainer.", "io.podman.compose.", "desktop.docker.io/", unitLabel}

// unitLabel is what Podman puts on a container that a systemd unit runs, and
// podman-compose on every container it makes.
const unitLabel = "PODMAN_SYSTEMD_UNIT"

// unitName is a unit that can be named in a command as it is.
var unitName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@:-]*\.service$`)

// ErrServiceGone is a chosen service that has no container.
var ErrServiceGone = errors.New("a chosen service has no container")

// Container is one container of the project.
type Container struct {
	Inspect container.InspectResponse
	// Image is the one the container was made from, or nil when it is gone.
	Image *image.InspectResponse
	// Named is the ID of the image its reference names now, or "".
	Named string
}

// Input is what was read from the engine.
type Input struct {
	Project string
	// Stack is the name of the stack to be made.
	Stack            string
	Podman, Rootless bool
	Containers       []Container
	// Services are those to describe; empty means all.
	Services []string
	// Networks are those the containers are on, by engine name.
	Networks map[string]network.Inspect
	// Volumes gives the Compose project a volume was made for, by engine name.
	Volumes map[string]string
	// Others are the host's containers outside the project.
	Others []Neighbour
	// TooLarge is a project of more containers than are read: it has none here.
	TooLarge bool
}

// Description is the project as Compose data.
type Description struct {
	// Compose holds no environment value.
	Compose string
	// Environment holds them, by service and name.
	Environment     map[string]map[string]string
	Notes, Blockers []string
	// Services are all of the project's, and Shared is what the described ones
	// have in common with others.
	Services []Service
	Shared   []Shared
	// Version changes when what is described changes, but not with the stack's
	// name. It is made from no environment value.
	Version string
}

type object = map[string]any

type describer struct {
	in            Input
	out           Description
	volumes       object
	volumeKeys    map[string]string // engine name to the key it is declared under
	networks      object
	containerByID map[string]string // full container ID to service
	serviceExists map[string]bool
	chosen        map[string]bool
	shared        map[string]bool // networks that others use too, by engine name
	service       string          // the one being described
}

func (d *describer) note(format string, args ...any) {
	d.out.Notes = append(d.out.Notes, d.service+": "+fmt.Sprintf(format, args...))
}

func (d *describer) block(format string, args ...any) {
	d.out.Blockers = append(d.out.Blockers, d.service+": "+fmt.Sprintf(format, args...))
}

// escape keeps Compose from reading $ in a value as a variable.
func escape(s string) string { return strings.ReplaceAll(s, "$", "$$") }

func escapeAll(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = escape(s)
	}
	return out
}

// Describe writes the project's services, or the chosen ones. It fails when it
// has none, and with ErrServiceGone when a chosen one is not there.
func Describe(in Input) (Description, error) {
	out, err := describe(in)
	if err != nil {
		return Description{}, err
	}
	in.Stack = ""
	unnamed, err := describe(in)
	if err != nil {
		return Description{}, err
	}
	out.Version = unnamed.version(in)
	return out, nil
}

func describe(in Input) (Description, error) {
	d := &describer{in: in, volumes: object{}, volumeKeys: map[string]string{}, networks: object{},
		containerByID: map[string]string{}, serviceExists: map[string]bool{}, chosen: map[string]bool{}, shared: map[string]bool{}}
	d.out.Environment = map[string]map[string]string{}
	byService := map[string][]Container{}
	for _, c := range in.Containers {
		labels := c.Inspect.Config.Labels
		name := labels[serviceLabel]
		d.service = strings.TrimPrefix(c.Inspect.Name, "/")
		switch {
		case strings.EqualFold(labels[oneOffLabel], "true"):
			d.note("a one-off container of docker compose run, which is left out.")
		case name == "":
			d.note("this container has no Compose service name and is left out.")
		default:
			byService[name] = append(byService[name], c)
			d.containerByID[c.Inspect.ID] = name
			d.serviceExists[name] = true
		}
	}
	if len(byService) == 0 {
		return Description{}, fmt.Errorf("the project has no service")
	}
	for _, name := range in.Services {
		if !d.serviceExists[name] {
			return Description{}, ErrServiceGone
		}
		d.chosen[name] = true
	}
	if len(in.Services) == 0 {
		d.chosen = d.serviceExists
	}
	d.share(byService)
	services := object{}
	recorded := false
	for _, name := range slices.Sorted(maps.Keys(byService)) {
		containers := byService[name]
		d.out.Services = append(d.out.Services, Service{name, slices.ContainsFunc(containers, running)})
		if !d.chosen[name] {
			continue
		}
		slices.SortFunc(containers, func(a, b Container) int {
			number := func(c Container) int { n, _ := strconv.Atoi(c.Inspect.Config.Labels[numberLabel]); return n }
			return cmp.Or(number(a)-number(b), strings.Compare(a.Inspect.Name, b.Inspect.Name))
		})
		d.service = name
		if len(containers) > 1 {
			d.block("it runs %d copies, and Dill runs one.", len(containers))
		}
		services[name] = d.describe(containers[0])
		d.units(containers)
		_, said := containers[0].Inspect.Config.Labels[dependsLabel]
		recorded = recorded || said
	}
	// podman-compose writes no such label.
	if !recorded && len(byService) > 1 {
		d.out.Notes = append(d.out.Notes, "The containers do not say which services depend on which: add that to the recipe.")
	}
	// It reports none, even for a container that has some.
	if in.Podman && in.Rootless {
		d.out.Notes = append(d.out.Notes, "Rootless Podman does not say which devices a container has: add any the app uses under devices, and NVIDIA GPUs under gpus.")
	}
	doc := object{"services": services}
	if len(d.volumes) > 0 {
		doc["volumes"] = d.volumes
	}
	if len(d.networks) > 0 {
		doc["networks"] = d.networks
	}
	text, err := yaml.Marshal(doc)
	if err != nil {
		return Description{}, err
	}
	d.out.Compose = string(text)
	return d.out, nil
}

// units keeps a container from having two owners: a systemd unit that runs one
// has to be stopped on the host first, which Brine cannot do.
func (d *describer) units(containers []Container) {
	systemctl := "sudo systemctl"
	if d.in.Rootless {
		systemctl = "systemctl --user"
	}
	for _, c := range containers {
		unit := c.Inspect.Config.Labels[unitLabel]
		switch {
		case unit == "":
		case !unitName.MatchString(unit):
			d.block("a systemd unit runs it, under a name that cannot be written here: stop and disable that unit first.")
		case strings.HasPrefix(unit, "podman-compose@"):
			// It has the label whether or not the unit was ever installed.
			text := fmt.Sprintf("If systemd starts this project, run %s disable %s so that it does not start it again.", systemctl, unit)
			if !slices.Contains(d.out.Notes, text) {
				d.out.Notes = append(d.out.Notes, text)
			}
		case running(c):
			d.block("systemd unit %s runs it, and would still own it. On the host, run %s disable --now %s first. For a Quadlet file, paste the file under New stack, Paste Compose instead.", unit, systemctl, unit)
		default:
			d.note("systemd unit %s ran it. If that is still enabled, run %s disable %s.", unit, systemctl, unit)
		}
	}
}

func (d *describer) describe(c Container) object {
	s := object{}
	info, cfg, host := c.Inspect, c.Inspect.Config, c.Inspect.HostConfig
	var base imageSettings
	if c.Image != nil && c.Image.Config != nil {
		base = settingsOf(c.Image)
	} else {
		d.note("its image is gone from the host, so every setting of the container is written out.")
	}

	s["image"] = escape(cfg.Image)
	switch {
	case strings.HasPrefix(cfg.Image, "sha256:"):
		d.block("its image has no name to pull or run it by.")
	case c.Named != "" && c.Named != info.Image:
		d.note("%s now names another image than the one running, and a deploy runs that one.", cfg.Image)
	}
	if c.Image != nil && len(c.Image.RepoDigests) == 0 {
		d.note("the image %s is only on this host, not from a registry.", cfg.Image)
	}

	d.process(s, cfg, base)
	d.environment(cfg, base)
	d.labels(s, cfg, base)
	d.health(s, cfg.Healthcheck, base.health)
	d.ports(s, host)
	d.mounts(s, info, host)
	d.attach(s, info)
	d.limits(s, host)
	d.privileges(s, host)
	d.settings(s, info)
	d.dependencies(s, cfg.Labels[dependsLabel])
	return s
}

type imageSettings struct {
	env, cmd, entrypoint       []string
	labels                     map[string]string
	user, workingDir, stopWith string
	health                     *container.HealthConfig
}

func settingsOf(i *image.InspectResponse) imageSettings {
	c := i.Config
	return imageSettings{env: c.Env, cmd: c.Cmd, entrypoint: c.Entrypoint, labels: c.Labels,
		user: c.User, workingDir: c.WorkingDir, stopWith: c.StopSignal, health: c.Healthcheck}
}

func (d *describer) process(s object, cfg *container.Config, base imageSettings) {
	entrypointChanged := !slices.Equal(cfg.Entrypoint, base.entrypoint)
	if entrypointChanged {
		if len(cfg.Entrypoint) == 0 || cfg.Entrypoint[0] == "" {
			d.block("it turns the image's entry point off, which a recipe cannot.")
		} else {
			s["entrypoint"] = escapeAll(cfg.Entrypoint)
		}
	}
	// A changed entry point drops the image's command, so it is written too.
	if entrypointChanged && len(cfg.Cmd) > 0 || !slices.Equal(cfg.Cmd, base.cmd) {
		if len(cfg.Cmd) == 0 || cfg.Cmd[0] == "" {
			d.note("it runs without the image's command, which the recipe cannot say: check its command.")
		} else {
			s["command"] = escapeAll(cfg.Cmd)
		}
	}
	if cfg.User != base.user && cfg.User != "" {
		s["user"] = escape(cfg.User)
	}
	if cfg.WorkingDir != base.workingDir && cfg.WorkingDir != "" && cfg.WorkingDir != "/" {
		s["working_dir"] = escape(cfg.WorkingDir)
	}
	// Podman writes its own default into every container.
	if cfg.StopSignal != base.stopWith && cfg.StopSignal != "" && !(d.in.Podman && cfg.StopSignal == "SIGTERM") {
		s["stop_signal"] = cfg.StopSignal
	}
}

// podmanAdds is a variable Podman puts into a container by itself.
func podmanAdds(name, value string, cfg *container.Config) bool {
	switch name {
	case "container":
		return value == "podman"
	case "HOSTNAME":
		return value == cfg.Hostname
	case "TERM":
		return value == "xterm"
	case "HOME":
		return value == "/root" || value == "/"
	}
	return false
}

func (d *describer) environment(cfg *container.Config, base imageSettings) {
	values := map[string]string{}
	for _, entry := range cfg.Env {
		name, value, set := strings.Cut(entry, "=")
		if !set || name == "" || slices.Contains(base.env, entry) || d.in.Podman && podmanAdds(name, value, cfg) {
			continue
		}
		values[name] = value
	}
	if len(values) > 0 {
		d.out.Environment[d.service] = values
	}
}

func (d *describer) labels(s object, cfg *container.Config, base imageSettings) {
	labels := map[string]string{}
	for _, key := range slices.Sorted(maps.Keys(cfg.Labels)) {
		value := cfg.Labels[key]
		was, inImage := base.labels[key]
		switch {
		case slices.ContainsFunc(ownLabels, func(p string) bool { return strings.HasPrefix(key, p) }), inImage && was == value:
		case key == "" || strings.HasPrefix(key, "dill.") || strings.Contains(key, "$"):
			d.note("the label %q cannot be written and is left out.", key)
		default:
			labels[key] = escape(value)
		}
	}
	if len(labels) > 0 {
		s["labels"] = labels
	}
}

func (d *describer) health(s object, have, image *container.HealthConfig) {
	if have == nil || len(have.Test) == 0 {
		return
	}
	if image != nil && slices.Equal(have.Test, image.Test) && have.Interval == image.Interval && have.Timeout == image.Timeout &&
		have.StartPeriod == image.StartPeriod && have.Retries == image.Retries && have.StartInterval == image.StartInterval {
		return
	}
	if have.Test[0] == "NONE" {
		s["healthcheck"] = object{"disable": true}
		return
	}
	check := object{"test": escapeAll(have.Test)}
	for key, value := range map[string]time.Duration{"interval": have.Interval, "timeout": have.Timeout, "start_period": have.StartPeriod} {
		if value > 0 {
			check[key] = value.String()
		}
	}
	if have.Retries > 0 {
		check["retries"] = have.Retries
	}
	if have.StartInterval > 0 {
		d.note("the health check's start interval is left out.")
	}
	s["healthcheck"] = check
}

func (d *describer) ports(s object, host *container.HostConfig) {
	var out []string
	for port, bindings := range host.PortBindings {
		target, protocol := port.Port(), port.Proto()
		for _, b := range bindings {
			address := b.HostIP
			if d.in.Podman && address == "0.0.0.0" {
				address = ""
			}
			number, err := strconv.Atoi(b.HostPort)
			switch {
			case err != nil || number == 0:
				d.note("port %s is published on a port the engine picks, which a recipe cannot: it is left out.", port)
				continue
			case protocol != "tcp" && protocol != "udp":
				d.note("port %s uses %s and is left out.", port, protocol)
				continue
			case address != "" && net.ParseIP(address).To4() == nil:
				d.note("port %s is published on the IPv6 address %s, which is left out.", port, address)
				continue
			}
			spec := b.HostPort + ":" + target
			if address != "" {
				spec = address + ":" + spec
			}
			if protocol == "udp" {
				spec += "/udp"
			}
			out = append(out, spec)
		}
	}
	if len(out) > 0 {
		slices.Sort(out)
		s["ports"] = slices.Compact(out)
	}
}

var unnamedVolume = regexp.MustCompile(`^[0-9a-f]{64}$`)

var volumeKey = regexp.MustCompile(`[^a-zA-Z0-9_.-]+`)

// declare names a volume of the engine under a key of its own.
func (d *describer) declare(name, wanted string) string {
	if key, ok := d.volumeKeys[name]; ok {
		return key
	}
	wanted = strings.TrimLeft(volumeKey.ReplaceAllString(wanted, "-"), "_.-")
	if wanted == "" {
		wanted = "data"
	}
	key := wanted
	for n := 2; d.volumes[key] != nil; n++ {
		key = wanted + "-" + strconv.Itoa(n)
	}
	d.volumeKeys[name] = key
	d.volumes[key] = object{"external": true, "name": name}
	return key
}

func (d *describer) mounts(s object, info container.InspectResponse, host *container.HostConfig) {
	var out []any
	mounts := slices.Clone(info.Mounts)
	slices.SortFunc(mounts, func(a, b container.MountPoint) int { return strings.Compare(a.Destination, b.Destination) })
	for _, m := range mounts {
		switch m.Type {
		case mount.TypeVolume:
			wanted := strings.TrimPrefix(m.Name, d.in.Project+"_")
			if unnamedVolume.MatchString(m.Name) {
				wanted = d.service + "-data"
				d.note("%s is a volume without a name. It is kept by its ID: do not prune volumes or remove it with the old containers.", m.Destination)
			}
			if d.subpath(host, m.Destination) {
				d.block("%s mounts only part of a volume, which a recipe cannot.", m.Destination)
			}
			out = append(out, object{"type": "volume", "source": d.declare(m.Name, wanted), "target": escape(m.Destination), "read_only": !m.RW})
		case mount.TypeBind:
			// An engine in a virtual machine reports the machine's folders under /host_mnt.
			source := path.Clean(strings.TrimPrefix(m.Source, "/host_mnt"))
			bind := object{"create_host_path": false}
			if p := string(m.Propagation); p != "" && p != "rprivate" {
				bind["propagation"] = p
			}
			for _, option := range strings.Split(m.Mode, ",") {
				if option == "z" || option == "Z" {
					bind["selinux"] = option
				}
			}
			out = append(out, object{"type": "bind", "source": escape(source), "target": escape(m.Destination), "read_only": !m.RW, "bind": bind})
		case mount.TypeTmpfs:
		default:
			d.block("%s is a %s mount, which Dill does not have.", m.Destination, m.Type)
		}
	}
	if len(out) > 0 {
		s["volumes"] = out
	}
	d.tmpfs(s, host)
}

func (d *describer) subpath(host *container.HostConfig, target string) bool {
	return slices.ContainsFunc(host.Mounts, func(m mount.Mount) bool {
		return m.Target == target && m.VolumeOptions != nil && m.VolumeOptions.Subpath != ""
	})
}

func (d *describer) tmpfs(s object, host *container.HostConfig) {
	options := map[string][]string{}
	for target, text := range host.Tmpfs {
		options[target] = nil
		for _, o := range strings.Split(text, ",") {
			key, _, _ := strings.Cut(o, "=")
			switch key {
			case "noexec", "exec", "nosuid", "suid", "nodev", "dev", "size", "mode", "rw":
				options[target] = append(options[target], o)
			case "", "rprivate", "private", "tmpcopyup":
			default:
				d.note("the option %s of the memory folder %s is left out.", o, target)
			}
		}
	}
	for _, m := range host.Mounts {
		if m.Type != mount.TypeTmpfs {
			continue
		}
		options[m.Target] = nil
		if o := m.TmpfsOptions; o != nil {
			if o.SizeBytes > 0 {
				options[m.Target] = append(options[m.Target], "size="+strconv.FormatInt(o.SizeBytes, 10))
			}
			if o.Mode != 0 {
				options[m.Target] = append(options[m.Target], fmt.Sprintf("mode=%o", uint32(o.Mode)))
			}
		}
	}
	var out []string
	for _, target := range slices.Sorted(maps.Keys(options)) {
		if o := options[target]; len(o) > 0 {
			out = append(out, target+":"+strings.Join(o, ","))
		} else {
			out = append(out, target)
		}
	}
	if len(out) > 0 {
		s["tmpfs"] = escapeAll(out)
	}
}

// attach writes the container's networks, or the namespace it uses.
func (d *describer) attach(s object, info container.InspectResponse) {
	mode := info.HostConfig.NetworkMode
	switch {
	case mode.IsHost():
		s["network_mode"] = "host"
		return
	case mode.IsNone():
		s["network_mode"] = "none"
		return
	case mode.IsContainer():
		if owner := d.containerByID[mode.ConnectedContainer()]; owner != "" {
			s["network_mode"] = "service:" + owner
		} else {
			d.block("it shares the network of a container outside this project.")
		}
		return
	}
	if info.NetworkSettings == nil {
		d.block("its networks could not be read.")
		return
	}
	name := strings.TrimPrefix(info.Name, "/")
	// A name given with container_name, which others may call it by. The old
	// container keeps the name, so the recipe cannot take it.
	given := name != "" && !regexp.MustCompile("^"+regexp.QuoteMeta(d.in.Project)+"[-_]"+regexp.QuoteMeta(d.service)+`[-_][0-9]+$`).MatchString(name)
	if given {
		d.note("its container was named %s. The old container keeps that name, so here it is an alias on the network.", name)
	}
	attached := object{}
	onlyDefault := true
	for _, engineName := range slices.Sorted(maps.Keys(info.NetworkSettings.Networks)) {
		endpoint := info.NetworkSettings.Networks[engineName]
		key, external := d.network(engineName)
		if key == "" {
			continue
		}
		// The stack's own networks get new subnets; an external one keeps its.
		fixed := object{}
		if c := endpoint.IPAMConfig; c != nil && (c.IPv4Address != "" || c.IPv6Address != "") {
			if external {
				for option, address := range map[string]string{"ipv4_address": c.IPv4Address, "ipv6_address": c.IPv6Address} {
					if address != "" {
						fixed[option] = address
					}
				}
			} else {
				d.note("its fixed address on %s is left out: that needs a subnet for the network in the recipe.", engineName)
			}
		}
		var aliases []string
		for _, alias := range endpoint.Aliases {
			if alias != d.service && alias != name && !strings.HasPrefix(info.ID, alias) {
				aliases = append(aliases, alias)
			}
		}
		if given {
			aliases = append(aliases, name)
		}
		// Dill names a service on the networks it makes, not on others.
		if external {
			aliases = append(aliases, d.service)
		}
		slices.Sort(aliases)
		options := fixed
		if aliases = slices.Compact(aliases); len(aliases) > 0 {
			options["aliases"] = aliases
		}
		attached[key] = options
		onlyDefault = onlyDefault && key == "default" && len(aliases) == 0
	}
	if len(attached) > 0 && !onlyDefault {
		s["networks"] = attached
	}
}

var networkKey = regexp.MustCompile(`[^a-zA-Z0-9_.-]+`)

// network declares one network and returns its key, or "" for none.
func (d *describer) network(engineName string) (key string, external bool) {
	info, read := d.in.Networks[engineName]
	switch {
	case engineName == "bridge" || d.in.Podman && engineName == "podman":
		d.note("it is on the engine's own %s network; here it joins the stack's network instead.", engineName)
		return "default", false
	case !read:
		d.block("its network %s could not be read.", engineName)
		return "", false
	case info.Driver != "bridge":
		d.block("its network %s uses the %s driver, which is not brought in: write it in the recipe.", engineName, info.Driver)
		return "", false
	}
	own, shared := info.Labels[ProjectLabel] == d.in.Project, d.shared[engineName]
	key = info.Labels[networkLabel]
	if own && !shared && key != "" && engineName == d.in.Project+"_"+key {
		if key == "default" {
			return "default", false
		}
		declared := object{}
		if info.Internal {
			declared["internal"] = true
		}
		// Dill names its network <stack>_<key>, which may be this one's name.
		if d.in.Stack+"_"+key == engineName {
			declared["name"] = d.in.Stack + "-" + key
		}
		if len(info.Options) > 0 && d.networks[key] == nil {
			d.note("the options of the network %s are left out.", key)
		}
		d.networks[key] = declared
		return key, false
	}
	key = strings.TrimLeft(networkKey.ReplaceAllString(engineName, "-"), "_.-")
	if key == "" || key == "default" {
		key = "network-" + key
	}
	if own && !shared && d.networks[key] == nil {
		d.note("the network %s has a fixed name and is used as it is. Removing the old app (docker compose down) would remove it too.", engineName)
	}
	d.networks[key] = object{"external": true, "name": engineName}
	return key, true
}

func (d *describer) limits(s object, host *container.HostConfig) {
	bytes := func(n int64) string { return strconv.FormatInt(n, 10) + "b" }
	if host.Memory > 0 {
		s["mem_limit"] = bytes(host.Memory)
	}
	if host.MemoryReservation > 0 {
		s["mem_reservation"] = bytes(host.MemoryReservation)
	}
	// The engine sets twice the limit by itself.
	if host.MemorySwap != 0 && host.MemorySwap != 2*host.Memory {
		d.note("its swap limit is left out.")
	}
	switch {
	case host.NanoCPUs > 0:
		s["cpus"] = strconv.FormatFloat(float64(host.NanoCPUs)/1e9, 'f', -1, 64)
	case host.CPUQuota > 0:
		period := cmp.Or(host.CPUPeriod, 100000)
		s["cpus"] = strconv.FormatFloat(float64(host.CPUQuota)/float64(period), 'f', -1, 64)
	}
	// 1024 is an engine's own default.
	if host.CPUShares > 0 && host.CPUShares != 1024 {
		s["cpu_shares"] = int(host.CPUShares)
	}
	if host.CpusetCpus != "" {
		s["cpuset"] = host.CpusetCpus
	}
	// Podman gives every container a limit of 2048.
	if p := host.PidsLimit; p != nil && *p > 0 && !(d.in.Podman && *p == 2048) {
		s["pids_limit"] = int(*p)
	}
	if host.ShmSize > 0 && host.ShmSize != 64<<20 && !host.IpcMode.IsHost() {
		s["shm_size"] = bytes(host.ShmSize)
	}
	ulimits := object{}
	for _, u := range host.Ulimits {
		name := strings.ToLower(strings.TrimPrefix(u.Name, "RLIMIT_"))
		ulimits[name] = object{"soft": int(u.Soft), "hard": int(u.Hard)}
	}
	if len(ulimits) > 0 {
		s["ulimits"] = ulimits
	}
	sysctls := map[string]string{}
	for name, value := range host.Sysctls {
		if !(d.in.Podman && name == "net.ipv4.ping_group_range") {
			sysctls[name] = escape(value)
		}
	}
	if len(sysctls) > 0 {
		s["sysctls"] = sysctls
	}
	if host.OomScoreAdj != 0 {
		d.note("its out-of-memory score, %d, is left out.", host.OomScoreAdj)
	}
	if host.OomKillDisable != nil && *host.OomKillDisable {
		d.note("it turns the out-of-memory killer off, which is left out.")
	}
}

var runtimes = []string{"", "runc", "crun", "oci", "io.containerd.runc.v2"}

func (d *describer) privileges(s object, host *container.HostConfig) {
	if host.Privileged {
		s["privileged"] = true
		d.note("it is privileged: its deploy has to allow that.")
	}
	capabilities := func(names []string) []string {
		var out []string
		for _, c := range names {
			out = append(out, strings.TrimPrefix(strings.ToUpper(c), "CAP_"))
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	if add := capabilities(host.CapAdd); slices.Contains(add, "ALL") {
		d.block("it adds every capability, which Dill cannot.")
	} else if len(add) > 0 {
		s["cap_add"] = add
	}
	if drop := capabilities(host.CapDrop); len(drop) > 0 {
		s["cap_drop"] = drop
	}
	var devices []string
	nvidia := false
	for _, device := range host.Devices {
		// What Podman's GPU request became when the container started.
		if d.in.Podman && strings.HasPrefix(device.PathOnHost, "/dev/nvidia") {
			nvidia = true
			continue
		}
		if !strings.HasPrefix(device.PathOnHost, "/dev/") {
			d.block("the device %s is not under /dev/, which Dill cannot give.", device.PathOnHost)
			continue
		}
		spec := device.PathOnHost + ":" + cmp.Or(device.PathInContainer, device.PathOnHost)
		if p := device.CgroupPermissions; p != "" && p != "rwm" {
			spec += ":" + p
		}
		devices = append(devices, spec)
	}
	gpus, named := gpuRequest(host.DeviceRequests)
	if devices = append(devices, named...); len(devices) > 0 {
		s["devices"] = devices
	}
	if nvidia {
		d.note("it uses NVIDIA GPUs, and Podman does not say which it asked for: add gpus to the recipe.")
	}
	if gpus != nil {
		s["gpus"] = []object{gpus}
	} else if len(host.DeviceRequests) > 0 && named == nil {
		d.block("it asks for devices other than NVIDIA GPUs, or in more than one request, which Dill cannot.")
	}
	if len(host.DeviceCgroupRules) > 0 {
		d.block("it has device rules, which Dill does not have.")
	}
	for _, option := range host.SecurityOpt {
		switch {
		case option == "no-new-privileges" || option == "no-new-privileges:true" || option == "no-new-privileges=true":
			s["security_opt"] = []string{"no-new-privileges"}
		// The engine adds this by itself to these containers.
		case (option == "label=disable" || option == "label:disable") && (host.Privileged || host.PidMode.IsHost() || host.IpcMode.IsHost()):
		default:
			// Only the option's name: a seccomp profile is long.
			name, _, _ := strings.Cut(option, "=")
			d.block("it has the security option %s, which Dill does not have.", name)
		}
	}
	switch {
	case host.PidMode.IsHost():
		s["pid"] = "host"
	case host.PidMode.IsContainer():
		d.block("it shares another container's processes, which Dill cannot.")
	}
	if host.IpcMode.IsHost() || host.IpcMode.IsContainer() {
		d.block("it shares memory with the host or another container (ipc), which Dill cannot.")
	}
	if host.UTSMode.IsHost() {
		d.block("it uses the host's hostname namespace (uts), which Dill cannot.")
	}
	if host.UsernsMode.IsHost() {
		d.note("it opts out of user namespaces, which is left out.")
	}
	// The nvidia runtime adds nothing to a container that asks for its GPUs.
	if !slices.Contains(runtimes, host.Runtime) && !(host.Runtime == "nvidia" && (gpus != nil || named != nil)) {
		d.block("it runs with the %s runtime, which Dill cannot choose.", host.Runtime)
	}
	if len(host.GroupAdd) > 0 {
		s["group_add"] = host.GroupAdd
	}
}

// gpuRequest is a container's one request for NVIDIA GPUs as Compose writes it
// under gpus, or, by their CDI names, under devices.
func gpuRequest(requests []container.DeviceRequest) (gpus object, named []string) {
	if len(requests) != 1 {
		return nil, nil
	}
	r := requests[0]
	if r.Driver == "cdi" && !slices.ContainsFunc(r.DeviceIDs, func(id string) bool { return !strings.HasPrefix(id, "nvidia.com/gpu=") }) {
		return nil, r.DeviceIDs
	}
	if r.Driver != "" && r.Driver != "nvidia" || len(r.Options) > 0 || len(r.Capabilities) != 1 || !slices.Contains(r.Capabilities[0], "gpu") {
		return nil, nil
	}
	out := object{"capabilities": r.Capabilities[0]}
	switch {
	case len(r.DeviceIDs) > 0:
		out["device_ids"] = r.DeviceIDs
	case r.Count == -1:
		out["count"] = "all"
	default:
		out["count"] = r.Count
	}
	return out, nil
}

func (d *describer) settings(s object, info container.InspectResponse) {
	cfg, host := info.Config, info.HostConfig
	switch name := host.RestartPolicy.Name; name {
	case "", container.RestartPolicyDisabled:
	default:
		s["restart"] = string(name)
		if name == container.RestartPolicyOnFailure && host.RestartPolicy.MaximumRetryCount > 0 {
			s["restart"] = string(name) + ":" + strconv.Itoa(host.RestartPolicy.MaximumRetryCount)
		}
	}
	own := !host.NetworkMode.IsHost() && !host.NetworkMode.IsContainer()
	if own && cfg.Hostname != "" && !strings.HasPrefix(info.ID, cfg.Hostname) {
		s["hostname"] = escape(cfg.Hostname)
	}
	if cfg.Domainname != "" {
		d.note("its domain name is left out.")
	}
	if len(host.ExtraHosts) > 0 {
		s["extra_hosts"] = escapeAll(host.ExtraHosts)
	}
	for key, values := range map[string][]string{"dns": host.DNS, "dns_search": host.DNSSearch, "dns_opt": host.DNSOptions} {
		if len(values) > 0 {
			s[key] = values
		}
	}
	if t := cfg.StopTimeout; t != nil && *t != 10 && *t >= 0 {
		s["stop_grace_period"] = strconv.Itoa(*t) + "s"
	}
	if cfg.Tty {
		s["tty"] = true
	}
	if cfg.OpenStdin {
		s["stdin_open"] = true
	}
	if host.Init != nil && *host.Init {
		s["init"] = true
	}
	if host.ReadonlyRootfs {
		s["read_only"] = true
	}
	if len(links(info)) > 0 {
		d.note("its links are left out; services reach each other by name.")
	}
	d.logging(s, host.LogConfig)
}

func (d *describer) logging(s object, log container.LogConfig) {
	options := map[string]string{}
	for key, value := range log.Config {
		switch key {
		case "max-size", "max-file", "compress":
			options[key] = escape(value)
		default:
			d.note("the log option %s is left out.", key)
		}
	}
	// What an engine does by itself is not written.
	ordinary := log.Type == "" || log.Type == "json-file" || d.in.Podman && (log.Type == "journald" || log.Type == "k8s-file")
	switch {
	case ordinary && len(options) == 0:
	case log.Type == "json-file" || log.Type == "local":
		logging := object{"driver": log.Type}
		if len(options) > 0 {
			logging["options"] = options
		}
		s["logging"] = logging
	case log.Type == "journald" || log.Type == "none":
		s["logging"] = object{"driver": log.Type}
	default:
		d.note("its %s log settings are left out.", log.Type)
	}
}

// dependsOn reads Compose's label: service:condition:restart, comma separated.
func dependsOn(label string) (out [][]string) {
	for _, entry := range strings.Split(label, ",") {
		if entry != "" {
			out = append(out, strings.Split(entry, ":"))
		}
	}
	return out
}

func (d *describer) dependencies(s object, label string) {
	out := object{}
	for _, parts := range dependsOn(label) {
		name, condition := parts[0], "service_started"
		if len(parts) > 1 && parts[1] != "" {
			condition = parts[1]
		}
		if !d.serviceExists[name] {
			d.note("it depended on %s, which has no container, so that is left out.", name)
			continue
		}
		if !d.chosen[name] {
			continue // said in what is shared
		}
		options := object{"condition": condition}
		if len(parts) > 2 && parts[2] == "true" {
			options["restart"] = true
		}
		out[name] = options
	}
	if len(out) > 0 {
		s["depends_on"] = out
	}
}
