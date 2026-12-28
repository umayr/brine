package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"

	"github.com/docker/go-units"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// defaultMinFreeDisk is what up and pull leave free on the engine's data disk.
const defaultMinFreeDisk = 2 << 30

// addHostDefaultFlags registers the limits for services and jobs that set none.
func addHostDefaultFlags(fs *flag.FlagSet, opts *commandOptions) {
	fs.IntVar(&opts.defaults.MemoryPercent, "default-memory-percent", 0, "memory limit, in percent of the host's memory (5 to 95), for services and jobs that set none")
	fs.IntVar(&opts.defaults.PidsLimit, "default-pids-limit", 0, "process limit for services and jobs that set none")
	fs.Func("default-log-size", "size at which a log file rotates, such as 10m, where the recipe sets none", sizeFlag(&opts.defaults.LogMaxSize))
	fs.IntVar(&opts.defaults.LogMaxFile, "default-log-files", 0, "number of log files kept, with --default-log-size")
}

// addMinFreeDiskFlag registers the disk check of a command that pulls images.
func addMinFreeDiskFlag(fs *flag.FlagSet, opts *commandOptions) {
	opts.minFreeDisk = defaultMinFreeDisk
	fs.Func("min-free-disk", "refuse when the engine's disk has less free than this; 0 checks nothing (default 2g)", sizeFlag(&opts.minFreeDisk))
}

func sizeFlag(into *int64) func(string) error {
	return func(value string) error {
		n, err := units.RAMInBytes(value)
		if err != nil || n < 0 {
			return fmt.Errorf("%q is not a size, such as 500m or 2g", value)
		}
		*into = n
		return nil
	}
}

// giveHostDefaults puts the defaults of the flags into cfg. It reads the engine
// only when one is on.
func giveHostDefaults(ctx context.Context, opts commandOptions, engine orchestrator.Engine, cfg *config.DillConfig) (config.GivenDefaults, error) {
	var none config.GivenDefaults
	if opts.defaults == (config.HostDefaults{}) || cfg == nil {
		return none, nil
	}
	if err := opts.defaults.Validate(); err != nil {
		return none, usageError{err.Error()}
	}
	facts, err := engine.HostFacts(ctx)
	if err != nil {
		return none, fmt.Errorf("reading the engine for the host's defaults: %w", err)
	}
	given := config.ApplyHostDefaults(cfg, opts.defaults, facts.EngineLimits)
	for _, why := range given.Left {
		fmt.Fprintln(os.Stderr, "Note: "+why)
	}
	return given, nil
}

// defaultsOfHost is giveHostDefaults for a command that has no engine open yet.
// It opens none when no default is on.
func defaultsOfHost(ctx context.Context, opts commandOptions, cfg *config.DillConfig, open func(context.Context, *config.DillConfig) (orchestrator.Engine, error)) (config.GivenDefaults, error) {
	if opts.defaults == (config.HostDefaults{}) {
		return config.GivenDefaults{}, nil
	}
	engine, err := open(ctx, cfg)
	if err != nil {
		return config.GivenDefaults{}, fmt.Errorf("initialising engine: %w", err)
	}
	defer engine.Close()
	return giveHostDefaults(ctx, opts, engine, cfg)
}

// printGiven says which settings of a plan are the host's defaults.
func printGiven(w io.Writer, given config.GivenDefaults) {
	words := map[string]string{"memLimit": "memory limit", "pidsLimit": "process limit", "logging": "log files"}
	for _, group := range []struct {
		kind string
		of   map[string][]config.Given
	}{{"service", given.Services}, {"job", given.Jobs}} {
		for _, name := range slices.Sorted(maps.Keys(group.of)) {
			for _, g := range group.of[name] {
				fmt.Fprintf(w, "Host default: %s %s: %s %s\n", group.kind, name, words[g.Name], g.Value)
			}
		}
	}
}

// checkDisk refuses to write to an engine disk that is nearly full. A dry run
// only says so.
func checkDisk(ctx context.Context, opts commandOptions, engine orchestrator.Engine) error {
	if opts.minFreeDisk <= 0 {
		return nil
	}
	facts, err := engine.HostFacts(ctx)
	if err != nil {
		return fmt.Errorf("reading the engine for the disk check: %w", err)
	}
	short, unknown, text := orchestrator.DiskShort(facts.DataRoot, opts.minFreeDisk)
	switch {
	case short && !opts.DryRun:
		return errors.New(text + " " + orchestrator.DiskRemedy)
	case short || unknown:
		fmt.Fprintln(os.Stderr, "Note: "+text)
	}
	return nil
}
