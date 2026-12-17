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
	"syscall"
	"time"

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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Printf("brine agent %s", version)
	err = agent.Run(ctx, &agenthost.Service{
		Version: version, DillVersion: dillVersion(ctx), Self: agenthost.OwnContainerID("/proc/self/mountinfo"), Access: agent.Access,
		Engine: containers, Kind: kind,
	})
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
