package main

import (
	"context"
	"flag"
	"fmt"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// runRecover settles an up --rollback that was killed before it could finish.
// Which containers are right is the operator's call, so there is no default.
func runRecover(ctx context.Context, opts commandOptions, args []string) error {
	fs := flag.NewFlagSet("recover", flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	addActionFlags(fs, &opts)
	addTimeoutFlag(fs, &opts)
	previous := fs.Bool("previous", false, "put the previous containers back and remove their replacements")
	current := fs.Bool("current", false, "keep the current containers and remove the previous ones")
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if err := ensureNoArgs(fs.Args(), cmdRecover); err != nil {
		return err
	}
	if *previous && *current {
		return usageError{"choose one of --previous and --current"}
	}
	st, err := resolveLabelStack(ctx, opts)
	if err != nil {
		return err
	}
	engine, err := newEngine(ctx, st.Engine, opts)
	if err != nil {
		return err
	}
	defer engine.Close()
	held, err := lockHostState(ctx, opts, engine, st.Engine, st.Name)
	if err != nil {
		return err
	}
	defer held.release()
	if err := orchestrator.CheckNotMoving(ctx, engine, st.Name); err != nil {
		return err
	}
	if held.dir != "" {
		// Its previous containers must not start on the new files.
		if keeps, err := host.KeepsFiles(held.dir, st.Name); err != nil || keeps {
			return fmt.Errorf("the interrupted update of stack %s also replaced bound files, and the program that deployed it keeps the previous ones in %s: recover the stack there (in Brine), which settles files and containers together", st.Name, held.dir)
		}
	}

	found, err := core.FindPrevious(ctx, engine, st.Name)
	if err != nil {
		return err
	}
	if len(found) == 0 {
		fmt.Fprintf(opts.output(), "nothing to recover in stack %s\n", st.Name)
		return nil
	}
	choose := !*previous && !*current
	for _, p := range found {
		switch {
		case choose:
			fmt.Fprintf(opts.output(), "%s: the previous container of %s is set aside\n", p.Service, p.Name)
		case opts.DryRun && *previous:
			fmt.Fprintf(opts.output(), "would put back the previous container of %s\n", p.Name)
		case opts.DryRun:
			fmt.Fprintf(opts.output(), "would remove the previous container of %s\n", p.Name)
		}
	}
	if choose {
		return usageError{"choose --previous to put them back, or --current to keep what runs now"}
	}
	if opts.DryRun {
		return nil
	}
	if *previous {
		var services []string
		for _, p := range found {
			services = append(services, p.Service)
		}
		if err := orchestrator.CheckSnapshotIdle(ctx, engine, st.Name, services...); err != nil {
			return err
		}
	}
	if err := core.Recover(ctx, engine, st.Name, found, *current); err != nil {
		return err
	}
	if !opts.Quiet {
		for _, p := range found {
			state := "previous container restored"
			if *current {
				state = "previous container removed"
			}
			printProgress(p.Service, state)
		}
	}
	return nil
}
