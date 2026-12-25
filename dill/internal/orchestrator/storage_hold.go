package orchestrator

import (
	"context"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/containers/podman/v5/libpod/define"
	"github.com/containers/podman/v5/pkg/bindings"
	"github.com/containers/podman/v5/pkg/bindings/containers"
	"github.com/containers/podman/v5/pkg/specgen"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/versions"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/umayr/brine/dill/internal/config"
)

// A container has the marker files of the storage it needs mounted, read-only,
// besides the storage itself. An engine that starts it after a reboot, before
// the storage is there, finds no file to mount and refuses.

func holdTarget(target string) bool {
	return strings.HasPrefix(target, config.StorageHoldDir+"/")
}

func holdPath(i int) string { return config.StorageHoldDir + "/" + strconv.Itoa(i) }

// holdMounts are the marker files of a container. An engine that cannot mount
// one file of a volume would mount all of it, so there volumes hold nothing.
func (d *DockerEngine) holdMounts(holds []config.VolumeMount, stack string) []mount.Mount {
	var out []mount.Mount
	for i, h := range holds {
		m := mount.Mount{Type: mount.TypeBind, Source: path.Join(h.Source, h.Expect.File), Target: holdPath(i), ReadOnly: true}
		if h.Type == "volume" {
			if versions.LessThan(d.cli.ClientVersion(), "1.45") {
				continue
			}
			m.Type, m.Source = mount.TypeVolume, h.EngineName(stack)
			m.VolumeOptions = &mount.VolumeOptions{NoCopy: true, Subpath: h.Expect.File}
		}
		out = append(out, m)
	}
	return out
}

func dockerHolds(mounts []mount.Mount) []config.VolumeMount {
	var out []config.VolumeMount
	for _, m := range mounts {
		switch {
		case !holdTarget(m.Target):
		case m.Type == mount.TypeVolume && m.VolumeOptions != nil:
			out = append(out, hold("volume", m.Source, m.VolumeOptions.Subpath))
		case m.Type == mount.TypeBind:
			out = append(out, hold("bind", path.Dir(m.Source), path.Base(m.Source)))
		}
	}
	return out
}

func hold(kind, source, file string) config.VolumeMount {
	return config.VolumeMount{Type: kind, Source: source, Expect: &config.StorageMarker{File: file}}
}

// addHolds is holdMounts for Podman, which mounts one file of a volume from 5.4.
func (p *PodmanEngine) addHolds(s *specgen.SpecGenerator, holds []config.VolumeMount, stack string) {
	version := bindings.ServiceVersion(p.conn)
	for i, h := range holds {
		if h.Type != "volume" {
			s.Mounts = append(s.Mounts, specs.Mount{Type: "bind", Source: path.Join(h.Source, h.Expect.File), Destination: holdPath(i), Options: []string{"ro"}})
		} else if version.Major > 5 || version.Major == 5 && version.Minor >= 4 {
			s.Volumes = append(s.Volumes, &specgen.NamedVolume{Name: h.EngineName(stack), Dest: holdPath(i), Options: []string{"ro", "nocopy"}, SubPath: h.Expect.File})
		}
	}
}

func podmanHolds(mounts []define.InspectMount) []config.VolumeMount {
	var out []config.VolumeMount
	for _, m := range mounts {
		switch {
		case !holdTarget(m.Destination):
		case m.Type == "volume":
			out = append(out, hold("volume", m.Name, m.SubPath))
		default:
			out = append(out, hold("bind", path.Dir(m.Source), path.Base(m.Source)))
		}
	}
	return out
}

// HeldBack reports whether a container is down because its engine found storage
// missing when it last started it. A stop, or an end of its own, leaves no error.
// An error of the command, which names no mount, is not one of storage.
func HeldBack(live *LiveConfig) bool {
	said := strings.ToLower(live.StartError)
	return len(live.Holds) > 0 && !strings.Contains(said, "exec:") &&
		slices.ContainsFunc([]string{"no such file", "mount", "cannot access path"}, func(s string) bool { return strings.Contains(said, s) })
}

// StartsUnlessStopped is always true: Docker starts such a container itself.
func (d *DockerEngine) StartsUnlessStopped(context.Context) (bool, error) { return true, nil }

// StartsUnlessStopped is true since the version whose boot unit asks for
// should-start-on-boot, a filter that an older one refuses.
func (p *PodmanEngine) StartsUnlessStopped(ctx context.Context) (bool, error) {
	last := 1
	_, err := containers.List(p.operationContext(ctx), &containers.ListOptions{Last: &last, Filters: map[string][]string{"should-start-on-boot": {"true"}}})
	if err != nil && strings.Contains(err.Error(), "invalid filter") {
		return false, nil
	}
	return err == nil, err
}
