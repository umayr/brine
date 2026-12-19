package agenthost_test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"
	"github.com/umayr/dill/host"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosts"
)

// pairedHost is a paired host for a test: Brine's side, the agent, and Dill's
// host package on the engine at BRINE_DEPLOY_TEST_HOST.
type pairedHost struct {
	c         agentapi.HostServiceClient
	service   *agenthost.Service
	described *agentapi.DescribeResponse
	address   string
	kindName  string
	// stacks holds each stack's folder for relative bind mounts, as the agent's
	// <deploy-dir>/stacks does.
	stacks string
}

// startPairedHost pairs a host with Brine and enables deploying on it. It needs
// a throwaway engine: set BRINE_DEPLOY_TEST_HOST to its API address (such as
// tcp://127.0.0.1:2375, or a unix:// socket) and BRINE_DEPLOY_TEST_KIND to
// docker or podman, and have pkl on the path.
func startPairedHost(t *testing.T) *pairedHost {
	t.Helper()
	address, kindName := os.Getenv("BRINE_DEPLOY_TEST_HOST"), os.Getenv("BRINE_DEPLOY_TEST_KIND")
	if address == "" {
		t.Skip("set BRINE_DEPLOY_TEST_HOST to a throwaway engine")
	}
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		t.Skip("pkl is not installed")
	}
	kind, hostKind := agentapi.EngineKind_ENGINE_KIND_DOCKER, host.Docker
	if kindName == "podman" {
		kind, hostKind = agentapi.EngineKind_ENGINE_KIND_PODMAN, host.Podman
	}

	short, err := os.MkdirTemp("", "b4a")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(short) })
	// Dill talks to the engine over a unix socket, so give it one.
	socket, isUnix := strings.CutPrefix(address, "unix://")
	if !isUnix {
		socket = unixProxy(t, filepath.Join(short, "e.sock"), strings.TrimPrefix(address, "tcp://"))
	}
	folders := map[string]string{}
	for _, name := range []string{"state", "secrets", "pkl", "snapshots", "stacks"} {
		folders[name] = filepath.Join(short, name)
		if err := os.Mkdir(folders[name], 0o700); err != nil {
			t.Fatal(err)
		}
	}
	opened, err := host.Open(t.Context(), host.Options{
		Engine: hostKind, Socket: "unix://" + socket, StateDir: folders["state"], SecretsDir: folders["secrets"],
		PklPath: pkl, PklCacheDir: folders["pkl"],
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = opened.Close() })

	manager, err := hosts.Open(t.TempDir(), "image", t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	brine := httptest.NewServer(manager)
	t.Cleanup(brine.Close)
	t.Cleanup(manager.Close)
	join, err := manager.CreateJoin(t.Context(), hosts.JoinRequest{Name: "host", Access: agentapi.Access_ACCESS_DEPLOY, Engine: kind, BrineURL: brine.URL})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := agentlink.OpenAgent(t.TempDir(), regexp.MustCompile(`BRINE_JOIN=(\S+)`).FindStringSubmatch(join.Command)[1], t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	local, err := engine.NewDockerEngineWithHost(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { local.Close() })
	service := &agenthost.Service{Version: "test", Engine: local, Kind: kind, Access: agent.Access}
	service.EnableDeploy(&agenthost.Deploying{Deployer: opened, Snapshots: folders["snapshots"], BindRoot: func(stack string) (string, error) {
		dir := filepath.Join(folders["stacks"], stack)
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		return dir, nil
	}})
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { defer close(ended); _ = agent.Run(ctx, service) }()
	t.Cleanup(func() { stop(); <-ended })
	var id string
	for deadline := time.Now().Add(20 * time.Second); id == ""; time.Sleep(50 * time.Millisecond) {
		if l := manager.List(); len(l) == 1 && l[0].Connected {
			id = l[0].ID
		} else if time.Now().After(deadline) {
			t.Fatal("the host did not connect")
		}
	}
	c, err := manager.Client(id)
	if err != nil {
		t.Fatal(err)
	}

	described, err := c.Describe(t.Context(), &agentapi.DescribeRequest{})
	if err != nil || described.GetDeploy().GetApi() != host.APIVersion || described.GetEngine().GetId() == "" {
		t.Fatalf("describe: %v %v", described, err)
	}
	if want, _ := opened.Info(t.Context()); described.GetEngine().GetId() != want.EngineID {
		t.Errorf("engine ID %q, Dill says %q", described.GetEngine().GetId(), want.EngineID)
	}
	return &pairedHost{c: c, service: service, described: described, address: address, kindName: kindName, stacks: folders["stacks"]}
}

// TestPairedHostDeploys runs a deploy from Brine's side of a paired host, with
// Dill's host package on a real engine: upload, plan, apply, status, a dropped
// stream, cancel, fence and acknowledge. See startPairedHost for the engine it
// needs. The test deploys alpine:3.22 under stacks named b4a-<random> and
// removes what it made.
func TestPairedHostDeploys(t *testing.T) {
	p := startPairedHost(t)
	c, service, described, address, kindName := p.c, p.service, p.described, p.address, p.kindName

	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000)
	steady, waiting, stopping := "b4a-steady-"+suffix, "b4a-wait-"+suffix, "b4a-term-"+suffix
	t.Cleanup(func() { removeStacks(t, address, steady, waiting, stopping) })

	schema, err := os.ReadFile(filepath.Join(dillDir(t), "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	project := func(service string) []byte {
		return tarOf(t, map[string]string{
			"dill.pkl": string(schema),
			"main.pkl": fmt.Sprintf("amends \"dill.pkl\"\nconfig {\n  engine = %q\n  services {\n    [\"web\"] {\n      image = \"docker.io/library/alpine:3.22\"\n      command = List(\"sleep\", \"3600\")\n      %s\n    }\n  }\n}\n", kindName, service),
		})
	}
	recipe := func(snapshot string) *agentapi.DeployRecipe {
		return &agentapi.DeployRecipe{SnapshotId: snapshot, Entrypoint: "main.pkl"}
	}
	deploy := func(stack, snapshot string) *agentapi.DeployRequest {
		return &agentapi.DeployRequest{Action: agentapi.DeployAction_DEPLOY_ACTION_UP, Stack: stack, Recipe: recipe(snapshot)}
	}

	// A project that settles at once.
	snapshot := upload(t, c, steady, project(""))
	if again := upload(t, c, steady, project("")); again != snapshot {
		t.Errorf("the same project is a new snapshot: %s %s", snapshot, again)
	}
	planned, err := c.Plan(t.Context(), &agentapi.PlanRequest{Request: deploy(steady, snapshot)})
	if err != nil || planned.GetPlan().GetDigest() == "" {
		t.Fatalf("plan: %v %v", planned, err)
	}
	creates := 0
	for _, change := range planned.GetPlan().GetChanges() {
		if change.GetResource().GetKind() == "container" && change.GetVerb() == "create" {
			creates++
		}
	}
	if creates != 1 {
		t.Errorf("the plan creates %d containers: %v", creates, planned.GetPlan())
	}
	first := "00000000000000000000000000" + fmt.Sprintf("%06s", suffix)[:6]
	result := applyAndWait(t, c, &agentapi.ApplyRequest{RequestId: first, Request: deploy(steady, snapshot), Digest: planned.GetPlan().GetDigest()})
	if result.GetOutcome() != "succeeded" {
		t.Fatalf("apply: %v", result)
	}
	status, err := c.Status(t.Context(), &agentapi.StatusRequest{RequestId: first})
	if err != nil || status.GetAnswer().GetResult().GetOutcome() != "succeeded" || status.GetAnswer().GetResult().GetEngineId() != described.GetEngine().GetId() {
		t.Fatalf("status: %v %v", status, err)
	}
	listed, err := c.ListSnapshots(t.Context(), &agentapi.ListSnapshotsRequest{Stack: steady})
	if err != nil || len(listed.GetSnapshots()) != 1 || !listed.GetSnapshots()[0].GetCurrent() {
		t.Fatalf("snapshots: %v %v", listed, err)
	}
	if _, err := c.RemoveSnapshot(t.Context(), &agentapi.RemoveSnapshotRequest{SnapshotId: snapshot}); agentapi.ReasonOf(err) != agentapi.ReasonBusy {
		t.Errorf("removing the current snapshot: %v", err)
	}
	// A reviewed plan that changed is refused with Dill's reason, in a result.
	stale := "11111111111111111111111111" + fmt.Sprintf("%06s", suffix)[:6]
	refused := applyAndWait(t, c, &agentapi.ApplyRequest{RequestId: stale, Request: deploy(steady, snapshot), Digest: "not-the-digest"})
	if refused.GetOutcome() != "declined" || refused.GetReason() != "review_changed" {
		t.Errorf("a wrong digest: %v", refused)
	}

	// A project that never becomes healthy keeps Apply waiting.
	waits := upload(t, c, waiting, project("healthcheck {\n        test = new ExecTest { argv { \"false\" } }\n        interval = 1.s\n        retries = 1000\n      }"))
	plan, err := c.Plan(t.Context(), &agentapi.PlanRequest{Request: deploy(waiting, waits)})
	if err != nil {
		t.Fatal(err)
	}
	second := "22222222222222222222222222" + fmt.Sprintf("%06s", suffix)[:6]
	apply, drop := context.WithCancel(t.Context())
	stream, err := c.Apply(apply, &agentapi.ApplyRequest{RequestId: second, Request: deploy(waiting, waits), Digest: plan.GetPlan().GetDigest()})
	if err != nil {
		t.Fatal(err)
	}
	for started := false; !started; {
		m, err := stream.Recv()
		if err != nil {
			t.Fatalf("before the first change: %v", err)
		}
		started = m.GetEvent().GetKind() == "resource_waiting" || m.GetEvent().GetKind() == "resource_started"
	}
	// The connection for the stream is lost: the operation goes on.
	drop()
	time.Sleep(2 * time.Second)
	running, err := c.Status(t.Context(), &agentapi.StatusRequest{RequestId: second})
	if err != nil || running.GetAnswer().GetResult().GetOutcome() != "running" {
		t.Fatalf("after a dropped stream: %v %v", running, err)
	}
	cancelled, err := c.Cancel(t.Context(), &agentapi.CancelRequest{RequestId: second})
	if err != nil {
		t.Fatal(err)
	}
	outcome := cancelled.GetAnswer().GetResult().GetOutcome()
	if outcome != "cancelled" && outcome != "unknown" {
		t.Fatalf("cancel: %v", cancelled)
	}
	t.Logf("cancelled while waiting: %s", outcome)
	ack, err := c.Acknowledge(t.Context(), &agentapi.AcknowledgeRequest{RequestId: second})
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case outcome == "unknown" && (!ack.GetAnswer().GetResult().GetAcknowledged() || ack.GetAnswer().GetResult().GetOutcome() != "unknown"):
		t.Errorf("acknowledging an unknown outcome: %v", ack)
	case outcome != "unknown" && ack.GetAnswer().GetRefusal().GetReason() != "invalid_request":
		t.Errorf("acknowledging an outcome that blocks nothing: %v", ack)
	}
	// Once it has ended, Dill's record is the answer.
	if gone, err := c.Cancel(t.Context(), &agentapi.CancelRequest{RequestId: second}); err != nil || gone.GetAnswer().GetResult().GetOutcome() != outcome {
		t.Errorf("cancel of a finished request: %v %v", gone, err)
	}

	// An ID Dill has not seen can be shut out for good.
	unseen := "33333333333333333333333333" + fmt.Sprintf("%06s", suffix)[:6]
	if fenced, err := c.Fence(t.Context(), &agentapi.FenceRequest{RequestId: unseen}); err != nil || fenced.GetAnswer().GetResult().GetReason() != "fenced" {
		t.Errorf("fence: %v %v", fenced, err)
	}
	late := applyAndWait(t, c, &agentapi.ApplyRequest{RequestId: unseen, Request: deploy(steady, snapshot), Digest: planned.GetPlan().GetDigest()})
	if late.GetOutcome() != "declined" {
		t.Errorf("a fenced ID ran: %v", late)
	}

	// The agent is told to stop in the middle of a deploy: the deploy is cancelled
	// and ends with a recorded outcome, not left unknown.
	unhealthy := "healthcheck {\n        test = new ExecTest { argv { \"false\" } }\n        interval = 1.s\n        retries = 1000\n      }"
	stops := upload(t, c, stopping, project(unhealthy))
	stopPlan, err := c.Plan(t.Context(), &agentapi.PlanRequest{Request: deploy(stopping, stops)})
	if err != nil {
		t.Fatal(err)
	}
	third := "44444444444444444444444444" + fmt.Sprintf("%06s", suffix)[:6]
	termStream, err := c.Apply(t.Context(), &agentapi.ApplyRequest{RequestId: third, Request: deploy(stopping, stops), Digest: stopPlan.GetPlan().GetDigest()})
	if err != nil {
		t.Fatal(err)
	}
	for started := false; !started; {
		m, err := termStream.Recv()
		if err != nil {
			t.Fatalf("before the stop: %v", err)
		}
		started = m.GetEvent().GetKind() == "resource_waiting" || m.GetEvent().GetKind() == "resource_started"
	}
	time.Sleep(2 * time.Second)
	if !service.Shutdown(2 * time.Minute) {
		t.Error("the deploy did not end within the wait")
	}
	after, err := c.Status(t.Context(), &agentapi.StatusRequest{RequestId: third})
	if err != nil || after.GetAnswer().GetResult().GetOutcome() != "cancelled" {
		t.Errorf("after the stop: %v %v", after, err)
	}
	if _, err := c.Plan(t.Context(), &agentapi.PlanRequest{Request: deploy(steady, snapshot)}); agentapi.ReasonOf(err) != agentapi.ReasonBusy {
		t.Errorf("a plan while stopping: %v", err)
	}
	if late := fenceRefused(t, c, "55555555555555555555555555"+fmt.Sprintf("%06s", suffix)[:6]); !late {
		t.Error("reads stopped answering during the drain")
	}

}

