package engine

import (
	"context"
	"errors"
	"slices"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"

	"github.com/umayr/brine/internal/composeproject"
)

// maxProjectContainers is more than an app that Brine can run has.
const maxProjectContainers = 100

// ReadComposeProjects inspects the containers of these Compose projects, running
// or not, with their images and networks. It lists the host's containers once
// and changes nothing. The answer has one Input for each project, in that order;
// a project with no container gives none.
func (e *DockerEngine) ReadComposeProjects(ctx context.Context, projects []string) ([]composeproject.Input, error) {
	list, err := e.cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, err
	}
	about, err := e.cli.Info(ctx)
	if err != nil {
		return nil, err
	}
	volumes, err := e.cli.VolumeList(ctx, volume.ListOptions{})
	if err != nil {
		return nil, err
	}
	madeFor := map[string]string{}
	for _, v := range volumes.Volumes {
		madeFor[v.Name] = v.Labels[composeproject.ProjectLabel]
	}
	read := projectReader{cli: e.cli, images: map[string]*image.InspectResponse{}, networks: map[string]network.Inspect{}}
	var out []composeproject.Input
	for _, project := range projects {
		in := composeproject.Input{Project: project, Rootless: slices.Contains(about.SecurityOptions, "name=rootless"), Networks: read.networks, Volumes: madeFor}
		var members []container.Summary
		for _, c := range list {
			if c.Labels[composeproject.ProjectLabel] == project {
				members = append(members, c)
			} else {
				in.Others = append(in.Others, neighbour(c))
			}
		}
		if in.TooLarge = len(members) > maxProjectContainers; !in.TooLarge {
			for _, listed := range members {
				c, err := read.container(ctx, listed.ID)
				if err != nil {
					return nil, err
				}
				if c != nil {
					in.Containers = append(in.Containers, *c)
				}
			}
		}
		out = append(out, in)
	}
	return out, nil
}

// neighbour is what the list says of a container outside the project.
func neighbour(c container.Summary) composeproject.Neighbour {
	n := composeproject.Neighbour{Name: c.ID}
	if len(c.Names) > 0 {
		n.Name = strings.TrimPrefix(c.Names[0], "/")
	}
	if c.NetworkSettings != nil {
		for name := range c.NetworkSettings.Networks {
			n.Networks = append(n.Networks, name)
		}
	}
	for _, m := range c.Mounts {
		if m.Type == mount.TypeVolume {
			n.Volumes = append(n.Volumes, m.Name)
		}
	}
	return n
}

// projectReader reads each image and network once.
type projectReader struct {
	cli      *client.Client
	images   map[string]*image.InspectResponse
	networks map[string]network.Inspect
}

// container inspects one container, or gives nil when it is gone since the list.
func (r *projectReader) container(ctx context.Context, id string) (*composeproject.Container, error) {
	info, err := r.cli.ContainerInspect(ctx, id)
	if cerrdefs.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if info.ContainerJSONBase == nil || info.Config == nil || info.HostConfig == nil {
		return nil, errors.New("container inspection is incomplete")
	}
	c := &composeproject.Container{Inspect: info}
	if c.Image, err = r.image(ctx, info.Image); err != nil {
		return nil, err
	}
	named, err := r.image(ctx, info.Config.Image)
	if err != nil {
		return nil, err
	}
	if named != nil {
		c.Named = named.ID
	}
	if info.NetworkSettings == nil {
		return c, nil
	}
	for name := range info.NetworkSettings.Networks {
		if _, done := r.networks[name]; done || name == "host" || name == "none" {
			continue
		}
		n, err := r.cli.NetworkInspect(ctx, name, network.InspectOptions{})
		switch {
		case err == nil:
			r.networks[name] = n
		case !cerrdefs.IsNotFound(err):
			return nil, err
		}
	}
	return c, nil
}

// image is the image a reference names, or nil when there is none.
func (r *projectReader) image(ctx context.Context, ref string) (*image.InspectResponse, error) {
	if known, done := r.images[ref]; done {
		return known, nil
	}
	found, err := r.cli.ImageInspect(ctx, ref)
	switch {
	case err == nil:
		r.images[ref] = &found
	case cerrdefs.IsNotFound(err):
		r.images[ref] = nil
	default:
		return nil, err
	}
	return r.images[ref], nil
}
