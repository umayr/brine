package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

// infoOnly is Dill's host package as far as Describe needs it.
type infoOnly struct{ agenthost.Deployer }

func (infoOnly) Info(context.Context) (host.Info, error) {
	return host.Info{API: host.APIVersion, Engine: host.Docker, EngineID: "docker:OWN", Actions: []host.Action{host.Up}}, nil
}

func ownAgent(t *testing.T, open func(context.Context) (*agenthost.Deploying, error)) (*localAgent, *hosttest.Engine) {
	t.Helper()
	eng := hosttest.NewEngine("OWN", engine.ContainerInfo{ID: hosttest.ContainerID("web"), Name: "web", State: "running"})
	service := &agenthost.Service{Version: "test", Access: deployAccess, Engine: eng, Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER, Logf: t.Logf}
	a, err := serveLocalAgent(service, open, nil, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a, eng
}

func describe(t *testing.T, c agentapi.HostServiceClient) *agentapi.DescribeResponse {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	d, err := c.Describe(ctx, &agentapi.DescribeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func waitForDeploy(t *testing.T, c agentapi.HostServiceClient) *agentapi.DescribeResponse {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if d := describe(t, c); d.GetDeploy() != nil {
			return d
		} else if time.Now().After(deadline) {
			t.Fatalf("deploying never became available: %v", d)
		}
	}
}

// Brine's own host needs no pairing and allows deploying: running Brine is the
// host's approval.
func TestBrinesOwnAgentDeploysWithoutSetup(t *testing.T) {
	a, _ := ownAgent(t, func(context.Context) (*agenthost.Deploying, error) {
		return &agenthost.Deploying{Deployer: infoOnly{}, Snapshots: t.TempDir()}, nil
	})
	d := waitForDeploy(t, a.Client())
	if d.GetAccess() != agentapi.Access_ACCESS_DEPLOY || !slices.Contains(d.GetFeatures(), agentapi.Feature_FEATURE_DEPLOY) {
		t.Fatalf("access %v, features %v", d.GetAccess(), d.GetFeatures())
	}
	if d.GetDeploy().GetApi() != host.APIVersion || d.GetEngine().GetId() != "docker:OWN" {
		t.Fatalf("deploy %v, engine %v", d.GetDeploy(), d.GetEngine())
	}
	// A call that needs deploy access reaches the service, which answers for
	// itself: the snapshot does not exist.
	_, err := a.Client().Plan(t.Context(), &agentapi.PlanRequest{Request: &agentapi.DeployRequest{
		Action: agentapi.DeployAction_DEPLOY_ACTION_UP, Stack: "demo",
		Recipe: &agentapi.DeployRecipe{SnapshotId: "missing", Entrypoint: "compose.pkl"},
	}})
	if err == nil || agentapi.ReasonOf(err) == agentapi.ReasonAccessDenied {
		t.Fatalf("plan: %v", err)
	}
}

// While Dill's host package cannot open, for example because the engine is
// starting, the agent reads and says it cannot deploy, and keeps trying.
func TestBrinesOwnAgentReadsUntilDeployingOpens(t *testing.T) {
	var tries atomic.Int32
	opened := make(chan struct{})
	a, _ := ownAgent(t, func(context.Context) (*agenthost.Deploying, error) {
		if tries.Add(1) == 1 {
			<-opened
			return nil, errors.New("dill host: engine_unavailable")
		}
		return &agenthost.Deploying{Deployer: infoOnly{}, Snapshots: t.TempDir()}, nil
	})
	if d := describe(t, a.Client()); d.GetDeploy() != nil || slices.Contains(d.GetFeatures(), agentapi.Feature_FEATURE_DEPLOY) {
		t.Fatalf("deploying before Dill opened: %v", d)
	}
	list, err := a.Client().ListContainers(t.Context(), &agentapi.ListContainersRequest{})
	if err != nil || len(list.GetContainers()) != 1 || list.GetContainers()[0].GetName() != "web" {
		t.Fatalf("list: %v %v", list, err)
	}
	close(opened)
	waitForDeploy(t, a.Client())
	if tries.Load() != 2 {
		t.Fatalf("opened after %d tries", tries.Load())
	}
}

// Close ends the agent even while Dill's host package is still being retried,
// and the client stops working.
func TestBrinesOwnAgentCloses(t *testing.T) {
	eng := hosttest.NewEngine("OWN")
	service := &agenthost.Service{Version: "test", Access: deployAccess, Engine: eng, Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER}
	closed := false
	a, err := serveLocalAgent(service, func(ctx context.Context) (*agenthost.Deploying, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}, func() { closed = true }, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	client := a.Client()
	describe(t, client)
	done := make(chan struct{})
	go func() { a.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return")
	}
	if !closed {
		t.Fatal("Dill's host package was not closed")
	}
	if _, err := client.Describe(t.Context(), &agentapi.DescribeRequest{}); err == nil {
		t.Fatal("the agent still answers after Close")
	}
}

// Brine's own agent keeps its folders in the data directory and uses the
// secret files folder of local operations, which it leaves as it is.
func TestBrinesOwnAgentFolders(t *testing.T) {
	bin := t.TempDir()
	testutil.OK(t, os.WriteFile(filepath.Join(bin, "pkl"), []byte("#!/bin/sh\nexit 0\n"), 0o700))
	t.Setenv("PATH", bin)
	data, secrets := t.TempDir(), filepath.Join(t.TempDir(), "secrets")
	open, closeDeploy, err := localDeployOpener(data, secrets, "docker", "unix:///synthetic/engine.sock", nil)
	if err != nil || open == nil {
		t.Fatal(err)
	}
	closeDeploy()
	for _, name := range []string{"state", "pkl-cache", "snapshots"} {
		info, err := os.Stat(filepath.Join(data, "local-agent", name))
		if err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v %v", name, info, err)
		}
	}
	for _, path := range []string{secrets, filepath.Join(data, "local-agent", "secrets")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s was made: %v", path, err)
		}
	}
	// Dill's host package takes only a Unix socket.
	if _, _, err := localDeployOpener(data, secrets, "docker", "tcp://127.0.0.1:2375", nil); err == nil {
		t.Fatal("deploying through a TCP engine address")
	}
}

// Without a local engine socket, the agent still reads and never deploys.
func TestBrinesOwnAgentWithoutAUnixSocketOnlyReads(t *testing.T) {
	eng := hosttest.NewEngine("OWN")
	a, err := startLocalAgent(t.TempDir(), "", "docker", "tcp://127.0.0.1:2375", eng, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	d := describe(t, a.Client())
	if d.GetAccess() != agentapi.Access_ACCESS_DEPLOY || d.GetDeploy() != nil {
		t.Fatalf("describe: %v", d)
	}
}

// Validating in Brine's process uses the Pkl on Brine's path and the Pkl cache
// of Brine's own agent, which is private.
func TestLocalValidateOptions(t *testing.T) {
	bin := t.TempDir()
	testutil.OK(t, os.WriteFile(filepath.Join(bin, "pkl"), []byte("#!/bin/sh\nexit 0\n"), 0o700))
	t.Setenv("PATH", bin)
	data := t.TempDir()
	options, err := localValidateOptions(data)
	if err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(data, "local-agent", "pkl-cache")
	if options.PklPath != filepath.Join(bin, "pkl") || options.PklCacheDir != cache {
		t.Fatalf("options %+v", options)
	}
	if info, err := os.Stat(cache); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("cache folder: %v, %v", info, err)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := localValidateOptions(t.TempDir()); err == nil {
		t.Fatal("validating without Pkl")
	}
}

// Brine's own agent tells the hosts manager which engine it serves, so that a
// paired host on the same one can be refused.
func TestBrinesOwnAgentNamesItsEngine(t *testing.T) {
	a, err := startLocalAgent(t.TempDir(), "", "docker", "unix:///synthetic/engine.sock", hosttest.NewEngine("OWN"), t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	own, err := a.OwnEngine(t.Context())
	if err != nil || own.ID != "docker:OWN" || own.Container != a.service.Self {
		t.Fatalf("own engine %+v, %v", own, err)
	}
}

// The answer naming Brine's own engine is reused for a while; it is read
// again after that.
func TestBrinesOwnEngineIsReadAgainLater(t *testing.T) {
	a, err := startLocalAgent(t.TempDir(), "", "docker", "unix:///synthetic/engine.sock", hosttest.NewEngine("OWN"), t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	if _, err := a.OwnEngine(t.Context()); err != nil {
		t.Fatal(err)
	}
	first := a.own.Load()
	if first == nil {
		t.Fatal("not kept")
	}
	if _, err := a.OwnEngine(t.Context()); err != nil || a.own.Load() != first {
		t.Fatal("read again too soon")
	}
	a.own.Store(&cachedOwn{engine: first.engine, at: first.at.Add(-ownEngineFor)})
	if own, err := a.OwnEngine(t.Context()); err != nil || own.ID != "docker:OWN" || a.own.Load().at.Before(first.at) {
		t.Fatalf("not read again: %+v, %v", own, err)
	}
}

// ownContainer is an engine that says where Brine's container has its mounts.
type ownContainer struct {
	*hosttest.Engine
	mounts []engine.MountAttachment
}

func (o ownContainer) InspectContainer(context.Context, string) (*engine.ContainerInfo, error) {
	return &engine.ContainerInfo{Mounts: o.mounts}, nil
}

// A data folder in the container's own layer is warned about once; a mounted
// one, and one nothing can be told about, are not.
func TestWarnsOfAnUnmountedDataFolder(t *testing.T) {
	data := t.TempDir()
	mounted := []engine.MountAttachment{{Source: "/elsewhere", Destination: data}}
	other := []engine.MountAttachment{{Source: "/run/x.sock", Destination: "/run/x.sock"}}
	for name, c := range map[string]struct {
		self   string
		mounts []engine.MountAttachment
		warned int
	}{
		"own layer":           {"me", other, 1},
		"mounted":             {"me", mounted, 0},
		"mounts not reported": {"me", nil, 0},
		"not in a container":  {"", other, 0},
	} {
		t.Run(name, func(t *testing.T) {
			was := ownContainerID
			t.Cleanup(func() { ownContainerID = was })
			ownContainerID = func() string { return c.self }
			var mu sync.Mutex
			warned := 0
			a, err := startLocalAgent(data, "", "docker", "tcp://127.0.0.1:2375", ownContainer{hosttest.NewEngine("OWN"), c.mounts}, func(format string, args ...any) {
				mu.Lock()
				defer mu.Unlock()
				if strings.Contains(format, "not on a mount") {
					warned++
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			a.Close()
			if warned != c.warned {
				t.Fatalf("warned %d times, want %d", warned, c.warned)
			}
		})
	}
}

// Without a Pkl that runs, the pages say so and not only that the agent cannot.
func TestBrinesOwnAgentWithoutPklSaysSo(t *testing.T) {
	t.Setenv("DILL_PKL_PATH", "")
	t.Setenv("PATH", t.TempDir())
	a, err := startLocalAgent(t.TempDir(), "", "docker", "unix:///synthetic/engine.sock", hosttest.NewEngine("OWN"), t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	if a.deployOff != localDeploysNeedPkl {
		t.Fatalf("says %q", a.deployOff)
	}
}
