package hostdeploy_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"
	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
)

// pairedRig is a real agent and Dill host package on a throwaway engine, paired
// with a Brine host manager.
type pairedRig struct {
	address, kindName, hostID string
	manager                   *hosts.Manager
	secrets                   string // the host's secret files folder
}

func startPaired(t *testing.T) *pairedRig {
	address, kindName := os.Getenv("BRINE_DEPLOY_TEST_HOST"), os.Getenv("BRINE_DEPLOY_TEST_KIND")
	if address == "" {
		t.Skip("set BRINE_DEPLOY_TEST_HOST to a throwaway engine")
	}
	return startPairedOn(t, address, kindName)
}

// startPairedOn is startPaired on the engine API at address.
func startPairedOn(t *testing.T, address, kindName string) *pairedRig {
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		t.Skip("pkl is not installed")
	}
	kind, hostKind := agentapi.EngineKind_ENGINE_KIND_DOCKER, host.Docker
	if kindName == "podman" {
		kind, hostKind = agentapi.EngineKind_ENGINE_KIND_PODMAN, host.Podman
	}
	short, err := os.MkdirTemp("", "b4b")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(short) })
	socket := unixProxy(t, filepath.Join(short, "e.sock"), strings.TrimPrefix(address, "tcp://"))
	folders := map[string]string{}
	for _, name := range []string{"state", "secrets", "pkl", "snapshots"} {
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
	link, err := agentlink.OpenAgent(t.TempDir(), regexp.MustCompile(`BRINE_JOIN=(\S+)`).FindStringSubmatch(join.Command)[1], t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	local, err := engine.NewDockerEngineWithHost(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { local.Close() })
	service := &agenthost.Service{Version: "test", Engine: local, Kind: kind, Access: link.Access}
	service.EnableDeploy(&agenthost.Deploying{Deployer: opened, Snapshots: folders["snapshots"]})
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { defer close(ended); _ = link.Run(ctx, service) }()
	t.Cleanup(func() { stop(); <-ended })
	var hostID string
	for deadline := time.Now().Add(20 * time.Second); hostID == ""; time.Sleep(50 * time.Millisecond) {
		if l := manager.List(); len(l) == 1 && l[0].Connected {
			hostID = l[0].ID
		} else if time.Now().After(deadline) {
			t.Fatal("the host did not connect")
		}
	}
	return &pairedRig{address: address, kindName: kindName, hostID: hostID, manager: manager, secrets: folders["secrets"]}
}

// TestPairedHostFlow drives Brine's deploy service against a real agent and
// Dill's host package on a throwaway engine: review, apply, status, a variable
// that changed since the review, taking over a stack Brine did not deploy, and
// cancel.
//
// Set BRINE_DEPLOY_TEST_HOST to the engine's API address (tcp://127.0.0.1:2375)
// and BRINE_DEPLOY_TEST_KIND to docker or podman, and have pkl on the path. It
// deploys alpine:3.22 under stacks named b4b-<random> and removes what it made.
func TestPairedHostFlow(t *testing.T) {
	rig := startPaired(t)
	address, kindName, hostID, manager := rig.address, rig.kindName, rig.hostID, rig.manager
	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000)
	brineStack, outside, waiting := "b4b-brine-"+suffix, "b4b-out-"+suffix, "b4b-wait-"+suffix
	t.Cleanup(func() { removeStacks(t, address, brineStack, outside, waiting) })
	schema, err := os.ReadFile(filepath.Join(dillDir(t), "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	source := func(extra string) hostdeploy.Source {
		main := fmt.Sprintf("amends \"dill.pkl\"\nconfig {\n  engine = %q\n  services {\n    [\"web\"] {\n      image = \"docker.io/library/alpine:3.22\"\n      command = List(\"sleep\", read(\"env:BRINE_VAR_SECS\"))\n      %s\n    }\n  }\n}\n", kindName, extra)
		return hostdeploy.Source{Kind: "workspace", Archive: func() (io.ReadCloser, error) {
			files := map[string]string{"dill.pkl": string(schema), "main.pkl": main}
			return hostdeploy.ArchiveFiles([]string{"dill.pkl", "main.pkl"}, func(n string) (string, error) { return files[n], nil })
		}}
	}
	svc := hostdeploy.New(manager, hostdeploy.NewStore(t.TempDir()), nil)
	plan := func(stack, secs, extra string) (*hostdeploy.Record, error) {
		return svc.Plan(t.Context(), hostdeploy.PlanInput{Stack: stack, Host: hostID, Actor: "owner", Entrypoint: "main.pkl",
			Variables: map[string]string{"BRINE_VAR_SECS": secs}, Source: source(extra)})
	}
	apply := func(rec *hostdeploy.Record, secs string, takeOver bool) (hostdeploy.Progress, error) {
		run, err := svc.Apply(t.Context(), hostdeploy.ApplyInput{Stack: rec.Stack, RequestID: rec.RequestID, Host: hostID, Actor: "owner",
			Variables: map[string]string{"BRINE_VAR_SECS": secs}, TakeOver: takeOver})
		if err != nil {
			return hostdeploy.Progress{}, err
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		defer cancel()
		for from := 0; ; {
			p := run.Wait(ctx, from)
			if p.Done {
				return p, nil
			}
			if ctx.Err() != nil {
				t.Fatal("the run did not finish")
			}
			from = p.Next
		}
	}

	// A stack Brine plans first: nothing to take over.
	rec, err := plan(brineStack, "3600", "")
	if err != nil || rec.TakeOver || rec.State != hostdeploy.StateReviewed || rec.EngineID == "" {
		t.Fatalf("plan: %+v %v", rec, err)
	}
	if _, err := apply(rec, "7200", false); err == nil || err != hostdeploy.ErrVariables {
		t.Fatalf("apply with changed variables: %v", err)
	}
	p, err := apply(rec, "3600", false)
	if err != nil || p.Result.GetOutcome() != "succeeded" {
		t.Fatalf("apply: %+v %v", p, err)
	}
	got, found, err := svc.Refresh(t.Context(), brineStack, rec.RequestID, hostID)
	if err != nil || !found || got.Outcome != "succeeded" || got.Unresolved() {
		t.Fatalf("status: %+v %v %v", got, found, err)
	}
	// Reviewing again changes nothing, and is not a take-over.
	again, err := plan(brineStack, "3600", "")
	if err != nil || again.TakeOver {
		t.Fatalf("second plan: %+v %v", again, err)
	}
	// A changed variable is a new review: Dill's digest covers it.
	if _, err := apply(again, "7200", false); err != hostdeploy.ErrVariables {
		t.Fatalf("changed variable at apply: %v", err)
	}

	// A stack that was deployed outside Brine, straight through the agent.
	c, err := manager.Client(hostID)
	if err != nil {
		t.Fatal(err)
	}
	outsideRec, err := plan(outside, "3600", "")
	if err != nil {
		t.Fatal(err)
	}
	var req = *mustRequest(t, svc, outsideRec, map[string]string{"BRINE_VAR_SECS": "3600"})
	stream, err := c.Apply(t.Context(), &agentapi.ApplyRequest{RequestId: strings.Repeat("c", 26) + fmt.Sprintf("%06s", suffix)[:6], Request: &req, Digest: mustDigest(t, outsideRec)})
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := stream.Recv(); err != nil {
			break
		}
	}
	if err := svc.Discard(outside, outsideRec.RequestID); err != nil {
		t.Fatal(err)
	}
	taken, err := plan(outside, "1800", "")
	if err != nil || !taken.TakeOver {
		t.Fatalf("plan of a stack outside Brine: %+v %v", taken, err)
	}
	if _, err := apply(taken, "1800", false); !errors.Is(err, hostdeploy.ErrNeedsTakeOver) {
		t.Fatalf("apply without confirming: %v", err)
	}
	if p, err := apply(taken, "1800", true); err != nil || p.Result.GetOutcome() != "succeeded" {
		t.Fatalf("take over: %+v %v", p, err)
	}

	// A project that never becomes healthy keeps Apply running, and cancels.
	waitRec, err := plan(waiting, "3600", "healthcheck {\n        test = new ExecTest { argv { \"false\" } }\n        interval = 1.s\n        retries = 1000\n      }")
	if err != nil {
		t.Fatal(err)
	}
	run, err := svc.Apply(t.Context(), hostdeploy.ApplyInput{Stack: waiting, RequestID: waitRec.RequestID, Host: hostID, Actor: "owner", Variables: map[string]string{"BRINE_VAR_SECS": "3600"}})
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(500 * time.Millisecond) {
		r, found, err := svc.Refresh(t.Context(), waiting, waitRec.RequestID, hostID)
		if err == nil && found && r.Outcome == "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never running: %+v %v", r, err)
		}
	}
	if _, err := svc.Plan(t.Context(), hostdeploy.PlanInput{Stack: waiting, Host: hostID, Entrypoint: "main.pkl", Source: source("")}); err == nil {
		t.Fatal("a stack with a running request was planned")
	}
	if _, err := svc.Cancel(t.Context(), waiting, waitRec.RequestID); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(500 * time.Millisecond) {
		r, _, err := svc.Refresh(t.Context(), waiting, waitRec.RequestID, hostID)
		if err == nil && r.Outcome != "running" {
			if r.Outcome != "cancelled" && r.Outcome != "unknown" {
				t.Fatalf("after cancel: %+v", r)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("still running after cancel: %+v %v", r, err)
		}
	}
	_ = run
}

func mustRequest(t *testing.T, svc *hostdeploy.Service, r *hostdeploy.Record, vars map[string]string) *agentapi.DeployRequest {
	t.Helper()
	req, err := svc.Request(r, vars)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func mustDigest(t *testing.T, r *hostdeploy.Record) string {
	t.Helper()
	p, err := hostdeploy.PlanOf(r)
	if err != nil {
		t.Fatal(err)
	}
	return p.GetDigest()
}

func dillDir(t *testing.T) string {
	t.Helper()
	// Where the module cache is not available (the test runs on the engine's own
	// machine), BRINE_DEPLOY_TEST_DILL_DIR holds a copy of dill.pkl.
	if dir := os.Getenv("BRINE_DEPLOY_TEST_DILL_DIR"); dir != "" {
		return dir
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not on the path, and it finds Dill's schema")
	}
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/umayr/dill").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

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
