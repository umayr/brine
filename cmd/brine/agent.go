package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/agentlink"
)

// runAgent is "brine agent": it connects this host to a Brine server and does
// what that server asks, as far as the host allows.
func runAgent(args []string) error {
	flags := flag.NewFlagSet("brine agent", flag.ContinueOnError)
	dir := flags.String("state-dir", "/var/lib/brine-agent", "absolute private directory for this agent's key and pairing")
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
	err = agent.Run(ctx, &agenthost.Service{Version: version, Access: agent.Access})
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}
