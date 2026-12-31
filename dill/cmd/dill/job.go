package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
)

func runJob(ctx context.Context, o commandOptions, args []string) error {
	fs := flag.NewFlagSet("job", flag.ContinueOnError)
	addConfigFlags(fs, &o)
	retry := fs.Bool("retry", false, "start a new attempt when the last one never reached a known exit")
	addSecretsDirFlag(fs, &o)
	addHostDefaultFlags(fs, &o)
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	// The flag package stops at the job name; accept flags after it too.
	var name string
	if fs.NArg() > 0 {
		name = fs.Arg(0)
		if err := fs.Parse(fs.Args()[1:]); err != nil {
			return usageError{err.Error()}
		}
	}
	if name == "" || fs.NArg() != 0 || o.DryRun || o.secretMode() {
		return usageError{"job requires exactly one job name and ordinary execution"}
	}
	cfg, err := loadConfig(ctx, o)
	if err != nil {
		return err
	}
	if err = validateTrustedStack(o, cfg); err != nil {
		return err
	}
	if cfg.Jobs[name] == nil {
		return usageError{"unknown job"}
	}
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	if err := resolveSecretFiles(o, cfg); err != nil {
		return err
	}
	engine, err := openEngine(ctx, cfg, o)
	if err != nil {
		return err
	}
	defer engine.Close()
	stack := resolveStackNameWithOptions(cfg, o)
	held, err := lockHostState(ctx, o, engine, cfg.Engine, stack)
	if err != nil {
		return err
	}
	defer held.release()
	if err := held.noteImages(ctx, stack, cfg, false); err != nil {
		return err
	}
	if _, err := giveHostDefaults(ctx, o, engine, cfg); err != nil {
		return err
	}
	return core.RunJob(held.recordedJobs(ctx, stack), engine, stack, cfg, name, *retry)
}

// noteSchedules says, once, that this command saves nothing and runs no job at
// its time.
func noteSchedules(cfg *config.DillConfig) {
	for _, service := range cfg.Services {
		if service != nil && service.Snapshot != nil && service.Snapshot.Schedule != nil {
			fmt.Fprintln(os.Stderr, "Note: Only Brine saves data and runs jobs on a schedule.")
			return
		}
	}
	for _, job := range cfg.Jobs {
		if job != nil && job.Schedule != nil {
			fmt.Fprintln(os.Stderr, "Note: Only Brine runs jobs on a schedule.")
			return
		}
	}
}
