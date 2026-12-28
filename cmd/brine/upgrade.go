package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/docker/docker/client"

	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/selfupgrade"
)

// upgradeEngine is the engine as an upgrade uses it. Creating it does not
// contact the engine.
func upgradeEngine(socket string) (selfupgrade.Engine, func(), error) {
	c, err := client.NewClientWithOpts(client.WithHost("unix://"+socket), client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, nil, err
	}
	return c, func() { _ = c.Close() }, nil
}

// runUpgradeHelper is "brine upgrade-helper", which an agent starts from a later
// release's image to replace itself. Its flags never change: an older agent
// writes them.
func runUpgradeHelper(args []string) error {
	flags := flag.NewFlagSet("brine "+selfupgrade.Command, flag.ContinueOnError)
	dir := flags.String("state-dir", "", "the agent's folder")
	socket := flags.String("engine-socket", "", "the engine's API socket")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *dir == "" || *socket == "" {
		return errors.New("--state-dir and --engine-socket are needed")
	}
	engine, closeEngine, err := upgradeEngine(*socket)
	if err != nil {
		return err
	}
	defer closeEngine()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return selfupgrade.Run(ctx, engine, *dir, agenthost.OwnContainerID("/proc/self/mountinfo"), log.Printf)
}
