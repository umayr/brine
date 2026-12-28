package host

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
)

// CheckStatus is what a [Check] found.
type CheckStatus string

const (
	CheckPass CheckStatus = "pass"
	// CheckFail is shown to stop the deployment. [Host.Apply] declines with
	// [ReasonCheckFailed].
	CheckFail CheckStatus = "fail"
	// CheckUnknown is what Dill cannot tell from where it runs. It never
	// declines: that is the user's decision.
	CheckUnknown CheckStatus = "unknown"
	// CheckDeferred is left to a later step. It never declines itself, but that
	// step can: see [CheckStorage].
	CheckDeferred CheckStatus = "deferred"
)

// The check IDs of a [Plan].
const (
	// CheckPort is whether a host port a service publishes is free.
	CheckPort = "port.available"
	// CheckBindSource is whether the source of a bind mount is there, and of the
	// kind the project has at that place.
	CheckBindSource = "bind.source"
	// CheckData is whether a running Compose container writes the data of a
	// service. It never passes: it is made only when one does.
	CheckData = "data.in-use"
	// CheckSnapshot is whether a save can run. It reports only a failure.
	CheckSnapshot = "snapshot.ready"
	// CheckParentInterface is whether the parent of a macvlan or ipvlan network
	// to be created is on the host. It reports only [CheckUnknown]: a Dill that
	// can see the host's interfaces refuses a missing one instead.
	CheckParentInterface = "network.parent"
	// CheckStorage is whether a mount holds the storage marker the recipe expects
	// there. Only a container can tell, so a Plan reports it as deferred, and
	// Apply looks after the pulls and before it changes anything.
	CheckStorage = "storage.marker"
	// CheckBoot is made when services have restart policy unless-stopped on a
	// Podman that does not start those after a reboot. It is only
	// [CheckUnknown]: whether anything starts them there depends on the host.
	CheckBoot = "restart.boot"
)

// CheckExternalNetwork is the ID of the check in [Error.Checks] that names a
// missing external network in its Resource.
const CheckExternalNetwork = "network.external"

// CheckHostDefaults says why a default of [Request.Defaults] was not used.
const CheckHostDefaults = "host.defaults"

// CheckDiskFree looks at the free space of the engine's data disk: see
// [Request.MinFreeDisk].
const CheckDiskFree = "disk.free"

// The IDs of the checks in [Error.Checks] of a recipe that needs what the engine
// lacks.
const (
	CheckDevices         = orchestrator.LimitDevices
	CheckNetworkMode     = orchestrator.LimitNetworkMode
	CheckLogDriver       = orchestrator.LimitLogDriver
	CheckLogRotation     = orchestrator.LimitLogRotation
	CheckUnpublishedPort = orchestrator.LimitUnpublishedPort
	CheckMultiNetwork    = orchestrator.LimitMultiNetwork
	// CheckNetworkAddressing is macvlan, ipvlan or a MAC address the engine
	// cannot do.
	CheckNetworkAddressing = orchestrator.LimitNetworkAddressing
)

// Check is one thing looked at before a deployment.
type Check struct {
	ID       string
	Status   CheckStatus
	Resource Resource
	// Detail is text for people. Known variable and environment values are
	// removed from it.
	Detail string
	// Remedy says what would change the status, when Dill knows.
	Remedy string `json:",omitempty"`
}

// PlanImage is one image the recipe uses, as it is on the engine now.
type PlanImage struct {
	Reference string
	// Platform is empty for the engine's own.
	Platform string
	// Pull is the policy in effect, after [Request.Pull].
	Pull PullPolicy
	// ID is the local image, empty when it is not there.
	ID string
	// Services and Jobs are those that run it, and Snapshots the services whose
	// snapshot block runs its container from it.
	Services  []string
	Jobs      []string
	Snapshots []string `json:",omitempty"`
}

// The mounts of the engine's kernel that tell what this process can see.
const procNet = "/proc/net"

// listener is a socket of this network namespace that holds a port.
type listener struct {
	ip       net.IP
	port     int
	protocol string
}

