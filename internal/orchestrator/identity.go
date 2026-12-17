package orchestrator

import (
	"context"
	"errors"

	"github.com/containers/podman/v5/pkg/bindings/system"
)

// Identity is what Docker reports that tells daemons apart.
func (d *DockerEngine) Identity(ctx context.Context) (daemonID, graphRoot string, rootlessUID uint32, err error) {
	info, err := d.cli.Info(ctx)
	if err != nil {
		return "", "", 0, err
	}
	return info.ID, info.DockerRootDir, 0, nil
}

// Identity is what Podman reports that tells its storages apart: the graph root
// and, for a rootless engine, the user it runs as. Podman's own ID is random.
func (p *PodmanEngine) Identity(ctx context.Context) (daemonID, graphRoot string, rootlessUID uint32, err error) {
	info, err := system.Info(p.operationContext(ctx), nil)
	if err != nil {
		return "", "", 0, err
	}
	if info == nil || info.Store == nil || info.Host == nil {
		return "", "", 0, errors.New("Podman reported no storage")
	}
	if info.Host.Security.Rootless {
		found := false
		for _, mapping := range info.Host.IDMappings.UIDMap {
			if mapping.ContainerID == 0 && mapping.HostID >= 0 {
				rootlessUID, found = uint32(mapping.HostID), true
			}
		}
		if !found {
			return "", "", 0, errors.New("rootless Podman reported no user ID")
		}
	}
	return "", info.Store.GraphRoot, rootlessUID, nil
}
