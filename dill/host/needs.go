package host

import (
	"cmp"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
)

// NeedKind is a kind of [Need].
type NeedKind string

const (
	NeedPrivileged   NeedKind = "privileged"
	NeedCapability   NeedKind = "capability"
	NeedHostNetwork  NeedKind = "host-network"
	NeedHostPID      NeedKind = "host-pid"
	NeedDevice       NeedKind = "device"
	NeedEngineSocket NeedKind = "engine-socket"
	// NeedHostFolder is a bind mount, also one made through a volume's driver
	// options. Value is the path as the recipe writes it: a relative one is of
	// the stack's own folder. It says read-only where it is.
	NeedHostFolder NeedKind = "host-folder"
	NeedPort       NeedKind = "port"
	NeedSecret     NeedKind = "secret"
	NeedJob        NeedKind = "job"
	NeedHook       NeedKind = "hook"
	// NeedSnapshot is a command that saves, restores or removes data.
	NeedSnapshot NeedKind = "snapshot"
	NeedImage    NeedKind = "image"
	// NeedExternal is a volume or network that is not the stack's own, or has a
	// name of its own on the engine.
	NeedExternal NeedKind = "external"
	NeedSysctl   NeedKind = "sysctl"
	NeedGroup    NeedKind = "group"
	// NeedNetwork and NeedExtraHost are of a job: the networks it joins and the
	// host names it is given. A service's show in the plan of a deployment.
	NeedNetwork   NeedKind = "network"
	NeedExtraHost NeedKind = "extra-host"
)

// Need is one thing a recipe asks of the host or the engine that a reviewer
// looks at. Value can hold configuration values.
type Need struct {
	Kind NeedKind
	// Workload is the service, or "job <name>" and "snapshot of <service>".
	Workload string
	Value    string
}

// engineSockets are where engines listen. A bind of one, or of a folder that
// holds one, hands over the host.
var engineSockets = []string{"/var/run/docker.sock", "/run/docker.sock", "/run/podman/podman.sock", "/var/run/podman/podman.sock", "/run/containerd/containerd.sock", "/run/user"}

// standIn is a folder far below the root that relative sources are resolved
// against, so that they can be told from absolute ones and shown as they are
// written, however far up they lead.
var standIn = strings.Repeat("/-", 1500)

// asWritten is a source resolved against standIn as the recipe has it.
func asWritten(source string) string {
	if !strings.HasPrefix(source, "/-/-") {
		return source
	}
	rel, err := filepath.Rel(standIn, source)
	if err != nil || rel == "." {
		return "."
	}
	if !strings.HasPrefix(rel, "../") && rel != ".." {
		rel = "./" + rel
	}
	return rel
}

// reachesEngine reports whether a bind gives the engine's socket. Where a
// relative source leads is not known here, so ../../run/docker.sock counts.
func reachesEngine(source string) bool {
	if strings.HasPrefix(source, "./") || source == "." {
		return strings.HasSuffix(source, ".sock")
	}
	if up := strings.TrimLeft(source, "./"); strings.HasPrefix(source, "..") {
		if up == "" {
			return false
		}
		source = "/" + up
	}
	source = filepath.Clean(source)
	if strings.HasSuffix(source, ".sock") {
		return true
	}
	return slices.ContainsFunc(engineSockets, func(socket string) bool {
		return source == "/" || source == socket || strings.HasPrefix(socket, source+"/") || strings.HasPrefix(source, "/run/user/")
	})
}

// attachmentText is one of a job's networks as its reviewer reads it.
func attachmentText(a config.NetworkAttachment) string {
	more := []string{}
	if len(a.Aliases) > 0 {
		more = append(more, "as "+strings.Join(a.Aliases, " "))
	}
	for _, address := range []string{a.IPv4Address, a.IPv6Address, a.MACAddress} {
		if address != "" {
			more = append(more, address)
		}
	}
	if len(more) == 0 {
		return a.Network
	}
	return a.Network + " (" + strings.Join(more, ", ") + ")"
}

// jobFields are the settings of a job's container that its reviewer has to see
// in the job's plan. No earlier container says what changed, so each is told as
// it will be.
func jobFields(j *config.Job) []Field {
	var devices, hosts, networks []string
	for _, d := range j.Devices {
		devices = append(devices, d.String())
	}
	for _, h := range j.ExtraHosts {
		hosts = append(hosts, h.Entry())
	}
	for _, n := range j.Networks {
		networks = append(networks, attachmentText(n))
	}
	var out []Field
	for _, f := range []struct {
		name   string
		values []string
	}{{"devices", devices}, {"extraHosts", hosts}, {"networks", networks}} {
		if len(f.values) > 0 {
			out = append(out, Field{Name: f.name, After: strings.Join(f.values, ",")})
		}
	}
	return out
}

