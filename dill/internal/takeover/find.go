// Package takeover finds the containers Dill did not make that hold a stack's
// services, says which cannot be taken over, and keeps the host's record of
// those that were. The stopping and putting back is the deployment's (dag).
package takeover

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Labels Compose puts on its containers.
const (
	projectLabel = "com.docker.compose.project"
	serviceLabel = "com.docker.compose.service"
)

// brineImage is the repository of Brine's and its agent's image.
const brineImage = "ghcr.io/umayr/brine"

// Container is one that gives way to a service of the stack if asked.
type Container struct {
	dag.Taken
	// HostNetwork says that it is in the host's network, so its ports cannot
	// be told from others.
	HostNetwork bool
	// Refused says why it cannot be taken over, or is empty.
	Refused string
	Image   string
	// Data are the volumes and folders it writes, each as "volume x at /y".
	Data []string
}

// Scope is what a deployment is about.
type Scope struct {
	Stack    string
	Config   *config.DillConfig
	Services []string // none is the whole stack
	NoDeps   bool
	// Own is the ID of the container this program runs in, if it does.
	Own string
	// Timeout is the time the deployment has, which stopping them must fit in.
	Timeout time.Duration
}

func (s Scope) selected() map[string]*config.Service {
	out := map[string]*config.Service{}
	var add func(string)
	add = func(name string) {
		svc := s.Config.Services[name]
		if svc == nil || out[name] != nil {
			return
		}
		out[name] = svc
		if !s.NoDeps {
			for _, dependency := range svc.DependsOn {
				add(dependency)
			}
		}
	}
	for _, name := range s.Services {
		add(name)
	}
	if len(s.Services) == 0 {
		return s.Config.Services
	}
	return out
}

// creates reports that the stack has no container of the service yet.
func (s Scope) creates(service string, all []orchestrator.HostContainer) bool {
	return !slices.ContainsFunc(all, func(c orchestrator.HostContainer) bool {
		return c.Labels["dill.stack"] == s.Stack && c.Labels["dill.service"] == service
	})
}

