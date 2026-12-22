package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/dag"
	logger "github.com/umayr/brine/dill/internal/log"
	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// orderedResources returns a copy of a captured removal set in name order, then
// dependents first: by the recipe's edges, or without them by shared networks.
// It orders the compared set; it never adds or drops members.
func orderedResources(order *dag.RemovalOrder, intent *orchestrator.RemovalIntent) []orchestrator.OwnedResource {
	out := slices.Clone(intent.Resources)
	slices.SortStableFunc(out, func(a, b orchestrator.OwnedResource) int { return strings.Compare(a.Name, b.Name) })
	order.SortResources(out)
	if order == nil {
		orchestrator.ConsumersFirst(out, intent.SharedNetworks)
	}
	return out
}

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
	capture, captureErr := opts.checkedCapture("down", sn)
	if captureErr != nil {
		return captureErr
	}
	if capture != nil && (len(args) != 0 || opts.DryRun || capture.removal == nil || capture.removal.Stack != sn) {
		return errNamedCaptureUnavailable
	}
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
		if err := opts.replaceRemovalIntent(intent, "remove", nil); err != nil {
			return err
		}
		if !opts.DryRun {
			if opts.operation != nil && len(cfg.Jobs) > 0 {
				return errors.New("checked down hooks unavailable")
			}
			after, err := core.PrepareDownHooks(ctx, engine, intent, cfg)
			if err != nil {
				return err
			}
			var errs []error
			for _, resource := range intent.Resources {
				if err := order.Check(resource.Service); err != nil {
					errs = append(errs, err)
					continue
				}
				if !opts.Quiet {
					printProgress(resource.Service, "stopping")
				}
				if err := intent.Remove(ctx, engine, resource); err != nil {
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

	if opts.operation != nil {
		if st.Config != nil && len(st.Config.Jobs) > 0 {
			return errors.New("checked down hooks unavailable")
		}
		var intent *orchestrator.RemovalIntent
		if capture != nil {
			intent = capture.removal
		} else {
			names, err := engine.ListStack(ctx, sn)
			if err != nil {
				return err
			}
			targets := make([]orchestrator.RemovalTarget, 0, len(names))
			for _, name := range names {
				targets = append(targets, orchestrator.RemovalTarget{Name: name})
			}
			intent, err = orchestrator.CaptureRemovalIntent(ctx, engine, sn, targets)
			if err != nil {
				return err
			}
		}
		order, err := dag.NewRemovalOrder(st.Config, sn)
		if err != nil {
			return err
		}
		ordered := *intent
		ordered.Resources = orderedResources(order, intent)
		if err := opts.replaceRemovalIntent(&ordered, "remove", []operation.Intent{{Kind: "network", Identity: sn, Action: "retain"}}); err != nil {
			return err
		}
		if opts.DryRun {
			return nil
		}
		if _, err := core.PrepareDownHooks(ctx, engine, intent, nil); err != nil {
			return err
		}
		if opts.operation.managed != nil {
			// Managed removal applies the exact compared container intent only.
			// Never call RemoveNetwork, even if the network is empty.
			if capture == nil || opts.operation.managed.Mode != "remove" {
				return errNamedCaptureUnavailable
			}
			var errs []error
			for _, resource := range ordered.Resources {
				if ctx.Err() != nil {
					return errors.Join(errors.Join(errs...), ctx.Err())
				}
				if err := order.Check(resource.Service); err != nil {
					errs = append(errs, err)
					continue
				}
				if err := intent.Remove(ctx, engine, resource); err != nil {
					order.KeepPrerequisites(resource.Service)
					errs = append(errs, err)
				}
			}
			return errors.Join(errs...)
		}
		return dag.DownIntent(ctx, engine, &ordered, order, opts.downProgress(sn))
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

// reportKeptNetworks names the declared networks a down left behind. The stack's
// own network is reported by its removal. It is information only, so a failure
// to list them does not fail the down.
func reportKeptNetworks(ctx context.Context, opts commandOptions, engine orchestrator.Engine, stack string) {
	if opts.Quiet {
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

	release, err := lockHostStack(ctx, opts, engine, cfg.Engine, sn)
	if err != nil {
		return err
	}
	defer release()

	vols, listErr := engine.ListStackVolumes(ctx, sn)
	if listErr != nil {
		listErr = fmt.Errorf("list volumes for stack %q: %w", sn, listErr)
		if opts.operation != nil {
			return listErr
		}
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
	// Checked operations never run jobs and act only on their compared set.
	var jobs []string
	if opts.operation == nil {
		if je, ok := any(engine).(orchestrator.JobEngine); ok {
			if jobs, err = je.ListJobs(ctx, sn); err != nil {
				return errors.Join(listErr, fmt.Errorf("listing job containers: %w", err))
			}
		}
	}
	imageIDs := map[string]string{}
	var imageErrors []error
	if !opts.DryRun || opts.operation != nil {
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
	if opts.operation != nil && len(imageErrors) > 0 {
		return errors.Join(imageErrors...)
	}
	extraIntents := []operation.Intent{{Kind: "network", Identity: sn, Action: "retain"}}
	for _, id := range imageIDs {
		if id != "" {
			extraIntents = append(extraIntents, operation.Intent{Kind: "image", Identity: id, Action: "remove"})
		}
	}
	for _, volume := range vols {
		extraIntents = append(extraIntents, operation.Intent{Kind: "volume", Identity: volume, Action: "retain"})
	}
	if err := opts.replaceRemovalIntent(intent, "remove", extraIntents); err != nil {
		return err
	}
	networkAction := "retain the network"
	if !opts.DryRun {
		msg := fmt.Sprintf("This will remove containers and images and %s for stack %s\nContainers: %s", networkAction, sn, removalSummary(intent))
		if len(jobs) > 0 {
			msg += fmt.Sprintf("\nJob containers and their recorded outcomes: %s", strings.Join(jobs, ", "))
		}
		for image, id := range imageIDs {
			if id != "" {
				msg += fmt.Sprintf("\nImage: %s (id %s)", image, id)
			}
		}
		if len(vols) > 0 {
			msg += fmt.Sprintf("\n%d named volume(s) will be retained: %s", len(vols), strings.Join(vols, ", "))
		}
		ok, err := confirmDestructive(msg, opts)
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
		fmt.Fprintf(opts.output(), "would remove stack %s containers and images and %s\n", sn, networkAction)
		if len(jobs) > 0 {
			fmt.Fprintf(opts.output(), "would remove job containers: %s\n", strings.Join(jobs, ", "))
		}
		if len(vols) > 0 {
			fmt.Fprintf(opts.output(), "would retain volumes: %s\n", strings.Join(vols, ", "))
		}
		return listErr
	}

	errs := []error{listErr, dag.DownIntent(ctx, engine, intent, order, opts.downProgress(sn))}
	errs = append(errs, imageErrors...)
	// Before images: job containers still reference theirs.
	if opts.operation == nil {
		_, jobErr := orchestrator.RemoveJobs(ctx, engine, sn, true)
		errs = append(errs, jobErr)
	}

	for _, name := range vols {
		if !opts.Quiet {
			printProgress(name, "checking retained volume")
		}
		if err := engine.RemoveVolume(ctx, name, sn, *force); err != nil {
			errs = append(errs, &orchestrator.ResourceError{Operation: "remove volume (resource may be retained)", Resource: name, Err: err})
		}
	}

	// First the tags a host agent made of replaced images: the engine removes
	// none by ID while it has another name.
	if keeper, ok := engine.(orchestrator.ImageKeeper); ok && opts.operation == nil {
		kept, err := orchestrator.KeptImages(ctx, keeper, sn)
		if err != nil {
			errs = append(errs, &orchestrator.ResourceError{Operation: "list kept images", Resource: sn, Err: err})
		}
		for _, k := range kept {
			if err := keeper.RemoveImage(ctx, k.Ref, false); err != nil {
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
		if keeper, ok := engine.(orchestrator.ImageKeeper); ok && !forced && opts.operation == nil {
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
		if err := engine.RemoveImage(ctx, ref, forced); err != nil {
			errs = append(errs, &orchestrator.ResourceError{Operation: "remove image (resource may be retained)", Resource: svc.Image, ID: id, Err: err})
		}
	}

	return errors.Join(errs...)
}