// fenceRefused is whether Status still answers, with Dill's refusal for an ID it
// has not seen.
func fenceRefused(t *testing.T, c agentapi.HostServiceClient, id string) bool {
	t.Helper()
	status, err := c.Status(t.Context(), &agentapi.StatusRequest{RequestId: id})
	return err == nil && status.GetAnswer().GetRefusal().GetReason() == "not_found"
}

// applyAndWait runs a request to its end and returns the result it ends with.
func applyAndWait(t *testing.T, c agentapi.HostServiceClient, request *agentapi.ApplyRequest) *agentapi.DeployResult {
	t.Helper()
	stream, err := c.Apply(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	var result *agentapi.DeployResult
	for {
		m, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("apply stream: %v", err)
		}
		if m.GetRefusal() != nil {
			t.Fatalf("refused before it was recorded: %v", m.GetRefusal())
		}
		if m.GetResult() != nil {
			result = m.GetResult()
		}
	}
	if result == nil {
		t.Fatal("the stream ended without a result")
	}
	return result
}

func upload(t *testing.T, c agentapi.HostServiceClient, stack string, data []byte) string {
	t.Helper()
	sum := sha256.Sum256(data)
	stream, err := c.UploadProject(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	send := func(m *agentapi.UploadProjectRequest) {
		if err := stream.Send(m); err != nil {
			t.Fatal(err)
		}
	}
	send(&agentapi.UploadProjectRequest{Part: &agentapi.UploadProjectRequest_Begin{Begin: &agentapi.UploadBegin{Stack: stack}}})
	for rest := data; len(rest) > 0; {
		n := min(len(rest), 4096)
		send(&agentapi.UploadProjectRequest{Part: &agentapi.UploadProjectRequest_Chunk{Chunk: rest[:n]}})
		rest = rest[n:]
	}
	send(&agentapi.UploadProjectRequest{Part: &agentapi.UploadProjectRequest_End{End: &agentapi.UploadEnd{Sha256: sum[:]}}})
	response, err := stream.CloseAndRecv()
	if err != nil {
		t.Fatal(err)
	}
	return response.GetSnapshotId()
}

func tarOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var out bytes.Buffer
	w := tar.NewWriter(&out)
	for name, content := range files {
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// dillDir is the folder of the Dill module this build uses.
func dillDir(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/umayr/dill").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// unixProxy serves a unix socket that passes each connection to a TCP address.
func unixProxy(t *testing.T, socket, to string) string {
	t.Helper()
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			in, err := listener.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", to)
			if err != nil {
				in.Close()
				continue
			}
			go func() { _, _ = io.Copy(out, in); out.Close() }()
			go func() { _, _ = io.Copy(in, out); in.Close() }()
		}
	}()
	return socket
}

// removeStacks removes what the stacks of this test made and nothing else.
func removeStacks(t *testing.T, address string, stacks ...string) {
	docker, err := client.NewClientWithOpts(client.WithHost(address), client.WithAPIVersionNegotiation())
	if err != nil {
		t.Logf("cleanup: %v", err)
		return
	}
	defer docker.Close()
	ctx := context.Background()
	for _, stack := range stacks {
		match := filters.NewArgs(filters.Arg("label", "dill.stack="+stack))
		containers, _ := docker.ContainerList(ctx, container.ListOptions{All: true, Filters: match})
		for _, c := range containers {
			_ = docker.ContainerRemove(ctx, c.ID, container.RemoveOptions{Force: true, RemoveVolumes: true})
		}
		networks, _ := docker.NetworkList(ctx, network.ListOptions{Filters: match})
		for _, n := range networks {
			_ = docker.NetworkRemove(ctx, n.ID)
		}
		volumes, _ := docker.VolumeList(ctx, volume.ListOptions{Filters: match})
		for _, v := range volumes.Volumes {
			_ = docker.VolumeRemove(ctx, v.Name, true)
		}
	}
}

// TestPairedHostKeepsRelativeBinds redeploys a stack with a relative bind mount
// from a new upload. The bind resolves in the stack's own folder on the host,
// not in the upload, so its source stays the same and the container is left as
// it is.
//
// Bind sources are folders on this machine, so the engine must see them: set
// BRINE_DEPLOY_TEST_HOST to a local engine's unix:// socket (see
// startPairedHost).
func TestPairedHostKeepsRelativeBinds(t *testing.T) {
	if !strings.HasPrefix(os.Getenv("BRINE_DEPLOY_TEST_HOST"), "unix://") {
		t.Skip("set BRINE_DEPLOY_TEST_HOST to a local engine's unix:// socket")
	}
	p := startPairedHost(t)
	suffix := fmt.Sprintf("%06d", time.Now().UnixNano()%1_000_000)
	stack := "b4a-bind-" + suffix
	t.Cleanup(func() { removeStacks(t, p.address, stack) })
	schema, err := os.ReadFile(filepath.Join(dillDir(t), "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	main := fmt.Sprintf("amends \"dill.pkl\"\nconfig {\n  engine = %q\n  services {\n    [\"web\"] {\n      image = \"docker.io/library/alpine:3.22\"\n      command = List(\"sleep\", \"3600\")\n      mounts { new BindMount { source = \"./data\"; target = \"/data\" } }\n    }\n  }\n}\n", p.kindName)
	// The stack's data, which a redeploy must keep using.
	data := filepath.Join(p.stacks, stack, "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "kept"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	deploy := func(snapshot string) *agentapi.DeployRequest {
		return &agentapi.DeployRequest{Action: agentapi.DeployAction_DEPLOY_ACTION_UP, Stack: stack, Recipe: &agentapi.DeployRecipe{SnapshotId: snapshot, Entrypoint: "main.pkl"}}
	}
	up := func(snapshot, id string) *agentapi.DeployPlan {
		t.Helper()
		planned, err := p.c.Plan(t.Context(), &agentapi.PlanRequest{Request: deploy(snapshot)})
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		if result := applyAndWait(t, p.c, &agentapi.ApplyRequest{RequestId: id, Request: deploy(snapshot), Digest: planned.GetPlan().GetDigest()}); result.GetOutcome() != "succeeded" {
			t.Fatalf("apply: %v", result)
		}
		return planned.GetPlan()
	}

	first := upload(t, p.c, stack, tarOf(t, map[string]string{"dill.pkl": string(schema), "main.pkl": main}))
	up(first, "66666666666666666666666666"+suffix)
	id, sources := stackContainer(t, p.address, stack)
	if want, _ := filepath.EvalSymlinks(data); len(sources) != 1 || sources[0] != want {
		t.Fatalf("bind sources %v, want %s", sources, want)
	}

	// A new upload of the same project: a new snapshot, the same bind source.
	second := upload(t, p.c, stack, tarOf(t, map[string]string{"dill.pkl": string(schema), "main.pkl": main, "notes.txt": "a new upload"}))
	if second == first {
		t.Fatal("the new upload is the same snapshot")
	}
	plan := up(second, "77777777777777777777777777"+suffix)
	for _, change := range plan.GetChanges() {
		if change.GetResource().GetKind() == "container" && change.GetVerb() != "none" {
			t.Errorf("the redeploy changes the container: %v", change)
		}
	}
	again, sourcesAgain := stackContainer(t, p.address, stack)
	if again != id || !slices.Equal(sourcesAgain, sources) {
		t.Errorf("after the redeploy: container %s with %v, before %s with %v", again, sourcesAgain, id, sources)
	}
}

// stackContainer is the ID and bind sources of the one container of a stack.
func stackContainer(t *testing.T, address, stack string) (string, []string) {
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
