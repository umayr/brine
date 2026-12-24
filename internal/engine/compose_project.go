package engine

import (
	"context"
	"errors"
	"slices"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/network"

	"github.com/umayr/brine/internal/composeproject"
)

// maxProjectContainers is more than an app that Brine can run has.
const maxProjectContainers = 100

// ErrProjectTooLarge is a project with more containers than are read.
var ErrProjectTooLarge = errors.New("the Compose project has too many containers")

// ReadComposeProject inspects the containers of one Compose project, running or
// not, with their images and networks. It changes nothing. A project with no
// container gives none.
func (e *DockerEngine) ReadComposeProject(ctx context.Context, project string) (composeproject.Input, error) {
	in := composeproject.Input{Project: project, Networks: map[string]network.Inspect{}}
	list, err := e.cli.ContainerList(ctx, container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("label", composeproject.ProjectLabel+"="+project))})
	if err != nil {
		return in, err
	}
	if len(list) > maxProjectContainers {
		return in, ErrProjectTooLarge
	}
	about, err := e.cli.Info(ctx)
	if err != nil {
		return in, err
	}
	in.Rootless = slices.Contains(about.SecurityOptions, "name=rootless")
	for _, listed := range list {
		info, err := e.cli.ContainerInspect(ctx, listed.ID)
		if cerrdefs.IsNotFound(err) {
			continue
		}
		if err != nil {
			return in, err
		}
		if info.ContainerJSONBase == nil || info.Config == nil || info.HostConfig == nil {
			return in, errors.New("container inspection is incomplete")
		}
		c := composeproject.Container{Inspect: info}
		made, err := e.cli.ImageInspect(ctx, info.Image)
		switch {
		case err == nil:
			c.Image = &made
		case !cerrdefs.IsNotFound(err):
			return in, err
		}
		named, err := e.cli.ImageInspect(ctx, info.Config.Image)
		switch {
		case err == nil:
			c.Named = named.ID
		case !cerrdefs.IsNotFound(err):
			return in, err
		}
		if info.NetworkSettings != nil {
			for name := range info.NetworkSettings.Networks {
				if _, read := in.Networks[name]; read || name == "host" || name == "none" {
					continue
				}
				n, err := e.cli.NetworkInspect(ctx, name, network.InspectOptions{})
				switch {
				case err == nil:
					in.Networks[name] = n
				case !cerrdefs.IsNotFound(err):
					return in, err
				}
			}
		}
		in.Containers = append(in.Containers, c)
	}
	return in, nil
}