// Made are the containers a take-over creates, one for each service that has
// none of the stack's yet, what it depends on before it.
func (s Scope) Made(ctx context.Context, engine orchestrator.Engine) ([]dag.Made, error) {
	all, err := engine.ListHostContainers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	services := s.selected()
	seen := map[string]bool{}
	var out []dag.Made
	var add func(string)
	add = func(name string) {
		svc := services[name]
		if svc == nil || seen[name] {
			return
		}
		seen[name] = true
		for _, dependency := range append(slices.Clone(svc.DependsOn), svc.NetworkOwner) {
			add(dependency)
		}
		if s.creates(name, all) {
			out = append(out, dag.Made{Service: name, Name: svc.EffectiveContainerName(s.Stack, name)})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(services)) {
		add(name)
	}
	return out, nil
}

// store is what a mount keeps data in: a volume, a folder of the host, or both
// where Dill can tell a volume's folder.
type store struct {
	volume, folder string
	// system is a folder of the system, which containers share as a rule.
	system bool
	// nests says that a folder around this one writes it too: a bind's, or that
	// of a volume which is a folder of the host.
	nests bool
}

// same reports one volume or one folder.
func (a store) same(b store) bool {
	return a.volume != "" && a.volume == b.volume || a.folder != "" && a.folder == b.folder && !a.system
}

// inside reports that what is written through had is all part of want.
func inside(had, want store) bool {
	return had.same(want) || had.folder != "" && want.folder != "" && !had.system && !want.system && within(want.folder, had.folder)
}

// touches reports that writing through had writes some of want.
func touches(had, want store) bool {
	return inside(had, want) || want.nests && had.folder != "" && !had.system && within(had.folder, want.folder)
}

// want is a mount the recipe's service writes through.
type want struct {
	store
	mount config.VolumeMount
}

// view is the host's containers and what the recipe's services would write.
type view struct {
	Scope
	all       []orchestrator.HostContainer
	published []orchestrator.PublishedPort
	services  map[string]*config.Service
	wants     map[string][]want
	stores    map[string]store // of volumes, by engine name
	// unread are the volumes whose read failed: where they keep their data is
	// not known.
	unread map[string]bool
}

// Reading a volume asks its driver, which can be down or slow. One that is not
// read, or not in time, is known by its name only, and said to be: it is no
// reason to plan nothing on the host.
const (
	volumeRead  = 5 * time.Second
	volumeReads = 20 * time.Second // all of them
)

// look reads what the host has. It is nil where every container is Dill's, and
// with holding also where no service is to be created, so that none can be held.
func (s Scope) look(ctx context.Context, engine orchestrator.Engine, holding bool) (*view, error) {
	all, err := engine.ListHostContainers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	if !slices.ContainsFunc(all, func(c orchestrator.HostContainer) bool { return !ofDill(c) }) {
		return nil, nil
	}
	v := &view{Scope: s, all: all, services: s.selected(), wants: map[string][]want{}, stores: map[string]store{},
		unread: map[string]bool{}}
	if holding && len(v.created()) == 0 {
		return nil, nil
	}
	reads, cancel := context.WithTimeout(ctx, volumeReads)
	defer cancel()
	if v.published, err = engine.ListPublishedPorts(ctx); err != nil {
		return nil, fmt.Errorf("list published ports: %w", err)
	}
	for name, svc := range v.services {
		mounts, err := svc.NormalizedVolumes()
		if err != nil {
			return nil, fmt.Errorf("service %q: %w", name, err)
		}
		for _, m := range mounts {
			if !writes(m) {
				continue
			}
			item := want{mount: m, store: folderStore(m.Source)}
			if m.Type == "volume" {
				var declared map[string]string
				if m.Declaration != nil {
					declared = m.Declaration.DriverOptions
				}
				v.inspect(reads, engine, m.EngineName(s.Stack), declared)
				item.store = v.stores[m.EngineName(s.Stack)]
			}
			v.wants[name] = append(v.wants[name], item)
		}
	}
	for _, c := range all {
		for _, m := range c.Mounts {
			if m.Type == "volume" && writes(m) && !ofDill(c) {
				v.inspect(reads, engine, m.Source, nil)
			}
		}
	}
	// A deployment that was canceled meanwhile ends here.
	return v, ctx.Err()
}

// inspect notes where a volume keeps its data. One that is a folder of the host
// by its driver's options counts as that folder. declared are the options of one
// that is not there yet.
func (v *view) inspect(ctx context.Context, engine orchestrator.Engine, name string, declared map[string]string) {
	if _, seen := v.stores[name]; seen || name == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, volumeRead)
	defer cancel()
	info, err := engine.InspectVolume(ctx, name)
	options, mountpoint := declared, ""
	if err == nil && info != nil {
		options, mountpoint = info.Options, info.Mountpoint
	}
	if err != nil {
		v.unread[name] = true
	}
	out := store{volume: name}
	if device := options["device"]; path.IsAbs(device) && strings.Contains(options["o"], "bind") {
		out = folderStore(device)
		out.volume = name
	} else if mountpoint != "" {
		out.folder = resolve(mountpoint)
	}
	v.stores[name] = out
}

func folderStore(folder string) store {
	real := resolve(folder)
	return store{folder: real, nests: true, system: orchestrator.SystemFolder(folder) || orchestrator.SystemFolder(real)}
}

// resolve follows the symlinks of a path, as far as Dill can see it.
func resolve(p string) string {
	p = path.Clean(p)
	rest := ""
	for dir := p; dir != "/" && dir != "."; dir = path.Dir(dir) {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			return path.Join(real, rest)
		}
		rest = path.Join(path.Base(dir), rest)
	}
	return p
}

