package engine

import (
	"path"
	"slices"
	"strings"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
)

// systemPlaces are folders and files of the host that hold nothing of an app's:
// what is in them is the system's own.
var systemPlaces = []string{
	"/dev", "/proc", "/sys", "/run", "/var/run", "/lib/modules", "/usr/lib/modules", "/usr/share/zoneinfo",
	"/etc/localtime", "/etc/timezone", "/etc/hosts", "/etc/hostname", "/etc/resolv.conf", "/etc/machine-id",
}

// writesStorage reports whether a container can write through m to storage that
// outlives it: a named or anonymous volume, or a folder or file of the host that
// is not a socket, a device or one of the system's own. Docker and Podman list
// their mounts alike.
func writesStorage(m container.MountPoint) bool {
	if !m.RW {
		return false
	}
	switch m.Type {
	case mount.TypeVolume:
		return true
	case mount.TypeBind:
		source := path.Clean(m.Source)
		return !isSocket(source) && !isSocket(m.Destination) &&
			!slices.ContainsFunc(systemPlaces, func(p string) bool { return source == p || strings.HasPrefix(source, p+"/") })
	}
	return false
}

// isSocket goes by the name, as the list of containers says no more.
func isSocket(p string) bool {
	return strings.HasSuffix(p, ".sock") || strings.HasSuffix(p, ".socket") || strings.HasSuffix(p, ".sock.raw")
}
