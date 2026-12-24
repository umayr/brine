package main

import (
	"context"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"

	"github.com/umayr/brine/internal/composeproject"
	"github.com/umayr/brine/internal/engine"
)

// shopContainers are a synthetic app another tool runs, for scenario "compose".
func shopContainers() []engine.ContainerInfo {
	var out []engine.ContainerInfo
	for i, service := range []string{"db", "web"} {
		out = append(out, engine.ContainerInfo{ID: hexRun(string(rune('1'+i)), 32), Name: "shop-" + service + "-1",
			Image: "example/" + service + ":1", State: "running", Status: "Up 3 days",
			Labels: map[string]string{composeproject.ProjectLabel: "shop", "com.docker.compose.service": service}})
	}
	return out
}

// ReadComposeProject describes that app; its values are synthetic.
func (e agentEngine) ReadComposeProject(_ context.Context, project string) (composeproject.Input, error) {
	in := composeproject.Input{Project: project}
	if e.scenario != "compose" || project != "shop" {
		return in, nil
	}
	in.Networks = map[string]network.Inspect{"shop_default": {Name: "shop_default", Driver: "bridge",
		Labels: map[string]string{composeproject.ProjectLabel: "shop", "com.docker.compose.network": "default"}}}
	for _, c := range shopContainers() {
		service := c.Labels["com.docker.compose.service"]
		env := []string{"SHOP_NAME=Corner shop"}
		host := &container.HostConfig{NetworkMode: "shop_default", RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped}}
		var mounts []container.MountPoint
		if service == "db" {
			env = []string{"POSTGRES_PASSWORD=synthetic-fixture-password"}
			mounts = []container.MountPoint{{Type: mount.TypeVolume, Name: "shop_data", Destination: "/var/lib/postgresql/data", RW: true}}
		}
		in.Containers = append(in.Containers, composeproject.Container{
			Inspect: container.InspectResponse{
				ContainerJSONBase: &container.ContainerJSONBase{ID: c.ID, Name: "/" + c.Name, Image: "sha256:" + service, HostConfig: host},
				Config:            &container.Config{Image: c.Image, Env: env, Labels: c.Labels},
				Mounts:            mounts,
				NetworkSettings:   &container.NetworkSettings{Networks: map[string]*network.EndpointSettings{"shop_default": {}}},
			},
			Image: &image.InspectResponse{RepoDigests: []string{c.Image + "@sha256:" + hexRun("c", 64)}, Config: &dockerspec.DockerOCIImageConfig{}},
		})
	}
	return in, nil
}
