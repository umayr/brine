package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

func runExec(ctx context.Context, opts commandOptions, args []string) error {
	fs := flag.NewFlagSet("exec", flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	args = fs.Args()
	if len(args) < 1 {
		return usageError{"usage: dill exec <service> [command...]"}
	}
	svc := args[0]
	cmdArgs := args[1:]
	if len(cmdArgs) == 0 {
		cmdArgs = []string{"sh"}
	}

	cfg, err := loadConfig(ctx, opts)
	if err != nil {
		return err
	}
	if _, ok := cfg.Services[svc]; !ok {
		return usageError{fmt.Sprintf("unknown service %q", svc)}
	}
	sn := resolveStackNameWithOptions(cfg, opts)
	engine, err := openEngine(ctx, cfg, opts)
	if err != nil {
		return err
	}
	defer engine.Close()

	containerID, err := ownedServiceID(ctx, engine, sn, svc, cfg.Services[svc])
	if err != nil {
		return err
	}

	flags := []string{"exec", "-i"}
	if term.IsTerminal(int(os.Stdin.Fd())) {
		flags = append(flags, "-t")
	}
	execArgs := append(append(flags, containerID), cmdArgs...)
	return runEngineCLI(ctx, engine, os.Stdin, execArgs...)
}

// runEngineCLI runs the engine subprocess behind exec, top and cp. SIGINT and
// SIGTERM sent to Dill are passed on as SIGTERM, so no engine client is left
// running behind it. Work the engine already started is not undone.
func runEngineCLI(ctx context.Context, engine orchestrator.Engine, stdin io.Reader, args ...string) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	binary, args := engineCommand(engine, args...)
	c := exec.CommandContext(ctx, binary, args...)
	c.Cancel = func() error {
		// Windows cannot deliver SIGTERM.
		if err := c.Process.Signal(syscall.SIGTERM); err != nil {
			return c.Process.Kill()
		}
		return nil
	}
	c.WaitDelay = 5 * time.Second
	c.Env = engineEnvironment(engine)
	c.Stdin = stdin
	c.Stdout = os.Stdout
	c.Stderr = os.Stderr
	return c.Run()
}