// storeOf is where a container's mount keeps what it writes.
func (v *view) storeOf(m config.VolumeMount) store {
	if m.Type == "volume" {
		return v.stores[m.Source]
	}
	return folderStore(m.Source)
}

// written are what a container writes data in.
func (v *view) written(c orchestrator.HostContainer) []store {
	var out []store
	for _, m := range c.Mounts {
		if writes(m) && !(m.Type == "bind" && runtimeFolder(m.Source)) {
			out = append(out, v.storeOf(m))
		}
	}
	return out
}

// named reports that a container writes a volume of the service's.
func (v *view) named(written []store, service string) bool {
	return slices.ContainsFunc(v.wants[service], func(w want) bool {
		return w.volume != "" && slices.ContainsFunc(written, func(had store) bool { return inside(had, w.store) })
	})
}

// inPlace reports that a container writes a volume or folder of the service's
// where the service will, in the container: a folder of the system aside.
func (v *view) inPlace(c orchestrator.HostContainer, service string) bool {
	return slices.ContainsFunc(c.Mounts, func(had config.VolumeMount) bool {
		return writes(had) && slices.ContainsFunc(v.wants[service], func(w want) bool {
			return path.Clean(had.Target) == path.Clean(w.mount.Target) && v.storeOf(had).same(w.store)
		})
	})
}

// only reports that a container writes something, and nothing but the
// service's data.
func (v *view) only(written []store, service string) bool {
	return len(written) > 0 && !slices.ContainsFunc(written, func(had store) bool {
		return !slices.ContainsFunc(v.wants[service], func(w want) bool { return inside(had, w.store) })
	})
}

func ofDill(c orchestrator.HostContainer) bool {
	for label := range c.Labels {
		if strings.HasPrefix(label, config.SystemLabelPrefix) {
			return true
		}
	}
	return false
}

// starts reports that a container runs, or that the engine starts it at its
// next start, though someone stopped it.
func starts(c orchestrator.HostContainer) bool { return c.Running || c.Restart == "always" }

// created are the services that have no container of the stack yet. Only those
// can be held.
func (v *view) created() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(v.services)), func(name string) bool { return !v.creates(name, v.all) })
}

// held are the containers that hold a service, by ID.
func (v *view) held() map[string]string {
	out := map[string]string{}
	projects := map[string]bool{}
	for _, c := range v.all {
		if service := v.holds(c); service != "" {
			out[c.ID] = service
			projects[c.Labels[projectLabel]] = true
		}
	}
	delete(projects, "")
	// The rest of an app goes with it: a worker has neither a port nor data to
	// be told by, and two of them would do each job twice.
	created := v.created()
	for _, c := range v.all {
		service := c.Labels[serviceLabel]
		if out[c.ID] == "" && projects[c.Labels[projectLabel]] && slices.Contains(created, service) &&
			starts(c) && !ofDill(c) && !orchestrator.IsTakenName(c.Name) {
			out[c.ID] = service
		}
	}
	return out
}

// holds is the service a container holds by itself, or "".
func (v *view) holds(c orchestrator.HostContainer) string {
	if ofDill(c) || orchestrator.IsTakenName(c.Name) {
		return ""
	}
	created := v.created()
	for _, name := range created {
		if v.services[name].EffectiveContainerName(v.Stack, name) == c.Name {
			return name
		}
	}
	if !starts(c) {
		return ""
	}
	// The service Compose or the unit says it is goes first.
	label := c.Labels[serviceLabel]
	if unit := orchestrator.SystemdUnit(c.Labels); unit != "" {
		label = strings.TrimSuffix(unit, ".service")
	}
	if at := slices.Index(created, label); at > 0 {
		created = append([]string{label}, slices.Delete(created, at, at+1)...)
	}
	written := v.written(c)
	image := func(name string) bool { return SameImage(c.Image, v.services[name].Image) }
	// Services of one app may share an image and data on purpose, as an app and
	// its worker do. One that Compose calls something else is no copy of a
	// service its project has too, and else only if it has no data of its own.
	project := c.Labels[projectLabel]
	other := func(name string) bool { return project != "" && label != "" && label != name }
	copied := func(name string) bool {
		return image(name) && !(other(name) && slices.ContainsFunc(v.all, func(o orchestrator.HostContainer) bool {
			return o.Labels[projectLabel] == project && o.Labels[serviceLabel] == name && !ofDill(o)
		}))
	}
	for _, holds := range []func(string) bool{
		func(name string) bool {
			return (label == name || image(name)) && samePort(c, v.services[name], append(slices.Clone(v.published), c.Ports...))
		},
		func(name string) bool { return label == name && v.inPlace(c, name) },
		func(name string) bool { return copied(name) && !other(name) && v.named(written, name) },
		func(name string) bool { return copied(name) && v.only(written, name) },
	} {
		if at := slices.IndexFunc(created, holds); at >= 0 {
			return created[at]
		}
	}
	return ""
}

