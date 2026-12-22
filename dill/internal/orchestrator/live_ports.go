package orchestrator

import (
	"cmp"
	"slices"
	"strconv"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/go-connections/nat"

	"github.com/umayr/brine/dill/internal/config"
)

// dockerPorts reads a container's ports as they were configured. Docker lists
// none under NetworkSettings.Ports while the container is not running, which
// would make a stopped or crash-looping service look changed.
func dockerPorts(mode container.NetworkMode, bindings nat.PortMap, exposed nat.PortSet) []config.PortBinding {
	// These publish nothing of their own.
	if mode.IsHost() || mode.IsNone() || mode.IsContainer() {
		return nil
	}
	var ports []config.PortBinding
	for port, list := range bindings {
		for _, b := range list {
			published := b.HostPort
			if published == "" {
				published = "0" // Docker picks one at every start
			}
			ports = append(ports, config.PortBinding{HostIP: b.HostIP, Published: published, Target: port.Port(), Protocol: port.Proto()})
		}
	}
	for port := range exposed {
		if len(bindings[port]) == 0 {
			ports = append(ports, config.PortBinding{Target: port.Port(), Protocol: port.Proto()})
		}
	}
	sortPorts(ports)
	return ports
}

// The engines report ports and mounts from maps, in no fixed order, and a plan
// digest holds them.
func sortPorts(ports []config.PortBinding) {
	number := func(s string) int { n, _ := strconv.Atoi(s); return n }
	slices.SortFunc(ports, func(a, b config.PortBinding) int {
		return cmp.Or(cmp.Compare(number(a.Target), number(b.Target)), cmp.Compare(a.Protocol, b.Protocol),
			cmp.Compare(a.HostIP, b.HostIP), cmp.Compare(number(a.Published), number(b.Published)))
	})
}

func sortMounts(mounts []config.VolumeMount) {
	slices.SortFunc(mounts, func(a, b config.VolumeMount) int { return cmp.Compare(a.Target, b.Target) })
}
