package main

import (
	"context"
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"sync"

	"golang.org/x/sync/errgroup"
	"golang.org/x/term"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/log"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

func runPull(ctx context.Context, opts commandOptions, args []string) error {
	fs := flag.NewFlagSet("pull", flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	addActionFlags(fs, &opts)
	addMinFreeDiskFlag(fs, &opts)
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if err := ensureNoArgs(fs.Args(), "pull"); err != nil {
		return err
	}
	cfg, err := loadConfig(ctx, opts)
	if err != nil {
		return err
	}

	if hasSecretGrants(cfg) && !opts.acceptsSecretFiles() {
		return config.ErrSecretUnavailable
	}

	engine, err := openEngine(ctx, cfg, opts)
	if err != nil {
		return fmt.Errorf("initialising engine: %w", err)
	}
	defer engine.Close()
	if opts.DryRun { // nothing is written, so the disk is not asked
		return printPullPlan(opts, cfg)
	}
	if err := checkDisk(ctx, opts, engine); err != nil {
		return err
	}

	isTTY := term.IsTerminal(int(os.Stdout.Fd()))
	if opts.Quiet {
		isTTY = false
	}
	var pullMu sync.Mutex
	mkSink := newMakePullSink(isTTY, &pullMu)

	g, gctx := errgroup.WithContext(ctx)
	for name, svc := range cfg.Services {
		if svc.PullPolicy == "never" {
			logger.Debug("skipping pull (pullPolicy=never)", "service", name)
			continue
		}
		g.Go(func() error {
			sink := mkSink(name)
			sink.Begin()
			err := engine.PullImage(gctx, svc.Image, orchestrator.PullOptions{Platform: svc.Platform}, sink)
			sink.Done()
			if err != nil {
				return fmt.Errorf("service %q: %w", name, err)
			}
			return nil
		})
	}
	return g.Wait()
}

// printPullPlan names the image each service would pull, in service order.
func printPullPlan(opts commandOptions, cfg *config.DillConfig) error {
	if opts.Quiet {
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Services)) {
		svc := cfg.Services[name]
		if svc.PullPolicy == "never" {
			continue
		}
		if _, err := fmt.Fprintf(opts.output(), "would pull %s for %s\n", svc.Image, name); err != nil {
			return err
		}
	}
	return nil
}