// Find lists the containers that hold services this deployment creates and are
// not Dill's, in the order they started:
//
//   - one with the container name of a service;
//   - one of a service's name or image that publishes the same port;
//   - one of a service's name, as Compose or a unit says it, that writes a volume
//     or folder of the service's at the same path;
//   - one of a service's image that writes a named volume of the service's, or
//     nothing but the service's data, unless Compose says it is another service
//     of an app that has this one too;
//   - one of a service's name in the Compose project of one of these.
//
// Those but the first run, or are started by the engine again. Apps share
// folders on purpose, as do two instances of one app: what else writes a
// service's data is [Writers]'.
func Find(ctx context.Context, engine orchestrator.Engine, s Scope) ([]Container, error) {
	v, err := s.look(ctx, engine, true)
	if err != nil || v == nil {
		return nil, err
	}
	held := v.held()
	var out []Container
	longest, total := -1, time.Duration(0)
	for _, c := range v.all {
		service := held[c.ID]
		if service == "" {
			continue
		}
		item := Container{Taken: dag.Taken{ID: c.ID, Name: c.Name, Service: service,
			New: v.services[service].EffectiveContainerName(s.Stack, service), Project: c.Labels[projectLabel],
			Running: c.Running, Restart: c.Restart, Retries: c.RestartRetries, Stop: c.StopTimeout},
			HostNetwork: c.NetworkMode == "host", Image: c.Image}
		for _, m := range c.Mounts {
			if writes(m) {
				item.Data = append(item.Data, describe(m)+" at "+m.Target)
			}
		}
		slices.Sort(item.Data)
		item.Refused = v.refusal(c, service, held)
		total += max(c.StopTimeout, 0)
		out = append(out, item)
		if i := len(out) - 1; longest < 0 || c.StopTimeout > out[longest].Stop {
			longest = i
		}
	}
	// They are stopped one after another, and that has to fit.
	if s.Timeout > 0 && total > s.Timeout && out[longest].Refused == "" {
		out[longest].Refused = fmt.Sprintf("stopping it may take %s, and all of them %s, which does not fit in the %s the deployment has: raise the timeout, or lower the stop time",
			out[longest].Stop, total, s.Timeout)
	}
	started := map[string]orchestrator.HostContainer{}
	for _, c := range v.all {
		started[c.ID] = c
	}
	slices.SortFunc(out, func(a, b Container) int {
		return cmp.Or(started[a.ID].StartedAt.Compare(started[b.ID].StartedAt), strings.Compare(a.Name, b.Name))
	})
	return out, nil
}

// Beside says why a deployment does not start its service beside a held
// container that is not taken over, or is empty for one that does not start.
func (c Container) Beside() string {
	switch {
	case !c.Running && c.Restart != "always":
		return ""
	case c.Refused != "":
		return c.Refused
	case !c.Running:
		return "it is stopped with restart policy always, so the engine starts it again: take it over, remove it or change its restart policy"
	}
	return "it runs and holds service " + c.Service + ", so both would run: take it over, or stop it"
}

