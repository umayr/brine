package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"

	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/store"
)

// composeApp is an app as Compose leaves it on an engine: "web" and "worker"
// use the network and the volume of "db", and "worker" has a volume of its own.
type composeApp struct {
	t       *testing.T
	docker  *client.Client
	project string
	ids     map[string]string
	started string // when "worker" was
}

const composeTestImage = "docker.io/library/alpine:3.22"

// startComposeApp makes it with the labels of docker compose, or with the fewer
// ones of podman-compose. The test removes what it made.
func startComposeApp(t *testing.T, address string, podmanCompose bool) *composeApp {
	t.Helper()
	docker, err := client.NewClientWithOpts(client.WithHost(address), client.WithAPIVersionNegotiation())
	if err != nil {
		t.Fatal(err)
	}
	a := &composeApp{t: t, docker: docker, project: fmt.Sprintf("b5apart%d", time.Now().UnixNano()%1_000_000), ids: map[string]string{}}
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	pull, err := docker.ImagePull(ctx, composeTestImage, image.PullOptions{})
	must(err)
	_, err = io.Copy(io.Discard, pull)
	must(err)
	pull.Close()
	label := func(more ...string) map[string]string {
		labels := map[string]string{"com.docker.compose.project": a.project}
		for i := 0; i < len(more); i += 2 {
			if !podmanCompose || more[i] == "com.docker.compose.service" {
				labels[more[i]] = more[i+1]
			}
		}
		return labels
	}
	t.Cleanup(func() {
		ctx := context.Background()
		for _, id := range a.ids {
			_ = docker.ContainerRemove(ctx, id, container.RemoveOptions{Force: true})
		}
		_ = docker.NetworkRemove(ctx, a.network())
		_ = docker.VolumeRemove(ctx, a.project+"_data", false)
		_ = docker.VolumeRemove(ctx, a.project+"_queue", false)
		docker.Close()
	})
	_, err = docker.NetworkCreate(ctx, a.network(), network.CreateOptions{Driver: "bridge", Labels: label("com.docker.compose.network", "default")})
	must(err)
	for _, name := range []string{"data", "queue"} {
		_, err = docker.VolumeCreate(ctx, volume.CreateOptions{Name: a.project + "_" + name, Labels: label("com.docker.compose.volume", name)})
		must(err)
	}
	for _, service := range []string{"db", "web", "worker"} {
		mounts := []mount.Mount{{Type: mount.TypeVolume, Source: a.project + "_data", Target: "/data"}}
		depends := "db:service_started:false"
		switch service {
		case "db":
			depends = ""
		case "worker":
			mounts = append(mounts, mount.Mount{Type: mount.TypeVolume, Source: a.project + "_queue", Target: "/queue"})
		}
		name := a.project + "-" + service + "-1"
		if podmanCompose {
			name = a.project + "_" + service + "_1"
		}
		made, err := docker.ContainerCreate(ctx, &container.Config{Image: composeTestImage, Cmd: []string{"sleep", "3600"}, Env: []string{"ROLE=" + service},
			Labels: label("com.docker.compose.service", service, "com.docker.compose.container-number", "1", "com.docker.compose.depends_on", depends)},
			&container.HostConfig{NetworkMode: container.NetworkMode(a.network()), Mounts: mounts},
			&network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{a.network(): {Aliases: []string{service}}}}, nil, name)
		must(err)
		a.ids[service] = made.ID
		must(docker.ContainerStart(ctx, made.ID, container.StartOptions{}))
	}
	worker, err := docker.ContainerInspect(ctx, a.ids["worker"])
	must(err)
	a.started = worker.State.StartedAt
	a.sh(a.ids["worker"], "echo kept > /data/shared && echo kept > /queue/own")
	return a
}

func (a *composeApp) network() string { return a.project + "_default" }

