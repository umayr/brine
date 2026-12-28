package main

import (
	"context"
	"flag"
	"fmt"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/takeover"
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
	if err := ensureNoArgs(fs.Args(), "recover"); err != nil {
		return err
	}
	if *previous && *current {
		return usageError{"choose one of --previous and --current"}
	}
	st, err := resolveLabelStack(ctx, opts)
	if err != nil {
		return err
	}
	engine, err := st.open(ctx, opts)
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
	looked := held
	if opts.DryRun { // no lock was taken, so the folder is looked up here
		marked, marker, err := openHostFolder(ctx, engine, st.Engine, st.Name)
		if err != nil {
			return err
		}
		if marked.state != nil {
			marked.state.Close()
			looked.dir, looked.engineID = marker.Dir, marked.engineID
		}
	}
	// And what an interrupted take-over left.
	store, err := findTakeOverStore(ctx, engine, st.Engine, looked, false)
	if err != nil {
		return err
	}
	record, err := store.record(st.Name)
	if err != nil {
		return err
	}
	found, gone, err := core.SplitGone(ctx, engine, append(found, record.Previous()...))
	if err != nil {
		return err
	}
	for _, p := range gone {
		fmt.Fprintf(opts.output(), "%s: %s was removed since the take-over began: there is nothing to put back\n", p.Service, p.Name)
	}
	if len(found)+len(gone) == 0 {
		fmt.Fprintf(opts.output(), "nothing to recover in stack %s\n", st.Name)
		return nil
	}
	choose := !*previous && !*current
	for _, p := range found {
		switch {
		case p.Made && choose:
			fmt.Fprintf(opts.output(), "%s: %s is to be made by the take-over\n", p.Service, p.Name)
		case p.Made && opts.DryRun && *previous:
			fmt.Fprintf(opts.output(), "would remove %s, if the take-over made it\n", p.Name)
		case p.Made && opts.DryRun:
			fmt.Fprintf(opts.output(), "would keep %s\n", p.Name)
		case choose:
			fmt.Fprintf(opts.output(), "%s: the previous container of %s is set aside\n", p.Service, p.Name)
		case opts.DryRun && *previous:
			fmt.Fprintf(opts.output(), "would put back the previous container of %s\n", p.Name)
		case opts.DryRun && p.Taken != nil:
			fmt.Fprintf(opts.output(), "would keep the previous container of %s, stopped\n", p.Name)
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
	if len(record.Moving) > 0 {
		if err := takeover.Settle(ctx, engine, store.dir, store.engineID, st.Name, *current); err != nil {
			return err
		}
	}
	if !opts.Quiet {
		for _, p := range found {
			state := "previous container restored"
			switch {
			case p.Made && *current:
				state = "new container kept"
			case p.Made:
				state = "new container removed"
			case *current && p.Taken != nil:
				state = "previous container kept, stopped"
			case *current:
				state = "previous container removed"
			}
			printProgress(p.Service, state)
		}
	}
	return nil
}