// needs lists what a configuration asks for, sorted and without repeats.
func needs(cfg *config.DillConfig) []Need {
	var out []Need
	for _, w := range cfg.StorageWorkloads() {
		s := w.Workload
		if s == nil {
			continue
		}
		name := w.Name
		if w.Job {
			name = "job " + w.Name
			if service, ok := strings.CutPrefix(w.Name, config.SnapshotWorkload("")); ok && cfg.Jobs[w.Name] == nil {
				name = "snapshot of " + service
			}
		}
		add := func(kind NeedKind, value string) { out = append(out, Need{kind, name, value}) }
		if s.Privileged {
			add(NeedPrivileged, "")
		}
		for _, c := range s.CapAdd {
			add(NeedCapability, c)
		}
		if s.NetworkMode == "host" {
			add(NeedHostNetwork, "")
		}
		if s.PidMode == "host" {
			add(NeedHostPID, "")
		}
		if w.Job {
			for _, n := range s.Networks {
				add(NeedNetwork, attachmentText(n))
			}
			for _, h := range s.ExtraHosts {
				add(NeedExtraHost, h.Entry())
			}
		}
		for _, d := range s.Devices {
			d = d.Normalized()
			add(NeedDevice, d.HostPath+" ("+d.Permissions+")")
		}
		if s.GPUs != nil {
			add(NeedDevice, "NVIDIA GPUs ("+s.GPUs.String()+")")
		}
		for key, value := range s.Sysctls {
			add(NeedSysctl, key+"="+value)
		}
		for _, g := range s.GroupAdd {
			add(NeedGroup, fmt.Sprint(g))
		}
		folder := func(source string, readOnly bool) {
			kind := NeedHostFolder
			if reachesEngine(source) {
				kind = NeedEngineSocket
			}
			if readOnly {
				source += " (read-only)"
			}
			add(kind, source)
		}
		// A configuration that was loaded has volumes that can be read.
		shown := *s
		shown.BaseDir = standIn
		volumes, _ := shown.NormalizedVolumes()
		for _, v := range volumes {
			switch {
			case v.Type == "bind":
				folder(asWritten(v.Source), v.ReadOnly)
			case v.Type == "volume" && v.External:
				add(NeedExternal, "volume "+cmp.Or(v.Name, v.Source))
			case v.Type == "volume" && v.Name != "" && (v.Declaration == nil || len(v.Declaration.DriverOptions) == 0):
				add(NeedExternal, "volume named "+v.Name)
			case v.Type == "volume" && v.Declaration != nil && len(v.Declaration.DriverOptions) > 0:
				if device := v.Declaration.DriverOptions["device"]; strings.HasPrefix(device, "/") {
					folder(device, v.ReadOnly)
				} else {
					options := v.Declaration.DriverOptions
					for _, key := range slices.Sorted(maps.Keys(options)) {
						add(NeedHostFolder, "volume option "+key+"="+options[key])
					}
				}
			}
		}
		ports, _ := config.NormalizePorts(s.Ports)
		for _, p := range ports {
			if p.Published == "" {
				continue
			}
			port := "port " + p.Published
			if p.Published == "0" {
				port = "a port the engine picks for " + p.Target
			}
			add(NeedPort, port+"/"+p.Protocol+" on "+cmp.Or(p.HostIP, "every address"))
		}
		for _, secret := range s.Secrets {
			add(NeedSecret, secret.Name)
		}
		if image := s.ImageRef(); image != "" {
			add(NeedImage, image)
		}
		if h := s.Hooks; h != nil {
			for _, job := range h.CanStop {
				add(NeedHook, "can stop: job "+job)
			}
			for _, job := range h.Check {
				add(NeedHook, "check: job "+job)
			}
			for _, job := range h.BeforeStop {
				add(NeedHook, "before stop: job "+job)
			}
			for _, job := range h.AfterStart {
				add(NeedHook, "after start: job "+job)
			}
			for phase, hooks := range map[string][]config.Hook{"before up": h.BeforeUp, "after up": h.AfterUp, "before down": h.BeforeDown, "after down": h.AfterDown} {
				for _, hook := range hooks {
					add(NeedHook, phase+": job "+hook.Job)
				}
			}
		}
		if s.Snapshot != nil {
			for what, command := range map[string][]string{"save": s.Snapshot.Save, "restore": s.Snapshot.Restore, "remove": s.Snapshot.Remove} {
				if len(command) > 0 {
					add(NeedSnapshot, what+": "+strings.Join(command, " "))
				}
			}
		}
	}
	for name, job := range cfg.Jobs {
		if job != nil {
			out = append(out, Need{NeedJob, "job " + name, strings.Join(slices.Concat(job.Entrypoint, job.Command), " ")})
		}
	}
	for _, n := range cfg.Networks {
		switch {
		case n.IsExternal():
			out = append(out, Need{NeedExternal, "", "network " + cmp.Or(n.EngineName, n.Name)})
		case n.Driver != "" && n.Driver != "bridge":
			out = append(out, Need{NeedExternal, "", "network " + n.Name + " with driver " + n.Driver})
		}
	}
	slices.SortFunc(out, func(a, b Need) int {
		return cmp.Or(strings.Compare(string(a.Kind), string(b.Kind)), strings.Compare(a.Workload, b.Workload), strings.Compare(a.Value, b.Value))
	})
	return slices.Compact(out)
}