// sh runs a command in a container and returns what it printed.
func (a *composeApp) sh(id, command string) string {
	a.t.Helper()
	ctx, cancel := context.WithTimeout(a.t.Context(), 30*time.Second)
	defer cancel()
	made, err := a.docker.ContainerExecCreate(ctx, id, container.ExecOptions{Cmd: []string{"sh", "-c", command}, AttachStdout: true, AttachStderr: true})
	if err != nil {
		a.t.Fatal(err)
	}
	stream, err := a.docker.ContainerExecAttach(ctx, made.ID, container.ExecAttachOptions{})
	if err != nil {
		a.t.Fatal(err)
	}
	defer stream.Close()
	var out bytes.Buffer
	if _, err := stdcopy.StdCopy(&out, &out, stream.Reader); err != nil {
		a.t.Fatal(err)
	}
	if done, err := a.docker.ContainerExecInspect(ctx, made.ID); err != nil || done.ExitCode != 0 {
		a.t.Fatalf("%s: exit %d %v: %s", command, done.ExitCode, err, out.String())
	}
	return strings.TrimSpace(out.String())
}

// leave stops and removes the old containers of services that moved.
func (a *composeApp) leave(services ...string) {
	a.t.Helper()
	for _, service := range services {
		if err := a.docker.ContainerRemove(a.t.Context(), a.ids[service], container.RemoveOptions{Force: true}); err != nil {
			a.t.Fatal(err)
		}
	}
}

// untouched is what a stack made of the other services may never change of
// "worker": the container and its run, its network, and its data.
func (a *composeApp) untouched(when string) {
	a.t.Helper()
	info, err := a.docker.ContainerInspect(a.t.Context(), a.ids["worker"])
	if err != nil {
		a.t.Fatalf("%s: worker: %v", when, err)
	}
	if !info.State.Running || info.State.StartedAt != a.started || info.NetworkSettings.Networks[a.network()] == nil {
		a.t.Fatalf("%s: worker changed: %+v %v", when, info.State, info.NetworkSettings.Networks)
	}
	if got := a.sh(a.ids["worker"], "cat /data/shared /queue/own"); got != "kept\nkept" {
		a.t.Fatalf("%s: data %q", when, got)
	}
	if n, err := a.docker.NetworkInspect(a.t.Context(), a.network(), network.InspectOptions{}); err != nil || n.Labels["dill.stack"] != "" {
		a.t.Fatalf("%s: network %v %v", when, n.Labels, err)
	}
}

// TestBrinesOwnAgentBringsInPartOfAComposeApp makes a stack of two services of
// a running Compose app and takes it through deploy, down, deploy, teardown
// with its data, and then brings in the rest as a stack of its own. The service
// left behind runs on throughout. See startOwnAgent for the engine it needs.
func TestBrinesOwnAgentBringsInPartOfAComposeApp(t *testing.T) {
	for _, tool := range []string{"docker compose", "podman-compose"} {
		t.Run(tool, func(t *testing.T) { bringInParts(t, tool == "podman-compose") })
	}
}

