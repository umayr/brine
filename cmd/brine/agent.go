package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/engine"
)

// keepImages is how many replaced images Dill keeps for each service, to go
// back to: --keep-images of "brine agent" for a paired host, and of brine for
// its own agent.
var keepImages = 2

const keepImagesUsage = "how many replaced images to keep for each service, so that an earlier version can be deployed again. 0 keeps none; those already kept stay until a teardown"

// runAgent is "brine agent": it connects this host to a Brine server and does
// what that server asks, as far as the host allows.
func runAgent(args []string) error {
	flags := flag.NewFlagSet("brine agent", flag.ContinueOnError)
	dir := flags.String("state-dir", "/var/lib/brine-agent", "absolute private directory for this agent's key and pairing")
	engineName := flags.String("engine", "docker", "container engine on this host: docker or podman")
	socket := flags.String("engine-socket", "", "absolute path of the engine's API socket (default: the engine's usual path)")
	deployDir := flags.String("deploy-dir", "", "absolute directory for deploying: Dill's state, secret files and uploaded projects. Mount it at the same path inside the agent's container and on the host (default: deploy inside --state-dir)")
	allowConsole := flags.Bool("allow-console", false, "let Brine open a shell in containers labelled io.brine.console=allowed that Dill does not manage (Docker only, needs deploy access). Off by default")
	helperSocket := flags.String("host-helper-socket", "", "absolute path of brine-host-helper's socket, to run the host commands that snapshot blocks name (default: none is run)")
	pklName := flags.String("pkl", "pkl", "the Pkl program Dill evaluates projects with")
	shutdownWait := flags.Duration("shutdown-wait", 3*time.Minute, "how long to wait for running deploys after SIGTERM before exiting. The engine's stop timeout must be longer")
	flags.IntVar(&keepImages, "keep-images", keepImages, keepImagesUsage)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if !filepath.IsAbs(*dir) {
		return errors.New("--state-dir must be an absolute path")
	}
	if keepImages < 0 {
		return errors.New("--keep-images must be 0 or more")
	}
	if *helperSocket != "" && !filepath.IsAbs(*helperSocket) {
		return errors.New("--host-helper-socket must be an absolute path")
	}
	kind, path := agentapi.EngineKind_ENGINE_KIND_DOCKER, "/var/run/docker.sock"
	switch *engineName {
	case "docker":
	case "podman":
		kind, path = agentapi.EngineKind_ENGINE_KIND_PODMAN, "/run/podman/podman.sock"
	default:
		return fmt.Errorf("--engine must be docker or podman, not %q", *engineName)
	}
	if *allowConsole && kind != agentapi.EngineKind_ENGINE_KIND_DOCKER {
		return errors.New("--allow-console is for Docker only")
	}
	if *socket != "" {
		path = *socket
	}
	if !filepath.IsAbs(path) {
		return errors.New("--engine-socket must be an absolute path")
	}
	// Creating the client does not contact the engine, which may be down.
	containers, err := engine.NewDockerEngineWithHost("unix://" + path)
	if err != nil {
		return err
	}
	defer containers.Close()
	code := os.Getenv(agentlink.JoinVariable)
	// Programs the agent starts must not get the code.
	if err := os.Unsetenv(agentlink.JoinVariable); err != nil {
		return err
	}
	agent, err := agentlink.OpenAgent(*dir, code, log.Printf)
	if err != nil {
		return err
	}
	// The first signal starts a drain, during which the agent stays connected so
	// that Brine can read how a running deploy ended. A second one ends it.
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	log.Printf("brine agent %s", version)
	service := &agenthost.Service{
		Version: version, DillVersion: dillLibraryVersion(), Self: agenthost.OwnContainerID("/proc/self/mountinfo"), Access: agent.Access,
		Engine: containers, Kind: kind, Logf: log.Printf, AllowConsole: *allowConsole,
	}
	if *deployDir == "" {
		*deployDir = filepath.Join(*dir, "deploy")
	}
	open, closeDeploy, err := deployOpener(*deployDir, "", *pklName, *engineName, path, pairedBindRoot(*deployDir), true, agenthost.NewHostCommands(*helperSocket, log.Printf))
	if err != nil {
		// An agent that cannot deploy can still read.
		log.Printf("deploying is off: %v", err)
	} else {
		defer closeDeploy()
		go agenthost.KeepOpen(ctx, service, open, log.Printf)
	}
	go func() {
		select {
		case <-signals:
		case <-ctx.Done():
			return
		}
		log.Printf("stopping: waiting up to %s for running deploys; send the signal again to stop now", *shutdownWait)
		drained := make(chan bool, 1)
		go func() { drained <- service.Shutdown(*shutdownWait) }()
		select {
		case ended := <-drained:
			if !ended {
				log.Printf("a deploy was still running; Dill records its outcome")
			}
		case <-signals:
		}
		stop()
	}()
	err = agent.Run(ctx, service)
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

var dillVersionPattern = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+[0-9A-Za-z.+-]{0,64}$`)

// dillModule is Dill's Go module, whose host package deploys.
const dillModule = "github.com/umayr/dill"

// dillLibraryVersion is the version of Dill's host package built into this
// binary, which is what deploys, or "" if unknown. A dill program beside it may
// be another version; it does not deploy for an agent.
func dillLibraryVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	return moduleVersion(info, dillModule)
}

func moduleVersion(info *debug.BuildInfo, path string) string {
	for _, dep := range info.Deps {
		if dep.Path != path {
			continue
		}
		if dep.Replace != nil {
			dep = dep.Replace
		}
		if dillVersionPattern.MatchString(dep.Version) {
			return dep.Version
		}
		return ""
	}
	return ""
}

// pairedBindRoot is where a paired host's stack keeps what its relative bind
// mounts name: a folder of its own inside the deploy directory, so that it is
// the same from one upload to the next and the container keeps its data. Only
// the agent's own configuration chooses it. The folder is private to the agent's
// user, as Dill requires; Docker or Podman reaches it through the deploy
// directory's mount.
func pairedBindRoot(deployDir string) func(string) (string, error) {
	return func(stack string) (string, error) {
		if stack == "" || stack == "." || stack == ".." || stack != filepath.Base(stack) || strings.ContainsAny(stack, "/\\\x00") {
			return "", errors.New("the stack name is not usable as a folder name")
		}
		stacks := filepath.Join(deployDir, "stacks")
		root := filepath.Join(stacks, stack)
		for _, dir := range []string{stacks, root} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return "", err
			}
			if info, err := os.Lstat(dir); err != nil || !info.IsDir() || info.Mode().Perm()&0o022 != 0 {
				return "", errors.New("the folder for the stack's bind mounts is not a private folder")
			}
		}
		return root, nil
	}
}

// deployOpener says how to open Dill's host package for this engine. The
// folders it needs are made here; the engine must see the secret files and the
// uploaded projects at the paths the agent sees them at. secrets is the secret
// files folder, which is made inside dir when empty; one that is given is left
// as it is, since others may write it too. bindRoot is the folder a stack's
// relative bind mounts resolve against; nil leaves them in the uploaded copy.
// ship has Dill put the project's bound files into that folder on each up, for a
// folder that is the agent's own rather than the stack's project folder.
// commands runs the host commands of snapshot blocks; nil runs none.
func deployOpener(dir, secrets, pkl, engineName, socket string, bindRoot func(string) (string, error), ship bool, commands host.SnapshotRunner) (open func(context.Context) (*agenthost.Deploying, error), closeAll func(), err error) {
	if !filepath.IsAbs(dir) {
		return nil, nil, errors.New("--deploy-dir must be an absolute path")
	}
	if secrets != "" && (!filepath.IsAbs(secrets) || filepath.Clean(secrets) != secrets) {
		return nil, nil, errors.New("the secret files folder must be a clean absolute path")
	}
	pklPath, err := exec.LookPath(pkl)
	if err != nil {
		return nil, nil, fmt.Errorf("--pkl: %w", err)
	}
	if pklPath, err = filepath.Abs(pklPath); err != nil {
		return nil, nil, err
	}
	folders := map[string]string{"secrets": secrets}
	for _, name := range []string{"state", "secrets", "pkl-cache", "snapshots"} {
		if folders[name] != "" {
			continue
		}
		folders[name] = filepath.Join(dir, name)
		if err := os.MkdirAll(folders[name], 0o700); err != nil {
			return nil, nil, err
		}
		// A container engine that creates a folder for a mount leaves it open.
		if err := os.Chmod(folders[name], 0o700); err != nil {
			return nil, nil, err
		}
	}
	kind := host.Docker
	if engineName == "podman" {
		kind = host.Podman
	}
	var mu sync.Mutex
	var opened *host.Host
	open = func(ctx context.Context) (*agenthost.Deploying, error) {
		h, err := host.Open(ctx, host.Options{
			Engine: kind, Socket: "unix://" + socket, StateDir: folders["state"], SecretsDir: folders["secrets"],
			PklPath: pklPath, PklCacheDir: folders["pkl-cache"], KeepImages: keepImages, Snapshots: commands,
		})
		if err != nil {
			return nil, err
		}
		mu.Lock()
		opened = h
		mu.Unlock()
		return &agenthost.Deploying{Deployer: h, Snapshots: folders["snapshots"], BindRoot: bindRoot, ShipBinds: ship}, nil
	}
	return open, func() {
		mu.Lock()
		defer mu.Unlock()
		if opened != nil {
			_ = opened.Close()
		}
	}, nil
}
