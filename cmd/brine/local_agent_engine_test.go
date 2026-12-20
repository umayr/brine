package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
)

// ownHost reaches Brine's own agent under one ID, as B5c will.
type ownHost struct{ agent *localAgent }

func (h ownHost) Client(id string) (agentapi.HostServiceClient, error) {
	if id != "local" {
		return nil, fmt.Errorf("no host %q", id)
	}
	return h.agent.Client(), nil
}

// ownService is the deploy service of Brine's own host, with a process
// quarantine that admits everything: the data directory of the test has no
// record, and a service without the check refuses every local action.
func ownService(t *testing.T, own *localAgent) *hostdeploy.Service {
	t.Helper()
	svc := hostdeploy.New(ownHost{own}, hostdeploy.NewStore(t.TempDir()), nil)
	svc.Quarantine = func(string) error { return nil }
	return svc
}

// ownAgentRig is Brine's own agent on a throwaway engine, started the way Brine
// starts it.
type ownAgentRig struct {
	own        *localAgent
	containers *engine.DockerEngine
	described  *agentapi.DescribeResponse
	address    string
	kind       string
	schema     string
	// data is Brine's data directory: a stack's relative bind mounts resolve in
	// local-agent/stacks/<stack> below it.
	data string
}

// startOwnAgent needs BRINE_DEPLOY_TEST_HOST set to a throwaway engine's local
// socket (unix:///path), BRINE_DEPLOY_TEST_KIND set to docker or podman, and pkl
// on the path. The engine must see this machine's temporary folder at the same
// path, as it must see Brine's data directory.
func startOwnAgent(t *testing.T) *ownAgentRig {
	t.Helper()
	address, kind := os.Getenv("BRINE_DEPLOY_TEST_HOST"), os.Getenv("BRINE_DEPLOY_TEST_KIND")
	if !strings.HasPrefix(address, "unix://") {
		t.Skip("set BRINE_DEPLOY_TEST_HOST to a throwaway engine's unix:// socket")
	}
	if kind != "podman" {
		kind = "docker"
	}
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl is not installed")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not on the path, and it finds Dill's schema")
	}
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", dillModule).Output()
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(out)), "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	containers, err := engine.NewDockerEngineWithHost(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { containers.Close() })
	// Unix socket paths are short; the default temporary folder may not be.
	data, err := os.MkdirTemp("", "b5a")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(data) })
	// Dill leaves a state marker volume on the engine that names the agent's state
	// folder, and refuses later changes on that engine while markers name several
	// folders. Registered before the agent's Close, this runs after it.
	t.Cleanup(func() { removeStateMarkers(t, address, filepath.Join(data, "local-agent", "state")) })
	own, err := startLocalAgent(data, filepath.Join(data, "secrets"), kind, address, containers, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(own.Close)
	d := waitForDeploy(t, own.Client())
	if d.GetEngine().GetId() == "" || !strings.HasPrefix(d.GetEngine().GetId(), kind+":") {
		t.Fatalf("engine %v", d.GetEngine())
	}
	return &ownAgentRig{own: own, containers: containers, described: d, address: address, kind: kind, schema: string(schema), data: data}
}

// TestBrinesOwnAgentPlansOnARealEngine starts Brine's own agent the way Brine
// does and has it upload and plan a synthetic stack. Nothing is applied, so the
// engine is not changed. See startOwnAgent for the engine it needs.
func TestBrinesOwnAgentPlansOnARealEngine(t *testing.T) {
	rig := startOwnAgent(t)
	own, containers, d, kind, schema := rig.own, rig.containers, rig.described, rig.kind, rig.schema

	stack := fmt.Sprintf("b5a-%d", time.Now().UnixNano()%1_000_000)
	main := fmt.Sprintf("amends \"dill.pkl\"\nconfig {\n  engine = %q\n  services {\n    [\"web\"] {\n      image = \"docker.io/library/alpine:3.22\"\n      command = List(\"sleep\", \"3600\")\n    }\n  }\n}\n", kind)
	files := map[string]string{"dill.pkl": string(schema), "main.pkl": main}
	svc := ownService(t, own)
	rec, err := svc.Plan(t.Context(), hostdeploy.PlanInput{Stack: stack, Host: "local", Actor: "owner", Entrypoint: "main.pkl",
		Source: hostdeploy.Source{Kind: "workspace", Archive: func() (io.ReadCloser, error) {
			return hostdeploy.ArchiveFiles([]string{"dill.pkl", "main.pkl"}, func(n string) (string, error) { return files[n], nil })
		}}})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := hostdeploy.PlanOf(rec)
	if err != nil || rec.TakeOver || rec.EngineID != d.GetEngine().GetId() {
		t.Fatalf("record %+v: %v", rec, err)
	}
	created := false
	for _, ch := range plan.GetChanges() {
		created = created || ch.GetVerb() == "create"
	}
	if !created {
		t.Fatalf("plan creates nothing: %v", plan)
	}
	if list, err := containers.ListContainers(t.Context()); err == nil {
		for _, c := range list {
			if strings.Contains(c.Name, stack) {
				t.Fatalf("planning made container %s", c.Name)
			}
		}
	}
}

