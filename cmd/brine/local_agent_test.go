package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/umayr/dill/host"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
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
	if err := os.WriteFile(filepath.Join(bin, "pkl"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	data, secrets := t.TempDir(), filepath.Join(t.TempDir(), "secrets")
	open, closeDeploy, err := localDeployOpener(data, secrets, "docker", "unix:///synthetic/engine.sock", func(string) (string, error) { return "", nil })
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
	if _, _, err := localDeployOpener(data, secrets, "docker", "tcp://127.0.0.1:2375", func(string) (string, error) { return "", nil }); err == nil {
		t.Fatal("deploying through a TCP engine address")
	}
}

// Without a local engine socket, the agent still reads and never deploys.
func TestBrinesOwnAgentWithoutAUnixSocketOnlyReads(t *testing.T) {
	eng := hosttest.NewEngine("OWN")
	a, err := startLocalAgent(t.TempDir(), "", "docker", "tcp://127.0.0.1:2375", true, nil, eng, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	d := describe(t, a.Client())
	if d.GetAccess() != agentapi.Access_ACCESS_DEPLOY || d.GetDeploy() != nil {
		t.Fatalf("describe: %v", d)
	}
}

// Until local stacks deploy through it, Brine's own agent does not open Dill's
// host package, whose marker a dill run by hand on the host would have to
// respect: it makes no folders, and Describe says it cannot deploy.
func TestBrinesOwnAgentDoesNotOpenDillUntilAsked(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "pkl"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	data := t.TempDir()
	a, err := startLocalAgent(data, filepath.Join(data, "secrets"), "docker", "unix:///synthetic/engine.sock", false, nil, hosttest.NewEngine("OWN"), t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	time.Sleep(50 * time.Millisecond)
	d := describe(t, a.Client())
	if d.GetAccess() != agentapi.Access_ACCESS_DEPLOY || d.GetDeploy() != nil || slices.Contains(d.GetFeatures(), agentapi.Feature_FEATURE_DEPLOY) {
		t.Fatalf("describe: %v", d)
	}
	if _, err := os.Stat(filepath.Join(data, "local-agent")); !os.IsNotExist(err) {
		t.Fatalf("the agent made its folders: %v", err)
	}
}

// The agents report the Dill that deploys for them: the host package built in,
// not a dill program beside them.
func TestDillVersionIsTheBuiltInHostPackage(t *testing.T) {
	for name, tc := range map[string]struct {
		deps []*debug.Module
		want string
	}{
		"tagged":  {[]*debug.Module{{Path: "example.com/other", Version: "v9.9.9"}, {Path: dillModule, Version: "v0.26.0"}}, "v0.26.0"},
		"pseudo":  {[]*debug.Module{{Path: dillModule, Version: "v0.25.1-0.20261218151459-cdb089d5dada"}}, "v0.25.1-0.20261218151459-cdb089d5dada"},
		"replace": {[]*debug.Module{{Path: dillModule, Version: "v0.25.0", Replace: &debug.Module{Path: "../dill", Version: "(devel)"}}}, ""},
		"missing": {[]*debug.Module{{Path: "example.com/other", Version: "v1.0.0"}}, ""},
	} {
		if got := moduleVersion(&debug.BuildInfo{Deps: tc.deps}, dillModule); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// Local stacks stay on the dill program until every local feature works
// through Brine's own agent.
func TestLocalStacksUseTheDillProgram(t *testing.T) {
	if localStacksUseAgent {
		t.Fatal("the internal switch is on")
	}
}

// Validating in Brine's process uses the Pkl on Brine's path and the Pkl cache
// of Brine's own agent, which is private.
func TestLocalValidateOptions(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "pkl"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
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
	a, err := startLocalAgent(t.TempDir(), "", "docker", "unix:///synthetic/engine.sock", false, nil, hosttest.NewEngine("OWN"), t.Logf)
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
	a, err := startLocalAgent(t.TempDir(), "", "docker", "unix:///synthetic/engine.sock", false, nil, hosttest.NewEngine("OWN"), t.Logf)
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

// A local stack's relative bind mounts resolve in the folder of its files, the
// workspace or the Git folder, where the dill program resolves them.
func TestLocalBindRootIsTheStacksFiles(t *testing.T) {
	data := t.TempDir()
	st, err := store.NewFSStore(data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("files", "amends \"dill.pkl\"\n"); err != nil {
		t.Fatal(err)
	}
	repo, err := st.RepoDir("git")
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(repo, "apps", "db")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "main.pkl"), []byte("amends \"dill.pkl\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateFromGit("git", &store.GitSource{URL: "https://example.invalid/repo.git", Folder: "apps/db"}, "main.pkl"); err != nil {
		t.Fatal(err)
	}
	root := localBindRoot(st)
	for name, want := range map[string]string{"files": filepath.Join(data, "stacks", "files"), "git": folder} {
		if got, err := root(name); err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", name, got, err, want)
		}
	}
	if got, err := root("missing"); err == nil {
		t.Errorf("a stack Brine does not have: %q", got)
	}
}

// A Git folder that group or others can write, as Git makes it under umask
// 002, loses that write before Dill sees it, since Dill refuses such a bind
// root. The folders in it keep their modes, and a workspace is left alone.
func TestLocalBindRootTakesGroupWriteOffAGitFolderOnly(t *testing.T) {
	data := t.TempDir()
	st, err := store.NewFSStore(data)
	if err != nil {
		t.Fatal(err)
	}
	repo, err := st.RepoDir("git")
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(repo, "apps", "db")
	inside := filepath.Join(folder, "data")
	if err := os.MkdirAll(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "main.pkl"), []byte("amends \"dill.pkl\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateFromGit("git", &store.GitSource{URL: "https://example.invalid/repo.git", Folder: "apps/db"}, "main.pkl"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("files", "amends \"dill.pkl\"\n"); err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(data, "stacks", "files")
	for dir, mode := range map[string]os.FileMode{filepath.Join(repo, "apps"): 0o775, folder: 0o775, inside: 0o777, workspace: 0o770} {
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
	}
	root := localBindRoot(st)
	for _, name := range []string{"git", "files"} {
		if _, err := root(name); err != nil {
			t.Fatal(err)
		}
	}
	for dir, want := range map[string]os.FileMode{folder: 0o755, filepath.Join(repo, "apps"): 0o775, inside: 0o777, workspace: 0o770} {
		info, err := os.Lstat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s is %o, want %o", dir, got, want)
		}
	}
}