// visibility is what of the engine's host ports this process can see besides the
// containers' own. listeners is meaningful only when seen.
type visibility struct {
	seen      bool
	listeners []listener
}

// look reads the listeners of this namespace, when it is the engine's. Nothing
// is bound to find out.
func look(ctx context.Context, engine orchestrator.Engine) visibility {
	if !orchestrator.SharesHostNetwork(ctx, engine) {
		return visibility{}
	}
	listeners, err := readListeners(procNet)
	if err != nil {
		return visibility{}
	}
	return visibility{seen: true, listeners: listeners}
}

// readListeners reads the listening TCP sockets and the unconnected UDP sockets
// of the tables in dir.
func readListeners(dir string) ([]listener, error) {
	var out []listener
	for _, table := range []struct{ name, protocol, state string }{
		{"tcp", "tcp", "0A"}, {"tcp6", "tcp", "0A"}, {"udp", "udp", "07"}, {"udp6", "udp", "07"},
	} {
		data, err := os.ReadFile(filepath.Join(dir, table.name))
		// A kernel without IPv6 has no such table.
		if errors.Is(err, fs.ErrNotExist) && strings.HasSuffix(table.name, "6") {
			continue
		}
		if err != nil {
			return nil, err
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 4 || fields[3] != table.state {
				continue
			}
			address, port, ok := strings.Cut(fields[1], ":")
			n, err := strconv.ParseUint(port, 16, 16)
			if !ok || err != nil || len(address) != 8 && len(address) != 32 {
				return nil, errors.New("unreadable socket table")
			}
			// The kernel prints each 32-bit word of the address as a number.
			ip := make(net.IP, len(address)/2)
			for i := 0; i < len(ip); i += 4 {
				word, err := strconv.ParseUint(address[2*i:2*i+8], 16, 32)
				if err != nil {
					return nil, errors.New("unreadable socket table")
				}
				binary.NativeEndian.PutUint32(ip[i:], uint32(word))
			}
			out = append(out, listener{ip: ip, port: int(n), protocol: table.protocol})
		}
	}
	return out, nil
}

// wanted is a host port a service is about to publish.
type wanted struct {
	service string
	ip      string // "" is every address
	port    int
	proto   string
}

func (w wanted) String() string {
	return net.JoinHostPort(cmp.Or(w.ip, "0.0.0.0"), strconv.Itoa(w.port)) + "/" + w.proto
}

// overlaps reports whether two published addresses can hold the same port. ""
// is every address of both families.
func overlaps(a, b string) bool {
	if a == "" || b == "" {
		return true
	}
	x, y := net.ParseIP(a), net.ParseIP(b)
	if x == nil || y == nil {
		return a == b
	}
	if (x.To4() == nil) != (y.To4() == nil) {
		return false
	}
	return x.IsUnspecified() || y.IsUnspecified() || x.Equal(y)
}

// heldBy says whether a listener keeps w from being bound: certainly, or maybe,
// as an IPv6 wildcard socket that may or may not take IPv4 too.
func heldBy(w wanted, l listener) (certain, maybe bool) {
	v4 := l.ip.To4() != nil
	if w.ip == "" {
		return v4, !v4
	}
	ip := net.ParseIP(w.ip)
	switch {
	case ip.To4() != nil && v4:
		return ip.IsUnspecified() || l.ip.IsUnspecified() || ip.Equal(l.ip), false
	case ip.To4() != nil:
		return false, l.ip.IsUnspecified()
	case v4:
		return false, false
	}
	return ip.IsUnspecified() || l.ip.IsUnspecified() || ip.Equal(l.ip), false
}

// replacedContainers are what this Up stops holding ports.
type replacedContainers struct {
	names map[string]bool // recreated or removed
	// hostNetwork are those among them in the host's namespace, whose sockets
	// cannot be told from others.
	hostNetwork map[string]bool
}