// TestBrinesOwnAgentKeepsRelativeBinds deploys a stack with a relative bind
// mount through Brine's own agent, then deploys it again from a new upload. The
// bind resolves in the stack's folder in the data directory, not in the
// upload: the source stays the same and the container is left as it is. The
// test removes what it made. See startOwnAgent for the engine it needs.
func TestBrinesOwnAgentKeepsRelativeBinds(t *testing.T) {
	rig := startOwnAgent(t)
	stack := fmt.Sprintf("b5a-bind-%d", time.Now().UnixNano()%1_000_000)
	t.Cleanup(func() { removeEngineStack(t, rig.address, stack) })
	root := filepath.Join(rig.data, "local-agent", "stacks", stack)
	main := fmt.Sprintf("amends \"dill.pkl\"\nconfig {\n  engine = %q\n  services {\n    [\"web\"] {\n      image = \"docker.io/library/alpine:3.22\"\n      command = List(\"sleep\", \"3600\")\n      mounts { new BindMount { source = \"./data\"; target = \"/data\" }; new BindMount { source = \"./app.conf\"; target = \"/app.conf\" } }\n    }\n  }\n}\n", rig.kind)
	svc := ownService(t, rig.own)
	deploy := func(files map[string]string) *agentapi.DeployPlan {
		t.Helper()
		names := slices.Sorted(maps.Keys(files))
		rec, err := svc.Plan(t.Context(), hostdeploy.PlanInput{Stack: stack, Host: hostdeploy.LocalHost, Actor: "owner", Entrypoint: "main.pkl",
			Source: hostdeploy.Source{Kind: "workspace", Archive: func() (io.ReadCloser, error) {
				return hostdeploy.ArchiveFiles(names, func(n string) (string, error) { return files[n], nil })
			}}})
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		plan, err := hostdeploy.PlanOf(rec)
		if err != nil {
			t.Fatal(err)
		}
		run, err := svc.Apply(t.Context(), hostdeploy.ApplyInput{Stack: stack, RequestID: rec.RequestID, Host: hostdeploy.LocalHost, Actor: "owner"})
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
				return plan
			}
			if ctx.Err() != nil {
				t.Fatal("the deploy did not finish")
			}
			from = p.Next
		}
	}

	deploy(map[string]string{"dill.pkl": rig.schema, "main.pkl": main, "app.conf": "one\n"})
	id, sources := engineStackContainer(t, rig.address, stack)
	wantData, _ := filepath.EvalSymlinks(filepath.Join(root, "data"))
	wantConf, _ := filepath.EvalSymlinks(filepath.Join(root, "app.conf"))
	slices.Sort(sources)
	if want := []string{wantConf, wantData}; !slices.Equal(sources, want) {
		t.Fatalf("bind sources %v, want %v", sources, want)
	}
	if got, err := os.ReadFile(filepath.Join(root, "app.conf")); err != nil || string(got) != "one\n" {
		t.Fatalf("the bound file was not shipped: %q %v", got, err)
	}
	// A new upload of the same project: the same bind sources, nothing to change.
	plan := deploy(map[string]string{"dill.pkl": rig.schema, "main.pkl": main, "app.conf": "one\n", "notes.txt": "a new upload"})
	for _, change := range plan.GetChanges() {
		if change.GetResource().GetKind() == "container" && change.GetVerb() != "none" {
			t.Errorf("the redeploy changes the container: %v", change)
		}
	}
	again, sourcesAgain := engineStackContainer(t, rig.address, stack)
	slices.Sort(sourcesAgain)
	if again != id || !slices.Equal(sourcesAgain, sources) {
		t.Errorf("after the redeploy: container %s with %v, before %s with %v", again, sourcesAgain, id, sources)
	}
	// An edited bound file is shipped again, and the plan says so.
	plan = deploy(map[string]string{"dill.pkl": rig.schema, "main.pkl": main, "app.conf": "two\n"})
	updated := false
	for _, change := range plan.GetChanges() {
		if change.GetResource().GetKind() == "file" && change.GetVerb() == "update" {
			updated = true
		}
	}
	if got, err := os.ReadFile(filepath.Join(root, "app.conf")); err != nil || string(got) != "two\n" || !updated {
		t.Errorf("the edited file: %q %v, plan updates it: %v (%v)", got, err, updated, plan.GetChanges())
	}
}

