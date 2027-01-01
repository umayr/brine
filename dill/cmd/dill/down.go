package main

import (
	"context"
	"flag"
	"fmt"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	logger "github.com/umayr/brine/dill/internal/log"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

func runDown(ctx context.Context, opts commandOptions, args []string) error {
	fs := flag.NewFlagSet("down", flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	addActionFlags(fs, &opts)
	addHostDefaultFlags(fs, &opts)
	addStopFlag(fs, &opts)
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	args = fs.Args()

	st, err := resolveLabelStack(ctx, opts)
	if err != nil {
		return err
	}
	if len(args) > 0 {
		if err := st.requireConfig("down"); err != nil {
			return err
		}
		if _, err := selectServices(st.Config.Services, args, false); err != nil {
			return err
		}
	}
	if err := config.CheckNamespaceSelection(st.Config, args); err != nil {
		return err
	}
	// Only a down hook's job reads secret files here, so only then are they
	// needed.
	if !opts.DryRun && opts.acceptsSecretFiles() && downHooksReadSecrets(st.Config, args) {
		if err := resolveSecretFiles(opts, st.Config); err != nil {
			return err
		}
	} else {
		opts.nameSecretFiles(st.Config)
	}
	sn := st.Name
	engine, err := st.open(ctx, opts)
	if err != nil {
		return err
	}
	defer engine.Close()

	held, err := lockHostState(ctx, opts, engine, st.Engine, sn)
	if err != nil {
		return err
	}
	defer held.release()
	if _, err := giveHostDefaults(ctx, opts, engine, st.Config); err != nil {
		return err
	}
	ctx = held.recordedJobs(ctx, sn)

	// Named services leave the rest of the stack, and the jobs' records.
	removal, err := core.ReviewRemoval(ctx, engine, core.RemovalRequest{Action: core.RemovalDown, Stack: sn, Config: st.Config, Services: args})
	if err != nil {
		return err
	}
	if !opts.DryRun {
		if err := askBeforeStop(ctx, opts, engine, sn, st.Config, removalIDs(removal)); err != nil {
			return err
		}
		removal.Stopping = func(ctx context.Context) error {
			return beforeStop(ctx, opts, engine, sn, st.Config, removalIDs(removal))
		}
		err := removal.Run(ctx, engine, engine, &printedRemoval{opts: opts, stack: sn})
		if len(args) == 0 {
			reportKeptNetworks(ctx, opts, engine, sn)
		}
		return err
	}
	for _, resource := range removal.Intent.Resources {
		if len(args) > 0 {
			fmt.Fprintf(opts.output(), "would stop and remove %s\n", resource.Service)
		} else {
			fmt.Fprintf(opts.output(), "would remove %s\n", resource.Name)
		}
	}
	for _, job := range removal.Jobs {
		fmt.Fprintf(opts.output(), "would remove %s\n", job.Name)
	}
	if len(args) > 0 {
		return nil
	}
	networks, err := orchestrator.StackNetworks(ctx, engine, sn)
	if err != nil {
		return fmt.Errorf("listing networks: %w", err)
	}
	for _, name := range networks {
		fmt.Fprintf(opts.output(), "would keep network %s\n", name)
	}
	return nil
}

// removalIDs are the containers of the services that a removal reviewed.
func removalIDs(r *core.StackRemoval) []string {
	var ids []string
	for _, c := range r.Intent.Resources {
		ids = append(ids, c.ID)
	}
	return ids
}

// reportKeptNetworks names the networks a down left behind. It is information
// only, so a failure to list them does not fail the down.
func reportKeptNetworks(ctx context.Context, opts commandOptions, engine orchestrator.Engine, stack string) {
	if opts.Quiet || ctx.Err() != nil {
		return
	}
	networks, err := orchestrator.StackNetworks(ctx, engine, stack)
	if err != nil {
		logger.Warn("the networks kept could not be listed", "err", err)
		return
	}
	for _, name := range networks {
		printProgress(name, "network kept")
	}
}

func runTeardown(ctx context.Context, opts commandOptions, args []string) error {
	tfs := flag.NewFlagSet("teardown", flag.ContinueOnError)
	addConfigFlags(tfs, &opts)
	addActionFlags(tfs, &opts)
	addHostDefaultFlags(tfs, &opts)
	force := tfs.Bool("force", false, "remove the recipe's image tags even if other tags name the image; a container that uses an image keeps it")
	deleteVolumes := tfs.Bool("delete-volumes", false, "also delete the stack's volumes and their data, which cannot be undone")
	addStopFlag(tfs, &opts)
	if err := tfs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if err := ensureNoArgs(tfs.Args(), "teardown"); err != nil {
		return err
	}

	cfg, err := loadConfig(ctx, opts)
	if err != nil {
		return err
	}
	sn := resolveStackNameWithOptions(cfg, opts)
	engine, err := openEngine(ctx, cfg, opts)
	if err != nil {
		return err
	}
	defer engine.Close()

	held, err := lockHostState(ctx, opts, engine, cfg.Engine, sn)
	if err != nil {
		return err
	}
	defer held.release()
	if _, err := giveHostDefaults(ctx, opts, engine, cfg); err != nil {
		return err
	}

	ctx = held.recordedJobs(ctx, sn)
	asked := core.RemovalRequest{Action: core.RemovalTeardown, Stack: sn, Config: cfg, DeleteVolumes: *deleteVolumes, ForceImages: *force}
	if *deleteVolumes {
		records := held
		if opts.DryRun {
			// A dry run takes no lock, and reads the same records.
			if records, _, err = openHostFolder(ctx, engine, cfg.Engine, sn); err != nil {
				return err
			}
			if records.state != nil {
				defer records.state.Close()
			}
		}
		if asked.Snapshots, err = storedSnapshots(records, sn); err != nil {
			return err
		}
	}
	removal, err := core.ReviewRemoval(ctx, engine, asked)
	if err != nil {
		return err
	}
	jobs, volumes := strings.Join(jobNames(removal.Jobs), ", "), strings.Join(removal.Volumes, ", ")
	if opts.DryRun {
		fmt.Fprintf(opts.output(), "would remove stack %s containers and images\n", sn)
		if jobs != "" {
			fmt.Fprintf(opts.output(), "would remove job containers: %s\n", jobs)
		}
		for _, line := range ownedSummary(removal.Owned) {
			fmt.Fprintf(opts.output(), "would %s\n", line)
		}
		if volumes != "" {
			fmt.Fprintf(opts.output(), "would retain volumes: %s\n", volumes)
		}
		return nil
	}
	var msg strings.Builder
	msg.WriteString(fmt.Sprintf("This will remove containers and images of stack %s\nContainers: %s", sn, removalSummary(removal.Intent)))
	for _, line := range ownedSummary(removal.Owned) {
		msg.WriteString("\n" + line)
	}
	if jobs != "" {
		msg.WriteString("\nJob containers and their recorded outcomes: " + jobs)
	}
	for _, image := range removal.Images {
		msg.WriteString(fmt.Sprintf("\nImage: %s (id %s)", image.Name, image.ID))
	}
	if volumes != "" {
		msg.WriteString(fmt.Sprintf("\n%d named volume(s) will be retained: %s", len(removal.Volumes), volumes))
	}
	if ok, err := confirmDestructive(ctx, msg.String(), opts); err != nil || !ok {
		return err
	}
	if err := askBeforeStop(ctx, opts, engine, sn, cfg, removalIDs(removal)); err != nil {
		return err
	}
	removal.Stopping = func(ctx context.Context) error {
		return beforeStop(ctx, opts, engine, sn, cfg, removalIDs(removal))
	}
	steps := &printedRemoval{opts: opts, stack: sn}
	if *deleteVolumes && held.state != nil {
		if err := steps.record(held, removal.Owned); err != nil {
			return err
		}
	}
	return steps.finish(removal.Run(ctx, engine, engine, steps))
}
