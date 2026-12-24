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

// composeService is one service of the synthetic apps that another tool runs,
// for scenario "compose".
type composeService struct {
	project, name, env, volume, dependsOn, links string
	capAdd                                       []string
}

// "media" has the name of a stack, and "lab" uses what Dill cannot do.
var composeServices = []composeService{
	{project: "shop", name: "db", env: "POSTGRES_PASSWORD=synthetic-fixture-password", volume: "shop_data"},
	{project: "shop", name: "web", env: "SHOP_NAME=Corner shop", dependsOn: "db:service_started:false"},
	{project: "shop", name: "worker", env: "QUEUE=orders", volume: "shop_data", links: "shop-db-1:db"},
	{project: "blog", name: "site", env: "TITLE=Notes"},
	{project: "lab", name: "probe", capAdd: []string{"ALL"}},
	{project: "media", name: "player"},
}

func composeContainers() []engine.ContainerInfo {
	var out []engine.ContainerInfo
	for i, s := range composeServices {
		out = append(out, engine.ContainerInfo{ID: hexRun(string("123456789"[i]), 32), Name: s.project + "-" + s.name + "-1",
			Image: "example/" + s.name + ":1", State: "running", Status: "Up 3 days",
			Labels: map[string]string{composeproject.ProjectLabel: s.project, "com.docker.compose.service": s.name, "com.docker.compose.depends_on": s.dependsOn}})
	}
	return out
}

// ReadComposeProjects describes those apps; their values are synthetic.
func (e agentEngine) ReadComposeProjects(_ context.Context, projects []string) ([]composeproject.Input, error) {
	var out []composeproject.Input
	for _, project := range projects {
		in := composeproject.Input{Project: project, Volumes: map[string]string{"shop_data": "shop"}}
		if e.scenario == "compose" {
			in.Containers = composeProject(project)
		}
		in.Networks = map[string]network.Inspect{project + "_default": {Name: project + "_default", Driver: "bridge",
			Labels: map[string]string{composeproject.ProjectLabel: project, "com.docker.compose.network": "default"}}}
		out = append(out, in)
	}
	return out, nil
}

func composeProject(project string) (out []composeproject.Container) {
	listed := composeContainers()
	for i, s := range composeServices {
		if s.project != project {
			continue
		}
		on := project + "_default"
		host := &container.HostConfig{NetworkMode: container.NetworkMode(on), CapAdd: s.capAdd, RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped}}
		endpoint := &network.EndpointSettings{}
		if s.links != "" {
			endpoint.Links = []string{s.links}
		}
		var mounts []container.MountPoint
		if s.volume != "" {
			mounts = []container.MountPoint{{Type: mount.TypeVolume, Name: s.volume, Destination: "/data", RW: true}}
		}
		c := listed[i]
		out = append(out, composeproject.Container{
			Inspect: container.InspectResponse{
				ContainerJSONBase: &container.ContainerJSONBase{ID: c.ID, Name: "/" + c.Name, Image: "sha256:" + s.name, HostConfig: host, State: &container.State{Running: true}},
				Config:            &container.Config{Image: c.Image, Env: []string{s.env}, Labels: c.Labels},
				Mounts:            mounts,
				NetworkSettings:   &container.NetworkSettings{Networks: map[string]*network.EndpointSettings{on: endpoint}},
			},
			Image: &image.InspectResponse{RepoDigests: []string{c.Image + "@sha256:" + hexRun("c", 64)}, Config: &dockerspec.DockerOCIImageConfig{}},
		})
	}
	return out
}