// engineStackContainer is the ID and bind sources of the one container of a stack.
func engineStackContainer(t *testing.T, address, stack string) (string, []string) {
	t.Helper()
	docker, err := client.NewClientWithOpts(client.WithHost(address), client.WithAPIVersionNegotiation())
	if err != nil {
		t.Fatal(err)
	}
	defer docker.Close()
	list, err := docker.ContainerList(t.Context(), container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("label", "dill.stack="+stack))})
	if err != nil || len(list) != 1 {
		t.Fatalf("containers of %s: %v %v", stack, list, err)
	}
	var sources []string
	for _, m := range list[0].Mounts {
		if m.Type == "bind" {
			sources = append(sources, m.Source)
		}
	}
	return list[0].ID, sources
}

// removeEngineStack removes the containers and networks of a test's stack, and
// nothing else.
func removeEngineStack(t *testing.T, address, stack string) {
	docker, err := client.NewClientWithOpts(client.WithHost(address), client.WithAPIVersionNegotiation())
	if err != nil {
		t.Logf("cleanup: %v", err)
		return
	}
	defer docker.Close()
	ctx := context.Background()
	match := filters.NewArgs(filters.Arg("label", "dill.stack="+stack))
	containers, _ := docker.ContainerList(ctx, container.ListOptions{All: true, Filters: match})
	for _, c := range containers {
		_ = docker.ContainerRemove(ctx, c.ID, container.RemoveOptions{Force: true})
	}
	networks, _ := docker.NetworkList(ctx, network.ListOptions{Filters: match})
	for _, n := range networks {
		_ = docker.NetworkRemove(ctx, n.ID)
	}
}

// removeStateMarkers removes the state marker volumes whose dill.state-dir label
// is exactly the test's own state folder, and no other volume, then fails the
// test if one of them is still there.
func removeStateMarkers(t *testing.T, address, stateDir string) {
	dirs := []string{stateDir}
	if resolved, err := filepath.EvalSymlinks(stateDir); err == nil && resolved != stateDir {
		dirs = append(dirs, resolved)
	}
	docker, err := client.NewClientWithOpts(client.WithHost(address), client.WithAPIVersionNegotiation())
	if err != nil {
		t.Errorf("cleanup: %v", err)
		return
	}
	defer docker.Close()
	ctx := context.Background()
	markers := func(dir string) []string {
		match := filters.NewArgs(filters.Arg("label", "dill.state-marker=1"), filters.Arg("label", "dill.state-dir="+dir))
		list, err := docker.VolumeList(ctx, volume.ListOptions{Filters: match})
		if err != nil {
			t.Errorf("cleanup: listing state markers: %v", err)
			return nil
		}
		var names []string
		for _, v := range list.Volumes {
			// The filter matched the label; check it again so that nothing else is removed.
			if v.Labels["dill.state-dir"] == dir {
				names = append(names, v.Name)
			}
		}
		return names
	}
	for _, dir := range dirs {
		for _, name := range markers(dir) {
			if err := docker.VolumeRemove(ctx, name, false); err != nil {
				t.Errorf("cleanup: removing state marker %s: %v", name, err)
			}
		}
		if left := markers(dir); len(left) != 0 {
			t.Errorf("state markers for %s were left on the engine: %v", dir, left)
		}
	}
}