// Writer is a container Dill did not make that writes data a service would
// write too. It is said, and refuses nothing.
type Writer struct {
	ID, Name, Project, Unit string
	// Service is the one Compose or the unit says it is.
	Service string
	// For is the recipe's service, and Volume or Folder what both write.
	For, Volume, Folder string
	Running             bool
	// Unread is a volume whose read failed, so that whether a container writes
	// the data is not known. Without a Name it is the service's own, and no
	// container is named. With one it is that container's, and Folder is what
	// the service writes, which it may be.
	Unread string
}

// Writers lists those that run, or that the engine starts again: any writer of
// a named volume of a service's, and of its folders one of the same image, or
// one that writes nothing but the service's data. Where the read of a volume
// failed, so that there may be another, that is listed too, with
// [Writer.Unread].
func Writers(ctx context.Context, engine orchestrator.Engine, s Scope) ([]Writer, error) {
	v, err := s.look(ctx, engine, false)
	if err != nil || v == nil {
		return nil, err
	}
	out := v.unreadWanted()
	said := map[[2]string]bool{} // services and unread volumes beside them
	for _, c := range v.all {
		if ofDill(c) || !starts(c) {
			continue
		}
		written := v.written(c)
		for _, service := range slices.Sorted(maps.Keys(v.services)) {
			shares := SameImage(c.Image, v.services[service].Image) || v.only(written, service)
			for _, w := range v.wants[service] {
				if !slices.ContainsFunc(written, func(had store) bool {
					return w.volume != "" && inside(had, w.store) || shares && touches(had, w.store)
				}) {
					continue
				}
				item := Writer{ID: c.ID, Name: c.Name, Project: c.Labels[projectLabel], Unit: orchestrator.SystemdUnit(c.Labels),
					Service: c.Labels[serviceLabel], For: service, Running: c.Running}
				if item.Unit != "" {
					item.Service = strings.TrimSuffix(item.Unit, ".service")
				}
				if w.mount.Type == "volume" {
					item.Volume = w.mount.EngineName(s.Stack)
				} else {
					item.Folder = w.mount.Source
				}
				out = append(out, item)
			}
			if item, ok := v.unreadBeside(c, service); ok && !said[[2]string{service, item.Unread}] {
				said[[2]string{service, item.Unread}] = true
				out = append(out, item)
			}
		}
	}
	return out, nil
}

// unreadWanted are the volumes of the services' own whose read failed: another
// container may write where they keep their data.
func (v *view) unreadWanted() (out []Writer) {
	for _, service := range slices.Sorted(maps.Keys(v.services)) {
		for _, w := range v.wants[service] {
			if v.unread[w.volume] {
				out = append(out, Writer{For: service, Volume: w.volume, Unread: w.volume})
			}
		}
	}
	return out
}

// unreadBeside is a volume a container writes whose read failed, and which may
// be a folder of the host that the service writes.
func (v *view) unreadBeside(c orchestrator.HostContainer, service string) (Writer, bool) {
	for _, m := range c.Mounts {
		if m.Type != "volume" || !writes(m) || !v.unread[m.Source] {
			continue
		}
		for _, w := range v.wants[service] {
			if !w.nests || w.system || w.volume == m.Source {
				continue
			}
			out := Writer{ID: c.ID, Name: c.Name, Project: c.Labels[projectLabel], Unit: orchestrator.SystemdUnit(c.Labels),
				For: service, Running: c.Running, Unread: m.Source}
			if w.volume != "" {
				out.Volume = w.volume
			} else {
				out.Folder = w.mount.Source
			}
			return out, true
		}
	}
	return Writer{}, false
}

// runsBrine reports the container this program runs in, and any of Brine's.
func (s Scope) runsBrine(c orchestrator.HostContainer, all []orchestrator.HostContainer) bool {
	for _, other := range all {
		if s.Own != "" && other.ID == s.Own && (c.ID == s.Own || repository(c.Image) == repository(other.Image)) {
			return true
		}
	}
	return repository(c.Image) == brineImage
}