// portCheck is one wanted port. own is the service's container; others are the
// services that want an overlapping one.
func portCheck(w wanted, own string, replaced replacedContainers, published []orchestrator.PublishedPort, sight visibility, others []string) Check {
	check := Check{ID: CheckPort, Resource: Resource{Kind: Port, Name: w.String(), Service: w.service}}
	answer := func(status CheckStatus, text, remedy string) Check {
		check.Status, check.Detail, check.Remedy = status, text, remedy
		return check
	}
	released := func(name string) bool { return name == own || replaced.names[name] }
	var mine []orchestrator.PublishedPort
	for _, p := range published {
		if p.Port != w.port || p.Protocol != w.proto || !overlaps(w.ip, p.HostIP) {
			continue
		}
		if !released(p.Container) {
			return answer(CheckFail, "container "+p.Container+" publishes it", "stop that container or publish another port")
		}
		mine = append(mine, p)
	}
	// An engine holds a published port as ordinary sockets of the host: those of
	// a container this Up releases go with it.
	ours := func(ip net.IP) bool {
		return slices.ContainsFunc(mine, func(p orchestrator.PublishedPort) bool {
			held := net.ParseIP(p.HostIP)
			return held == nil || held.IsUnspecified() || held.Equal(ip)
		})
	}
	var certain, maybe bool
	for _, l := range sight.listeners {
		if l.port != w.port || l.protocol != w.proto || ours(l.ip) {
			continue
		}
		c, m := heldBy(w, l)
		certain, maybe = certain || c, maybe || m
	}
	hostNetwork := replaced.hostNetwork[own]
	for name := range replaced.hostNetwork {
		hostNetwork = hostNetwork || released(name)
	}
	switch {
	case (certain || maybe) && hostNetwork:
		return answer(CheckUnknown, "a socket on this host holds it, which may belong to a container this Up replaces", "")
	// A client's UDP socket looks like a server's.
	case (certain || maybe) && w.proto == "udp":
		return answer(CheckUnknown, "a UDP socket on this host uses it", "")
	case certain:
		return answer(CheckFail, "a process on this host listens on it", "stop that process or publish another port")
	case maybe:
		return answer(CheckUnknown, "a socket on this host listens on it over IPv6", "")
	case len(others) > 0:
		return answer(CheckUnknown, "also published by service "+strings.Join(others, ", ")+"; both cannot hold it at once", "")
	case len(mine) > 0:
		return answer(CheckPass, "held by container "+mine[0].Container+", which this Up replaces", "")
	case !sight.seen || w.proto != "tcp" && w.proto != "udp":
		return answer(CheckUnknown, "no container publishes it; Dill cannot see other processes of the engine's host", "")
	}
	return answer(CheckPass, "nothing holds it", "")
}

// starting reports a container this Up would start, new or not.
func startsContainer(v Verb) bool {
	return v == VerbCreate || v == VerbRecreate || v == VerbStart || v == VerbRestart
}

func portChecks(cfg *config.DillConfig, stack string, changes []Change, found observed) []Check {
	replaced := replacedContainers{names: map[string]bool{}, hostNetwork: map[string]bool{}}
	for _, c := range changes {
		if c.Resource.Kind == Container && (c.Verb == VerbRecreate || c.Verb == VerbRemove) {
			replaced.names[c.Resource.Name] = true
		}
	}
	live := map[string]*orchestrator.LiveConfig{}
	for _, l := range found.live {
		live[l.Name] = l.Live
	}
	for _, t := range found.taken {
		replaced.names[t.Name] = true
		if found.takenHost[t.Name] {
			live[t.Name] = &orchestrator.LiveConfig{NetworkMode: "host"}
		}
	}
	var ports []wanted
	for _, c := range changes {
		service := cfg.Services[c.Resource.Service]
		if c.Resource.Kind != Container || !startsContainer(c.Verb) || service == nil {
			continue
		}
		declared, err := config.NormalizePorts(service.Ports)
		if err != nil {
			continue // validated before
		}
		for _, p := range declared {
			if n, err := strconv.Atoi(p.Published); err == nil && n > 0 {
				ports = append(ports, wanted{service: c.Resource.Service, ip: p.HostIP, port: n, proto: p.Protocol})
			}
		}
	}
	var out []Check
	for _, w := range ports {
		var others []string
		for _, o := range ports {
			if o.service != w.service && o.port == w.port && o.proto == w.proto && overlaps(w.ip, o.ip) {
				others = append(others, o.service)
			}
		}
		slices.Sort(others)
		own := cfg.Services[w.service].EffectiveContainerName(stack, w.service)
		mine := replacedContainers{names: replaced.names, hostNetwork: map[string]bool{}}
		for name, l := range live {
			if (name == own || replaced.names[name]) && l != nil && l.NetworkMode == "host" {
				mine.hostNetwork[name] = true
			}
		}
		out = append(out, portCheck(w, own, mine, found.published, found.sight, slices.Compact(others)))
	}
	return out
}

