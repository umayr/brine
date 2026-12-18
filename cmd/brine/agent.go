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
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/umayr/dill/host"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/engine"
)

// runAgent is "brine agent": it connects this host to a Brine server and does
// what that server asks, as far as the host allows.
func runAgent(args []string) error {
	flags := flag.NewFlagSet("brine agent", flag.ContinueOnError)
	dir := flags.String("state-dir", "/var/lib/brine-agent", "absolute private directory for this agent's key and pairing")
	engineName := flags.String("engine", "docker", "container engine on this host: docker or podman")
	socket := flags.String("engine-socket", "", "absolute path of the engine's API socket (default: the engine's usual path)")
	deployDir := flags.String("deploy-dir", "", "absolute directory for deploying: Dill's state, secret files and uploaded projects. Mount it at the same path inside the agent's container and on the host (default: deploy inside --state-dir)")
	pklName := flags.String("pkl", "pkl", "the Pkl program Dill evaluates projects with")
	shutdownWait := flags.Duration("shutdown-wait", 3*time.Minute, "how long to wait for running deploys after SIGTERM before exiting. The engine's stop timeout must be longer")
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
	kind, path := agentapi.EngineKind_ENGINE_KIND_DOCKER, "/var/run/docker.sock"
	switch *engineName {
	case "docker":
	case "podman":
		kind, path = agentapi.EngineKind_ENGINE_KIND_PODMAN, "/run/podman/podman.sock"
	default:
		return fmt.Errorf("--engine must be docker or podman, not %q", *engineName)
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
		Version: version, DillVersion: dillVersion(ctx), Self: agenthost.OwnContainerID("/proc/self/mountinfo"), Access: agent.Access,
		Engine: containers, Kind: kind, Logf: log.Printf,
	}
	if *deployDir == "" {
		*deployDir = filepath.Join(*dir, "deploy")
	}
	open, closeDeploy, err := deployOpener(*deployDir, *pklName, *engineName, path)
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

// dillVersion is what the dill beside the agent says it is, or "" if unknown.
func dillVersion(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "dill", "version").Output()
	if v := strings.TrimSpace(string(out)); err == nil && dillVersionPattern.MatchString(v) {
		return v
	}
	return ""
}

// deployOpener says how to open Dill's host package for this engine. The
// folders it needs are made here; the engine must see the secret files and the
// uploaded projects at the paths the agent sees them at.
func deployOpener(dir, pkl, engineName, socket string) (open func(context.Context) (*agenthost.Deploying, error), closeAll func(), err error) {
	if !filepath.IsAbs(dir) {
		return nil, nil, errors.New("--deploy-dir must be an absolute path")
	}
	pklPath, err := exec.LookPath(pkl)
	if err != nil {
		return nil, nil, fmt.Errorf("--pkl: %w", err)
	}
	if pklPath, err = filepath.Abs(pklPath); err != nil {
		return nil, nil, err
	}
	folders := map[string]string{}
	for _, name := range []string{"state", "secrets", "pkl-cache", "snapshots"} {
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
			PklPath: pklPath, PklCacheDir: folders["pkl-cache"],
		})
		if err != nil {
			return nil, err
		}
		mu.Lock()
		opened = h
		mu.Unlock()
		return &agenthost.Deploying{Deployer: h, Snapshots: folders["snapshots"]}, nil
	}
	return open, func() {
		mu.Lock()
		defer mu.Unlock()
		if opened != nil {
			_ = opened.Close()
		}
	}, nil
}