// refusal says why a container cannot be taken over.
func (v *view) refusal(c orchestrator.HostContainer, service string, held map[string]string) string {
	s, all := v.Scope, v.all
	if s.runsBrine(c, all) {
		return "Brine or its agent runs in it"
	}
	if unit := orchestrator.SystemdUnit(c.Labels); unit != "" {
		return "the systemd unit " + unit + " runs it: stop and disable that unit first"
	}
	if c.AutoRemove {
		return "it was started with --rm, so it would be gone once stopped"
	}
	if c.RestartFixed {
		return "this engine cannot switch off its restart policy " + c.Restart + ", so it would start again beside the new one: Podman 5.1 or later can"
	}
	for _, other := range all {
		if owner, ok := networkOwner(c, all); ok && held[owner.ID] == "" && other.ID == owner.ID {
			return "it uses the network of " + owner.Name + ", which is not taken over"
		}
		if owner, ok := networkOwner(other, all); ok && owner.ID == c.ID && held[other.ID] == "" {
			return other.Name + " uses its network and is not taken over"
		}
		if other.Name == orchestrator.TakenName(c.Name) {
			return "an earlier take-over kept a container as " + other.Name + ": remove it first"
		}
	}
	if strings.HasPrefix(c.NetworkMode, "container:") {
		if _, ok := networkOwner(c, all); !ok {
			return "it uses the network of a container that is not there"
		}
	}
	if c.StopTimeout == orchestrator.NoStopLimit {
		return "it has no limit on how long it may take to stop: give it a stop time"
	}
	// The new container has to find what it wrote where it wrote it.
	for _, had := range c.Mounts {
		if !writes(had) || had.Type == "bind" && runtimeFolder(had.Source) {
			continue
		}
		kept := v.storeOf(had)
		var there, elsewhere bool
		for _, w := range v.wants[service] {
			// A folder of the system that both mount is in its place too.
			if kept.same(w.store) || kept.folder != "" && kept.folder == w.folder {
				there = there || path.Clean(w.mount.Target) == path.Clean(had.Target)
				elsewhere = true
			}
		}
		what := describe(had)
		if had.Type == "volume" && anonymous(had.Source) {
			what = "unnamed " + what
		}
		switch {
		case there:
		case elsewhere:
			return fmt.Sprintf("it writes %s at %s, which service %s mounts at another path: stop it, or mount it at %s", what, had.Target, service, had.Target)
		case v.unreadHere(had, service) != "":
			return fmt.Sprintf("volume %s cannot be read, so whether its data in %s would be in the new container is not known: see to the volume's driver, then plan again",
				v.unreadHere(had, service), what)
		default:
			return fmt.Sprintf("its data in %s would not be in the new container: mount that %s at %s in service %s of the recipe",
				what, kindWord(had), had.Target, service)
		}
	}
	created := s.selected()
	for _, name := range slices.Sorted(maps.Keys(created)) {
		// A check is not refused: it changes nothing.
		for _, phase := range []string{"beforeUp", "afterUp"} {
			if jobs := config.MatchedJobs(created[name].Hooks, phase, "create"); len(jobs) > 0 {
				return "service " + name + " runs job " + jobs[0] + ", whose effects would stay if the take-over failed"
			}
		}
	}
	return ""
}

// unreadHere is the volume whose failed read keeps it from being told whether
// the service writes what a container's mount does, or "". Only a folder can be
// behind another name.
func (v *view) unreadHere(had config.VolumeMount, service string) string {
	for _, w := range v.wants[service] {
		switch {
		case had.Type == "volume" && v.unread[had.Source] && w.nests:
			return had.Source
		case v.unread[w.volume] && had.Type == "bind":
			return w.volume
		}
	}
	return ""
}