// bindPaths is where the engine is known to see this host's files: the project's
// own folder that relative sources resolve against.
type bindPaths struct {
	root, bindRoot string // links resolved; bindRoot may be empty
	ship           *shipPlan
}

// within is path relative to base, when it is inside it.
func within(base, path string) (string, bool) {
	rel, err := filepath.Rel(base, path)
	return rel, base != "" && err == nil && filepath.IsLocal(rel)
}

// missingAsShown reports that path, inside base, is missing where no link leads
// it elsewhere.
func missingAsShown(base, rel string) bool {
	path := base
	for part := range strings.SplitSeq(rel, string(filepath.Separator)) {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return true
		}
		if err != nil || info.Mode()&fs.ModeSymlink != 0 {
			return false
		}
	}
	return false
}

// shipped reports a source ShipBinds makes or fills, and whether that is an
// empty folder which is not there yet.
func (p bindPaths) shipped(source string) (shipped, empty bool) {
	if p.ship == nil {
		return false, false
	}
	makes := func(rel string) bool {
		abs := filepath.Join(p.bindRoot, filepath.FromSlash(rel))
		return abs == source || strings.HasPrefix(abs, source+string(filepath.Separator))
	}
	if slices.ContainsFunc(p.ship.files, func(f shipFile) bool { return makes(f.rel) }) {
		return true, false
	}
	if !slices.ContainsFunc(p.ship.folders, func(f shipFolder) bool { return makes(f.rel) }) {
		return false, false
	}
	_, err := os.Lstat(source)
	return true, errors.Is(err, fs.ErrNotExist)
}

// check looks at one bind source. The engine sees the folder relative sources
// resolve against at the same path, which the host asks of its callers; of any
// other path nothing is known.
func (p bindPaths) check(source string) (CheckStatus, string, string) {
	source = filepath.Clean(source)
	switch shipped, empty := p.shipped(source); {
	case empty:
		return CheckUnknown, "neither the project nor the engine's host has it; Dill makes an empty folder there",
			"check the path if it should not be a new, empty folder"
	case shipped:
		return CheckPass, "Dill puts it there before it starts containers", ""
	}
	base := cmp.Or(p.bindRoot, p.root)
	rel, shown := within(base, source)
	info, err := os.Stat(source)
	switch {
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		if shown && missingAsShown(base, rel) {
			return CheckFail, "it does not exist", "create it on the engine's host"
		}
		return CheckUnknown, "it is not here; Dill cannot tell whether the engine's host has it", ""
	case err != nil:
		return CheckUnknown, "it cannot be read here", ""
	case !shown:
		return CheckUnknown, "it is here; Dill cannot tell what the engine's host has at that path", ""
	}
	// Under BindRoot the project says what belongs there.
	if p.bindRoot != "" && rel != "." {
		if project, err := os.Stat(filepath.Join(p.root, rel)); err == nil && project.IsDir() != info.IsDir() {
			kind := func(dir bool) string {
				if dir {
					return "a folder"
				}
				return "a file"
			}
			return CheckFail, "it is " + kind(info.IsDir()) + " and the project has " + kind(project.IsDir()) + " there",
				"move it aside on the engine's host"
		}
	}
	return CheckPass, "it exists", ""
}

// runUsers is who each service and job of a plan runs as: the recipe's user, or
// else the image's where the image is on the engine.
type runUsers struct{ services, jobs map[string]string }

