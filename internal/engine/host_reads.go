package engine

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/docker/docker/api/types"
)

// HostDetails is what the engine reports about itself and the host it runs on.
// Empty or zero means it was not reported.
type HostDetails struct {
	ID, Version                             string
	Hostname, OperatingSystem, Architecture string
	// OSVersion is the distribution's version. Docker's OperatingSystem
	// already includes it and Podman's does not.
	OSVersion   string
	CPUCount    int
	MemoryTotal int64
	// DataRoot is the engine's data folder, on the engine host's filesystem.
	DataRoot string
	// Rootless is whether the engine runs as an ordinary user. Docker and
	// Podman both report it as "name=rootless" in their security options.
	Rootless bool
	// RegistryMirrors is whether Docker asks mirrors for Docker Hub's images.
	// It sends them the login of the pull too. Podman does not.
	RegistryMirrors bool
}

// ReadHostDetails asks the engine about itself. Podman's ID here is random on
// every call, so a Podman engine is recognised by ReadPodmanStorage instead.
func (e *DockerEngine) ReadHostDetails(ctx context.Context) (HostDetails, error) {
	if !IsSharedRead(ctx) {
		return e.readHostDetails(ctx)
	}
	return Share(&e.reads, ctx, "details", e.readHostDetails)
}

func (e *DockerEngine) readHostDetails(ctx context.Context) (HostDetails, error) {
	// Both are asked at once, so that a slow engine is waited for once. A
	// refused /info ends the other.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var version types.Version
	var versionErr error
	asked := make(chan struct{})
	go func() {
		defer close(asked)
		version, versionErr = e.cli.ServerVersion(ctx)
	}()
	info, err := e.cli.Info(ctx)
	if err != nil {
		return HostDetails{}, err
	}
	<-asked
	if versionErr != nil {
		return HostDetails{}, versionErr
	}
	details := HostDetails{
		ID: info.ID, Version: version.Version,
		Hostname: info.Name, OperatingSystem: info.OperatingSystem, Architecture: info.Architecture, OSVersion: info.OSVersion,
		CPUCount: info.NCPU, MemoryTotal: info.MemTotal, DataRoot: info.DockerRootDir,
		Rootless:        slices.Contains(info.SecurityOptions, "name=rootless"),
		RegistryMirrors: info.RegistryConfig != nil && len(info.RegistryConfig.Mirrors) > 0,
	}
	return details, nil
}

// ContainerDetail adds to ContainerInfo what only inspection reports. It holds
// environment names and never their values.
type ContainerDetail struct {
	ContainerInfo
	Command          []string
	EnvironmentNames []string
}

// ReadContainerDetail inspects one container by its full ID.
func (e *DockerEngine) ReadContainerDetail(ctx context.Context, id string) (ContainerDetail, error) {
	info, resp, err := e.inspect(ctx, id)
	if err != nil {
		return ContainerDetail{}, err
	}
	if info.ID != id {
		return ContainerDetail{}, errors.New("container inspection did not match the request")
	}
	detail := ContainerDetail{ContainerInfo: *info}
	if resp.Path != "" {
		detail.Command = append([]string{resp.Path}, resp.Args...)
	}
	for _, entry := range resp.Config.Env {
		// An entry without "=" is a name alone, never a value.
		name, _, _ := strings.Cut(entry, "=")
		if name != "" {
			detail.EnvironmentNames = append(detail.EnvironmentNames, name)
		}
	}
	sort.Strings(detail.EnvironmentNames)
	detail.EnvironmentNames = uniqueSorted(detail.EnvironmentNames)
	return detail, nil
}
