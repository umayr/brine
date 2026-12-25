package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/dag"
	logger "github.com/umayr/brine/dill/internal/log"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

func runDown(ctx context.Context, opts commandOptions, args []string) error {
	fs := flag.NewFlagSet("down", flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	addActionFlags(fs, &opts)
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
	}
	if err := config.CheckNamespaceSelection(st.Config, args); err != nil {
		return err
	}
	// Only a down hook's job reads secret files here, so only then are they
	// needed.
	if !opts.DryRun && opts.acceptsSecretFiles() && downHooksReadSecrets(st.Config, args) {
		if ctx, err = resolveSecretFiles(ctx, opts, st.Config); err != nil {
			return err
		}
	} else {
		ctx = opts.filelessContext(ctx, st.Config)
	}
	sn := st.Name
	engine, err := newEngine(ctx, st.Engine, opts)
	if err != nil {
		return err
	}
	defer engine.Close()

	release, err := lockHostStack(ctx, opts, engine, st.Engine, sn)
	if err != nil {
		return err
	}
	defer release()

	// If specific services are named, stop + remove only those containers
	// without tearing down the network.
	if len(args) > 0 {
		cfg := st.Config
		if _, err := selectServices(cfg.Services, args, false); err != nil {
			return err
		}
		targets := make([]orchestrator.RemovalTarget, 0, len(args))
		for _, svc := range args {
			targets = append(targets, orchestrator.RemovalTarget{Name: cfg.Services[svc].EffectiveContainerName(sn, svc), Service: svc})
		}
		intent, err := orchestrator.CaptureRemovalIntent(ctx, engine, sn, targets)
		if err != nil {
			return err
		}
		order, err := dag.NewRemovalOrder(cfg, sn)
		if err != nil {
			return err
		}
		order.SortResources(intent.Resources)
		if !opts.DryRun {
			after, err := core.PrepareDownHooks(ctx, engine, intent, cfg)
			if err != nil {
				return err
			}
			var errs []error
			for _, resource := range intent.Resources {
				if err := ctx.Err(); err != nil {
					errs = append(errs, err)
					break
				}
				if err := order.Check(resource.Service); err != nil {
					errs = append(errs, err)
					continue
				}
				if !opts.Quiet {
					printProgress(resource.Service, "stopping")
				}
				if err := dag.RemoveWhole(ctx, engine, intent, resource); err != nil {
					order.KeepPrerequisites(resource.Service)
					errs = append(errs, err)
				}
			}
			if len(errs) == 0 && after != nil {
				return after()
			}
			return errors.Join(errs...)
		}
		for _, resource := range intent.Resources {
			fmt.Fprintf(opts.output(), "would stop and remove %s\n", resource.Service)
		}
		return nil
	}

	if opts.DryRun {
		names, err := engine.ListStack(ctx, sn)
		if err != nil {
			return fmt.Errorf("listing stack: %w", err)
		}
		order, err := dag.NewRemovalOrder(st.Config, sn)
		if err != nil {
			return err
		}
		order.SortNames(names)
		if jobs, ok := engine.(orchestrator.JobEngine); ok {
			retained, err := jobs.ListJobs(ctx, sn)
			if err != nil {
				return err
			}
			names = append(names, retained...)
		}
		for _, name := range names {
			fmt.Fprintf(opts.output(), "would remove %s\n", name)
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
	_, err = core.DownWithConfig(ctx, engine, sn, st.Config, opts.downProgress(sn))
	reportKeptNetworks(ctx, opts, engine, sn)
	return err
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
	force := tfs.Bool("force", false, "remove the recipe's image tags even if other tags name the image; a container that uses an image keeps it")
	deleteVolumes := tfs.Bool("delete-volumes", false, "also delete the stack's volumes and their data, which cannot be undone")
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

	vols, listErr := engine.ListStackVolumes(ctx, sn)
	if listErr != nil {
		listErr = fmt.Errorf("list volumes for stack %q: %w", sn, listErr)
	}

	names, err := engine.ListStack(ctx, sn)
	if err != nil {
		if listErr != nil {
			return errors.Join(listErr, fmt.Errorf("listing stack %q containers: %w", sn, err))
		}
		return fmt.Errorf("listing stack: %w", err)
	}
	targets := make([]orchestrator.RemovalTarget, 0, len(names))
	for _, name := range names {
		targets = append(targets, orchestrator.RemovalTarget{Name: name})
	}
	intent, err := orchestrator.CaptureRemovalIntent(ctx, engine, sn, targets)
	if err != nil {
		return err
	}
	order, err := dag.NewRemovalOrder(cfg, sn)
	if err != nil {
		return err
	}
	order.SortResources(intent.Resources)
	var jobs []string
	if je, ok := any(engine).(orchestrator.JobEngine); ok {
		if jobs, err = je.ListJobs(ctx, sn); err != nil {
			return errors.Join(listErr, fmt.Errorf("listing job containers: %w", err))
		}
	}
	imageIDs := map[string]string{}
	var imageErrors []error
	if !opts.DryRun {
		for _, svc := range cfg.Services {
			if svc.Image == "" {
				continue
			}
			if _, seen := imageIDs[svc.Image]; seen {
				continue
			}
			id, err := engine.LocalImageID(ctx, svc.Image)
			if err != nil {
				id = ""
			}
			imageIDs[svc.Image] = id
			if err != nil {
				imageErrors = append(imageErrors, &orchestrator.ResourceError{Operation: "inspect image", Resource: svc.Image, Err: err})
			}
		}
	}
	scope := orchestrator.OwnedScope{Stack: sn, Recipe: cfg, Leaving: map[string]bool{}, Data: *deleteVolumes}
	for _, resource := range intent.Resources {
		scope.Leaving[resource.ID] = true
	}
	if je, ok := any(engine).(orchestrator.JobEngine); ok {
		for _, name := range jobs {
			state, err := je.InspectJob(ctx, name)
			if err != nil {
				return fmt.Errorf("inspect job container %s: %w", name, err)
			}
			scope.Leaving[state.ID] = true
		}
	}
	if *deleteVolumes {
		if _, ok := orchestrator.Unwrap(engine).(orchestrator.OwnedEngine); !ok {
			return errors.New("this engine cannot check a volume before deleting it")
		}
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
		if scope.Snapshots, err = storedSnapshots(records, sn); err != nil {
			return err
		}
	}
	owned, ownedErr := orchestrator.ReviewOwned(ctx, engine, scope)
	if ownedErr != nil {
		// With data at stake nothing is changed on a partial review.
		if *deleteVolumes {
			return ownedErr
		}
		listErr = errors.Join(listErr, ownedErr)
	}
	if !opts.DryRun {
		msg := fmt.Sprintf("This will remove containers and images of stack %s\nContainers: %s", sn, removalSummary(intent))
		for _, line := range ownedSummary(owned) {
			msg += "\n" + line
		}
		if len(jobs) > 0 {
			msg += fmt.Sprintf("\nJob containers and their recorded outcomes: %s", strings.Join(jobs, ", "))
		}
		for image, id := range imageIDs {
			if id != "" {
				msg += fmt.Sprintf("\nImage: %s (id %s)", image, id)
			}
		}
		if len(vols) > 0 && !*deleteVolumes {
			msg += fmt.Sprintf("\n%d named volume(s) will be retained: %s", len(vols), strings.Join(vols, ", "))
		}
		ok, err := confirmDestructive(ctx, msg, opts)
		if err != nil {
			return fmt.Errorf("reading confirmation: %w", err)
		}
		if !ok {
			if !opts.Quiet {
				fmt.Fprintln(os.Stderr, "aborted")
			}
			return nil
		}
	}

	if opts.DryRun {
		fmt.Fprintf(opts.output(), "would remove stack %s containers and images\n", sn)
		if len(jobs) > 0 {
			fmt.Fprintf(opts.output(), "would remove job containers: %s\n", strings.Join(jobs, ", "))
		}
		for _, line := range ownedSummary(owned) {
			fmt.Fprintf(opts.output(), "would %s\n", line)
		}
		if len(vols) > 0 && !*deleteVolumes {
			fmt.Fprintf(opts.output(), "would retain volumes: %s\n", strings.Join(vols, ", "))
		}
		return listErr
	}

	downErr := dag.DownIntent(ctx, engine, intent, order, opts.downProgress(sn))
	errs := []error{listErr, downErr}
	errs = append(errs, imageErrors...)
	// Before images: job containers still reference theirs.
	_, jobErr := dag.RemoveJobsWhole(ctx, engine, sn, true)
	errs = append(errs, jobErr)

	errs = append(errs, removeOwned(ctx, opts, engine, scope, owned, downErr == nil && jobErr == nil, held))
	if ctx.Err() != nil {
		return errors.Join(errs...)
	}

	// First the tags a host agent made of replaced images: the engine removes
	// none by ID while it has another name.
	if keeper, ok := engine.(orchestrator.ImageKeeper); ok {
		kept, err := orchestrator.KeptImages(ctx, keeper, sn)
		if err != nil {
			errs = append(errs, &orchestrator.ResourceError{Operation: "list kept images", Resource: sn, Err: err})
		}
		for _, k := range kept {
			remove := func(ctx context.Context) error { return keeper.RemoveImage(ctx, k.Ref, false) }
			if err := dag.Whole(ctx, 0, remove); err != nil {
				errs = append(errs, &orchestrator.ResourceError{Operation: "remove kept image (resource may be retained)", Resource: k.Ref, Err: err})
			}
		}
	}

	seenImg := make(map[string]bool)
	for _, svc := range cfg.Services {
		if svc.Image == "" || seenImg[svc.Image] {
			continue
		}
		seenImg[svc.Image] = true
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		if !opts.Quiet {
			printProgress(svc.Image, "removing image")
		}
		id := imageIDs[svc.Image]
		if id == "" {
			continue
		}
		currentID, err := engine.LocalImageID(ctx, svc.Image)
		if err != nil {
			errs = append(errs, &orchestrator.ResourceError{Operation: "inspect image", Resource: svc.Image, Err: err})
			continue
		}
		if currentID != id {
			errs = append(errs, &orchestrator.ResourceError{Operation: "image changed since removal intent; retained", Resource: svc.Image, ID: id, Err: orchestrator.ErrOwnershipConflict})
			continue
		}
		ref, forced := id, *force
		if keeper, ok := engine.(orchestrator.ImageKeeper); ok && !forced {
			held, err := orchestrator.HeldBySnapshot(ctx, keeper, id)
			if err != nil {
				errs = append(errs, &orchestrator.ResourceError{Operation: "inspect image", Resource: svc.Image, ID: id, Err: err})
				continue
			}
			forced = held
		}
		if forced {
			// Forced, only the tag of this recipe goes, never the other
			// names an image has.
			ref = svc.Image
		}
		remove := func(ctx context.Context) error { return engine.RemoveImage(ctx, ref, forced) }
		if err := dag.Whole(ctx, 0, remove); err != nil {
			errs = append(errs, &orchestrator.ResourceError{Operation: "remove image (resource may be retained)", Resource: svc.Image, ID: id, Err: err})
		}
	}

	return errors.Join(errs...)
}