// cannotWrite reports a user that is known not to be able to write a folder of
// mode 0755 that owner, or root, has. A name is only compared with "root".
func cannotWrite(user string, owner *config.FolderOwner) bool {
	name, _, _ := strings.Cut(user, ":")
	if name == "" || name == "root" {
		return false
	}
	uid, err := strconv.Atoi(name)
	switch {
	case err == nil && uid == 0:
		return false
	case owner == nil:
		return true
	}
	return err == nil && uid != owner.UID
}

// owner is who the folder Dill makes at source is given to, or nil for root.
func (p bindPaths) owner(source string) *config.FolderOwner {
	if p.ship == nil {
		return nil
	}
	for _, f := range p.ship.folders {
		if filepath.Join(p.bindRoot, filepath.FromSlash(f.rel)) == source {
			return f.owner
		}
	}
	return nil
}

// bindChecks looks at the binds of the containers this Up starts and of the hook
// jobs it runs, and names the storage markers Apply will look for. unsaved are the
// services whose snapshot is skipped.
func bindChecks(cfg *config.DillConfig, stack string, unsaved []string, changes []Change, hooks []plan.HookStep, paths bindPaths, users runUsers) []Check {
	var out []Check
	// expected adds the storage markers that Apply will look for.
	expected := func(service, prefix string, workload *config.Service) {
		mounts, err := workload.NormalizedVolumes()
		if err != nil {
			return
		}
		for _, m := range mounts {
			if m.Expect != nil {
				out = append(out, Check{ID: CheckStorage, Status: CheckDeferred, Resource: storageResource(m.Type, cmp.Or(m.EngineName(stack), m.Source), service),
					Detail: prefix + "its " + m.Expect.File + " is checked when deploying, before anything is changed"})
			}
		}
	}
	add := func(service, job string, workload *config.Service) {
		user := users.services[service]
		if job != "" {
			user = users.jobs[job]
		}
		out = append(out, sourceChecks(service, job, workload, user, paths)...)
	}
	for _, c := range changes {
		if service := cfg.Services[c.Resource.Service]; c.Resource.Kind == Container && startsContainer(c.Verb) && service != nil {
			add(c.Resource.Service, "", service)
			if c.Verb == VerbCreate || c.Verb == VerbRecreate {
				expected(c.Resource.Service, "", service)
				if s := service.Snapshot; s != nil && !slices.Contains(unsaved, c.Resource.Service) {
					expected(c.Resource.Service, "snapshot: ", s.Workload())
				}
			}
		}
	}
	seen := map[string]bool{}
	var run func(string)
	run = func(name string) {
		job := cfg.Jobs[name]
		if job == nil || job.Manual() || seen[name] {
			return
		}
		seen[name] = true
		for _, dep := range job.AfterJobs {
			run(dep)
		}
		add("", name, job.Workload())
		expected("", "job "+name+": ", job.Workload())
	}
	for _, hook := range hooks {
		if !hook.Manual {
			run(hook.Job)
		}
	}
	return out
}

// sourceChecks looks at the bind sources of a service, or of a job, which runs
// as user; empty is root or not known.
func sourceChecks(service, job string, workload *config.Service, user string, paths bindPaths) []Check {
	mounts, err := workload.NormalizedVolumes()
	if err != nil {
		return nil // validated before
	}
	var out []Check
	for _, m := range mounts {
		if m.Type != "bind" {
			continue
		}
		status, text, remedy := paths.check(m.Source)
		if _, empty := paths.shipped(filepath.Clean(m.Source)); empty {
			owner := paths.owner(filepath.Clean(m.Source))
			of := "root"
			if owner != nil {
				of = fmt.Sprintf("%d:%d", owner.UID, owner.GID)
			}
			text = "neither the project nor the engine's host has it; Dill makes an empty folder there, owned by " + of
			if !m.ReadOnly && cannotWrite(user, owner) {
				text = fmt.Sprintf("Dill makes this folder owned by %s, and the container runs as %q, which cannot write it", of, user)
				remedy = "name the folder's owner on the mount (owner { uid = …; gid = … }), or make the folder on the engine's host first"
			}
		}
		if job != "" {
			text = "job " + job + ": " + text
		}
		out = append(out, Check{ID: CheckBindSource, Status: status,
			Resource: Resource{Kind: Bind, Name: m.Source, Service: service}, Detail: text, Remedy: remedy})
	}
	return out
}