// networkOwner is the container whose network another is in.
func networkOwner(c orchestrator.HostContainer, all []orchestrator.HostContainer) (orchestrator.HostContainer, bool) {
	of, ok := strings.CutPrefix(c.NetworkMode, "container:")
	if !ok || of == "" {
		return orchestrator.HostContainer{}, false
	}
	for _, other := range all {
		if other.ID == of || other.Name == of || len(of) >= 12 && strings.HasPrefix(other.ID, of) {
			return other, true
		}
	}
	return orchestrator.HostContainer{}, false
}

// samePort reports that a container publishes a port the service wants.
func samePort(c orchestrator.HostContainer, svc *config.Service, published []orchestrator.PublishedPort) bool {
	ports, err := config.NormalizePorts(svc.Ports)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(ports, func(p config.PortBinding) bool {
		n, err := strconv.Atoi(p.Published)
		return err == nil && slices.ContainsFunc(published, func(held orchestrator.PublishedPort) bool {
			return held.Container == c.Name && held.Port == n && held.Protocol == p.Protocol
		})
	})
}

// writes reports a mount that keeps data a container writes: a socket and a
// tmpfs are none.
func writes(m config.VolumeMount) bool {
	return !m.ReadOnly && m.Type != "tmpfs" && !strings.HasSuffix(m.Source, ".sock")
}

// runtimeFolder reports a folder the kernel or a running program makes, so that
// nothing in it has to be found again.
func runtimeFolder(folder string) bool {
	return orchestrator.SystemFolder(folder) && !within("/etc", folder) && !within("/usr", folder)
}

func kindWord(m config.VolumeMount) string {
	if m.Type == "volume" {
		return "volume"
	}
	return "folder"
}

// anonymous reports the name an engine gives a volume it was given none for.
func anonymous(volume string) bool {
	return len(volume) == 64 && strings.Trim(volume, "0123456789abcdef") == ""
}

func describe(m config.VolumeMount) string { return kindWord(m) + " " + m.Source }

// within reports that a path is the folder, or inside it.
func within(folder, p string) bool {
	folder = path.Clean(folder)
	return p == folder || strings.HasPrefix(p, strings.TrimSuffix(folder, "/")+"/")
}

// SameImage reports two references of one image, whatever their tag.
func SameImage(a, b string) bool { return repository(a) == repository(b) }

// repository is an image reference without its tag and digest, and without
// what Docker leaves out of one.
func repository(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	if i := strings.LastIndexByte(ref, ':'); i > strings.LastIndexByte(ref, '/') {
		ref = ref[:i]
	}
	ref = strings.TrimPrefix(ref, "docker.io/")
	return strings.TrimPrefix(ref, "library/")
}

// ErrChanged means that what was asked to be taken over is not what holds the
// stack's services now.
var ErrChanged = errors.New("the containers to take over are not those that were reviewed")

// Refused is a container that was asked for and cannot be taken over.
type Refused struct{ Name, Service, Why string }

func (e *Refused) Error() string { return "cannot take over " + e.Name + ": " + e.Why }

// Choose turns the IDs that were asked for into what is taken over. They must
// be all that hold the stack's services: one left running beside the new one
// could write the same data.
func Choose(found []Container, ids []string) ([]dag.Taken, error) {
	asked := map[string]bool{}
	for _, id := range ids {
		asked[id] = true
	}
	// What cannot be taken over refuses all of it, whatever was asked.
	for _, c := range found {
		if c.Refused != "" && len(asked) > 0 {
			return nil, &Refused{Name: c.Name, Service: c.Service, Why: c.Refused}
		}
	}
	var out []dag.Taken
	for _, c := range found {
		if !asked[c.ID] {
			return nil, ErrChanged
		}
		delete(asked, c.ID)
		out = append(out, c.Taken)
	}
	if len(asked) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrChanged, strings.Join(slices.Sorted(maps.Keys(asked)), ", "))
	}
	return out, nil
}