func bringInParts(t *testing.T, podmanCompose bool) {
	rig := startOwnAgent(t)
	app := startComposeApp(t, rig.address, podmanCompose)
	svc := ownService(t, rig.own)
	read := func(stack string, services ...string) dill.Running {
		t.Helper()
		out, err := dill.FromHost(t.Context(), ownHost{rig.own}, hostdeploy.LocalHost, dill.App{Project: app.project, Name: stack, Services: services})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	run := func(stack string, action hostdeploy.Action, from dill.Running, takeOver ...string) {
		t.Helper()
		t.Cleanup(func() { removeEngineStack(t, rig.address, stack) })
		files := map[string]string{"dill.pkl": rig.schema, "compose.pkl": strings.Replace(string(from.Result.Pkl), pkl.SchemaURI, "dill.pkl", 1)}
		variables := map[string]string{}
		for name, value := range from.Result.Values {
			variables[configvars.Prefix+name] = value
		}
		rec := applyOwn(t, svc, hostdeploy.PlanInput{Stack: store.TmpID(stack), Host: hostdeploy.LocalHost, Actor: "owner", Entrypoint: "compose.pkl", Action: action,
			Variables: variables, DeleteData: action == hostdeploy.ActionTeardown,
			Source: hostdeploy.Source{Kind: "workspace", Archive: func() (io.ReadCloser, error) {
				return hostdeploy.ArchiveFiles([]string{"compose.pkl", "dill.pkl"}, func(n string) (string, error) { return files[n], nil })
			}}}, len(takeOver) > 0)
		if !slices.Equal(rec.TakeOverVolumes, takeOver) {
			t.Fatalf("%s asks to take over %v", action, rec.TakeOverVolumes)
		}
	}
	shared := func(from dill.Running) string {
		var out []string
		for _, p := range from.Shared {
			out = append(out, p.GetKind()+" "+p.GetName()+": "+p.GetText())
		}
		return strings.Join(out, "\n")
	}

	// The stack has the project's name: the case where names could meet.
	first := read(app.project, "db", "web")
	for _, want := range []string{"network " + app.network(), "volume " + app.project + "_data"} {
		if !strings.Contains(shared(first), want) || !first.Apart() {
			t.Fatalf("missing %q in\n%s", want, shared(first))
		}
	}
	if strings.Contains(string(first.Result.Pkl), "_queue") || strings.Contains(shared(first), "_queue") {
		t.Fatal("the volume of the service left behind is in the recipe")
	}
	app.leave("db", "web")
	// Brine asks about every volume named for the stack, so about the one of the
	// service left behind too. Confirming that does nothing to it.
	run(app.project, hostdeploy.ActionUp, first, app.project+"_queue")
	app.untouched("deploy")
	members := func(stack string) map[string]string {
		list, err := rig.containers.StackContainers(t.Context(), stack)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, c := range list {
			out[c.Labels["dill.service"]] = c.ID
		}
		return out
	}
	made := members(app.project)
	if len(made) != 2 {
		t.Fatal(made)
	}
	// Both sides still reach each other by name, and see the same data.
	app.sh(app.ids["worker"], "getent hosts db && getent hosts web")
	app.sh(made["web"], "getent hosts worker && grep kept /data/shared")
	run(app.project, hostdeploy.ActionDown, first)
	app.untouched("down")
	run(app.project, hostdeploy.ActionUp, first)
	app.untouched("second deploy")

	// The rest, as another stack: the network is still shared, now with a stack.
	rest := read(app.project+"-rest", "worker")
	if !strings.Contains(shared(rest), "container ") || !strings.Contains(string(rest.Result.Pkl), app.network()) {
		t.Fatalf("%s\n%s", shared(rest), rest.Result.Pkl)
	}
	run(app.project, hostdeploy.ActionTeardown, first)
	app.untouched("teardown")
	if left := members(app.project); len(left) != 0 {
		t.Fatal(left)
	}
	app.leave("worker")
	run(app.project+"-rest", hostdeploy.ActionUp, rest)
	worker := members(app.project + "-rest")["worker"]
	if got := app.sh(worker, "cat /data/shared /queue/own"); got != "kept\nkept" {
		t.Fatal(got)
	}
	run(app.project+"-rest", hostdeploy.ActionTeardown, rest)
	for _, name := range []string{"data", "queue"} {
		if _, err := app.docker.VolumeInspect(t.Context(), app.project+"_"+name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := app.docker.NetworkInspect(t.Context(), app.network(), network.InspectOptions{}); err != nil {
		t.Fatal(err)
	}
}

// applyOwn plans and applies one request and waits for it to succeed.
func applyOwn(t *testing.T, svc *hostdeploy.Service, in hostdeploy.PlanInput, takeOver bool) *hostdeploy.Record {
	t.Helper()
	rec, err := svc.Plan(t.Context(), in)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	run, err := svc.Apply(t.Context(), hostdeploy.ApplyInput{Stack: in.Stack, RequestID: rec.RequestID, Host: in.Host, Actor: in.Actor, Variables: in.Variables, TakeOver: takeOver, SendOptions: hostdeploy.SendOptions{Confirm: store.TmpName(in.Stack)}})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	for from := 0; ; {
		p := run.Wait(ctx, from)
		if p.Done {
			if p.Result.GetOutcome() != "succeeded" {
				t.Fatalf("apply: %v", p.Result)
			}
			return rec
		}
		if ctx.Err() != nil {
			t.Fatal("the deploy did not finish")
		}
		from = p.Next
	}
}