// systemFolders hold what containers of one host ordinarily share, such as the
// time zone or the engine's socket, and no app's own data.
var systemFolders = []string{"/dev", "/etc", "/proc", "/run", "/sys", "/usr", "/var/run"}

// dataChecks fails a service that Up starts while a running Compose container of
// the same service, or one a systemd unit runs for it, writes to a volume or
// folder it would write to too: two
// copies of a database on one set of files destroy it. A volume written by
// another service may be the same one renamed, or shared on purpose, which a
// recipe cannot say: that is left to the user.
func dataChecks(cfg *config.DillConfig, stack string, changes []Change, composed []orchestrator.ComposeMount) []Check {
	// An engine in a virtual machine reports the machine's own folders under /host_mnt.
	clean := func(path string) string { return filepath.Clean(strings.TrimPrefix(path, "/host_mnt")) }
	var out []Check
	for _, c := range changes {
		service := cfg.Services[c.Resource.Service]
		if c.Resource.Kind != Container || !startsContainer(c.Verb) || service == nil {
			continue
		}
		workload := *service
		if workload.DeclaredVolumes == nil {
			workload.DeclaredVolumes = cfg.Volumes
		}
		mounts, err := workload.NormalizedVolumes()
		if err != nil {
			continue // validated before
		}
		for _, m := range mounts {
			if m.ReadOnly {
				continue
			}
			for _, other := range composed {
				if other.ReadOnly || other.Type != m.Type {
					continue
				}
				// A Quadlet container brought in keeps its name, whatever its unit.
				same := other.Service == c.Resource.Service || other.Unit != "" && other.Container == service.ContainerName
				var resource Resource
				switch m.Type {
				case "volume":
					if name := m.EngineName(stack); name != "" && other.Name == name {
						resource = Resource{Kind: Volume, Name: name, Service: c.Resource.Service}
					}
				case "bind":
					source := clean(m.Source)
					system := slices.ContainsFunc(systemFolders, func(dir string) bool {
						_, inside := within(dir, source)
						return inside
					})
					// Different apps ordinarily share a folder, such as their media.
					if same && !system && clean(other.Source) == source {
						resource = Resource{Kind: Bind, Name: m.Source, Service: c.Resource.Service}
					}
				}
				if resource.Name != "" {
					status, which, remedy := CheckFail, ", the same service,", "stop that container, keeping its volumes"
					if !same {
						status, which, remedy = CheckUnknown, ", service "+other.Service+",", remedy+", unless both are meant to share it"
					}
					owner := "of Compose project " + other.Project + which
					if other.Unit != "" {
						owner = "of systemd unit " + other.Unit
						remedy = strings.Replace(remedy, "stop that container", "stop that unit and move its file away", 1)
					}
					out = append(out, Check{ID: CheckData, Status: status, Resource: resource,
						Detail: "container " + other.Container + " " + owner + " is running and writes to it; two copies can destroy the data",
						Remedy: remedy})
				}
			}
		}
	}
	return out
}

// jobChecks are those of a job run: the bind sources of the jobs it runs. None
// is a [CheckFail], which would decline: a job run is not declined by a check.
func (ev *evaluated) jobChecks(steps []core.JobStep) []Check {
	paths := bindPaths{root: ev.root, bindRoot: ev.bindRoot}
	var out []Check
	for _, step := range steps {
		if job := ev.cfg.Jobs[step.Name]; job != nil && !step.Manual {
			out = append(out, sourceChecks("", step.Name, job.Workload(), job.User, paths)...)
		}
	}
	for i := range out {
		if out[i].Status == CheckFail {
			out[i].Status = CheckUnknown
		}
	}
	return ev.presented(append(out, defaultChecks(ev.given)...))
}

