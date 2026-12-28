package orchestrator

import (
	"context"
	"errors"
	"slices"

	"github.com/containers/podman/v5/pkg/bindings/system"

	"github.com/umayr/brine/dill/internal/config"
)

// HostFacts is what the engine says of the machine it runs on.
type HostFacts struct {
	config.EngineLimits
	DataRoot string // where it keeps images and volumes
}

// HostFacts reads what Docker reports.
func (d *DockerEngine) HostFacts(ctx context.Context) (HostFacts, error) {
	info, err := d.cli.Info(ctx)
	if err != nil {
		return HostFacts{}, err
	}
	return HostFacts{EngineLimits: config.EngineLimits{Memory: info.MemTotal, LogDriver: info.LoggingDriver,
		NoMemory: !info.MemoryLimit, NoPids: !info.PidsLimit}, DataRoot: info.DockerRootDir}, nil
}

// HostFacts reads what Podman reports. A rootless engine can set only the
// limits whose cgroup controllers its user was given.
func (p *PodmanEngine) HostFacts(ctx context.Context) (HostFacts, error) {
	info, err := system.Info(p.operationContext(ctx), nil)
	if err != nil {
		return HostFacts{}, err
	}
	if info == nil || info.Host == nil || info.Store == nil {
		return HostFacts{}, errors.New("Podman reported no host")
	}
	lacks := func(controller string) bool {
		return info.Host.Security.Rootless && !slices.Contains(info.Host.CgroupControllers, controller)
	}
	return HostFacts{EngineLimits: config.EngineLimits{Memory: info.Host.MemTotal, LogDriver: info.Host.LogDriver,
		NoMemory: lacks("memory"), NoPids: lacks("pids"), NoLogFiles: true}, DataRoot: info.Store.GraphRoot}, nil
}