// checks are those of an Up, in a fixed order.
func (ev *evaluated) checks(changes []Change, hooks []plan.HookStep, found observed) []Check {
	paths := bindPaths{root: ev.root, bindRoot: ev.bindRoot, ship: ev.ship}
	out := append(bindChecks(ev.cfg, ev.stack, ev.request.SkipSnapshots, changes, hooks, paths, found.users), portChecks(ev.cfg, ev.stack, changes, found)...)
	out = append(out, parentChecks(ev.cfg, ev.stack, changes, found.sight.seen)...)
	out = append(out, bootChecks(ev.cfg, ev.stack, found.staysDown)...)
	out = append(out, defaultChecks(ev.given)...)
	if found.disk != nil && slices.ContainsFunc(changes, func(c Change) bool { return c.Verb == VerbCreate || c.Verb == VerbRecreate || c.Verb == VerbPull }) {
		out = append(out, *found.disk)
	}
	return ev.presented(append(out, dataChecks(ev.cfg, ev.stack, changes, found.composed)...))
}

func parentChecks(cfg *config.DillConfig, stack string, changes []Change, seen bool) []Check {
	if seen {
		return nil
	}
	var out []Check
	for _, d := range cfg.Networks {
		if d.Parent == "" {
			continue
		}
		name := cmp.Or(d.EngineName, config.ManagedNetworkName(stack, d.Name))
		if slices.ContainsFunc(changes, func(c Change) bool {
			return c.Resource.Kind == Network && c.Resource.Name == name && c.Verb == VerbCreate
		}) {
			out = append(out, Check{ID: CheckParentInterface, Status: CheckUnknown, Resource: Resource{Kind: Network, Name: name},
				Detail: "whether the host has interface " + d.Parent + " cannot be seen from here; if it does not, the engine refuses the network before any container is changed",
				Remedy: "check the interface name on the host"})
		}
	}
	return out
}

// bootChecks warns of the services that the engine leaves down after a reboot.
func bootChecks(cfg *config.DillConfig, stack string, staysDown bool) []Check {
	var names []string
	for name, s := range cfg.Services {
		if staysDown && s.Restart == "unless-stopped" {
			names = append(names, s.EffectiveContainerName(stack, name))
		}
	}
	if names == nil {
		return nil
	}
	slices.Sort(names)
	return []Check{{ID: CheckBoot, Status: CheckUnknown, Resource: Resource{Kind: Container, Name: strings.Join(names, ", ")},
		Detail: `after a reboot this Podman starts only containers with restart = "always", so what has "unless-stopped" stays down`,
		Remedy: `use restart = "always" on this host, or a newer Podman`}}
}

// presented are checks without the recipe's values, sorted.
func (ev *evaluated) presented(out []Check) []Check {
	for i := range out {
		c := &out[i]
		c.Detail, c.Remedy = detail(c.Detail, ev.values), detail(c.Remedy, ev.values)
		// A path can be made of a variable.
		if c.Resource.Kind == Bind {
			c.Resource.Name = remove(c.Resource.Name, ev.values)
		}
	}
	slices.SortStableFunc(out, func(a, b Check) int {
		return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Resource.Service, b.Resource.Service),
			cmp.Compare(a.Resource.Name, b.Resource.Name), cmp.Compare(a.Detail, b.Detail))
	})
	if out = slices.Compact(out); out == nil {
		return []Check{}
	}
	return out
}

func storageResource(mount, name, service string) Resource {
	kind := Volume
	if mount == "bind" {
		kind = Bind
	}
	return Resource{Kind: kind, Name: name, Service: service}
}

// storageFailure is the refusal of an Apply that found a mount without the
// marker it expects, before it changed anything.
func (ev *evaluated) storageFailure(err *orchestrator.StorageError) *Error {
	checks := make([]Check, len(err.Failures))
	for i, f := range err.Failures {
		c := Check{ID: CheckStorage, Status: CheckFail, Resource: storageResource(f.Type, remove(f.Source, ev.values), ""), Remedy: detail(f.Remedy, ev.values)}
		text := "it " + f.Detail
		switch f.Kind {
		case orchestrator.StorageOfJob:
			text = "job " + f.Workload + ": " + text
		case orchestrator.StorageOfSnapshot:
			text, c.Resource.Service = "snapshot: "+text, f.Workload
		default:
			c.Resource.Service = f.Workload
		}
		c.Detail = detail(text, ev.values)
		checks[i] = c
	}
	return checkFailure(checks)
}

// checkFailure is the refusal of an Apply whose checks fail, or nil.
func checkFailure(checks []Check) *Error {
	var failed []Check
	var text []string
	for _, c := range checks {
		if c.Status != CheckFail {
			continue
		}
		failed = append(failed, c)
		text = append(text, checkText(c))
	}
	if failed == nil {
		return nil
	}
	return &Error{Reason: ReasonCheckFailed, Detail: cut(strings.Join(text, "; "), MaxDetailBytes), Checks: failed}
}

func checkText(c Check) string {
	text := c.ID + " " + string(c.Resource.Kind) + " " + c.Resource.Name
	if c.Resource.Service != "" {
		text += " (service " + c.Resource.Service + ")"
	}
	return cut(text+": "+c.Detail, MaxDetailBytes)
}

// images lists what the recipe runs.
func images(ctx context.Context, engine orchestrator.Engine, cfg *config.DillConfig, request Request) ([]PlanImage, error) {
	type key struct{ reference, platform, pull, pin string }
	found := map[key]*PlanImage{}
	use := func(k key) *PlanImage {
		if found[k] == nil {
			found[k] = &PlanImage{Reference: k.reference, Platform: k.platform, Pull: PullPolicy(k.pull)}
		}
		return found[k]
	}
	for name, s := range cfg.Services {
		image := use(key{s.Image, s.Platform, cmp.Or(pullPolicy(request), s.PullPolicy, string(PullMissing)), s.PinnedImage})
		image.Services = append(image.Services, name)
	}
	// As up does, Request.Pull leaves jobs as they are configured.
	for name, j := range cfg.Jobs {
		policy := cmp.Or(j.PullPolicy, string(PullMissing))
		if j.PinnedImage != "" {
			policy = string(PullNever)
		}
		image := use(key{j.Image, "", policy, j.PinnedImage})
		image.Jobs = append(image.Jobs, name)
	}
	for _, name := range cfg.SnapshotServices() {
		s := cfg.Services[name].Snapshot
		image := use(key{s.Image, "", cmp.Or(s.PullPolicy, string(PullMissing)), ""})
		image.Snapshots = append(image.Snapshots, name)
	}
	out := make([]PlanImage, 0, len(found))
	for k, image := range found {
		id, err := engine.LocalImageID(ctx, cmp.Or(k.pin, image.Reference), image.Platform)
		if err != nil {
			return nil, err
		}
		image.ID = id
		slices.Sort(image.Services)
		image.Services = slices.Compact(image.Services)
		slices.Sort(image.Jobs)
		slices.Sort(image.Snapshots)
		out = append(out, *image)
	}
	slices.SortFunc(out, func(a, b PlanImage) int {
		return cmp.Or(cmp.Compare(a.Reference, b.Reference), cmp.Compare(a.Platform, b.Platform), cmp.Compare(a.Pull, b.Pull), cmp.Compare(a.ID, b.ID))
	})
	return out, nil
}

// createdImages is the local image of every service this Up creates a container
// for, which the review digest holds: a tag that moves before Apply is a change.
func createdImages(ctx context.Context, engine orchestrator.Engine, cfg *config.DillConfig, p *plan.Plan) (map[string]string, error) {
	out := map[string]string{}
	for _, change := range p.Changes {
		if change.Kind != plan.KindCreate && change.Kind != plan.KindRecreate {
			continue
		}
		s := cfg.Services[change.Service]
		id, err := engine.LocalImageID(ctx, s.ImageRef(), s.Platform)
		if err != nil {
			return nil, err
		}
		out[change.Service] = id
	}
	return out, nil
}
