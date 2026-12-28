package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/takeover"
)

// takeOverFlag is --take-over, or --take-over=name,name.
type takeOverFlag struct {
	set   bool
	names []string
}

func (f *takeOverFlag) String() string   { return strings.Join(f.names, ",") }
func (f *takeOverFlag) IsBoolFlag() bool { return true }

func (f *takeOverFlag) Set(value string) error {
	switch value {
	case "false":
		*f = takeOverFlag{}
		return nil
	case "true":
	default:
		f.names = append(f.names, strings.Split(value, ",")...)
	}
	f.set = true
	return nil
}

// takeOverAnswer is where the question before a take-over is answered, nil when
// there is nobody to ask. Tests replace it.
var takeOverAnswer = func(ctx context.Context) io.Reader {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return nil
	}
	return interruptibleReader{ctx, os.Stdin}
}

// takeOverStore is where the record of a take-over is kept: the state folder the
// engine's marker names, or else one of this user's. Without an engineID there
// is no record to look up.
type takeOverStore struct{ dir, engineID string }

func (s takeOverStore) record(stack string) (takeover.Record, error) {
	if s.engineID == "" {
		return takeover.Record{}, nil
	}
	return takeover.Read(s.dir, s.engineID, stack)
}

// findTakeOverStore looks for the store. wanted says that a take-over is about
// to write there; without that, the engine is asked which it is only when there
// is a record to look up.
func findTakeOverStore(ctx context.Context, engine orchestrator.Engine, kind string, held hostStack, wanted bool) (takeOverStore, error) {
	if held.dir != "" {
		return takeOverStore{held.dir, held.engineID}, nil
	}
	base := os.Getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(base) {
		home, err := os.UserHomeDir()
		if err != nil {
			if wanted {
				return takeOverStore{}, fmt.Errorf("find a folder for the record of the take-over: %w", err)
			}
			return takeOverStore{}, nil // nor could an earlier one have written there
		}
		base = filepath.Join(home, ".local", "state")
	}
	store := takeOverStore{dir: filepath.Join(base, "dill")}
	if _, err := os.Stat(filepath.Join(store.dir, "takeover")); errors.Is(err, fs.ErrNotExist) && !wanted {
		return store, nil
	}
	var err error
	store.engineID, err = engineIdentity(ctx, engine, kind)
	return store, err
}

// takeOverRecord refuses a stack whose take-over did not end: its old containers
// and new ones must not end up running together.
func takeOverRecord(ctx context.Context, engine orchestrator.Engine, kind, stack string, held hostStack, wanted bool) (takeOverStore, error) {
	store, err := findTakeOverStore(ctx, engine, kind, held, wanted)
	if err != nil {
		return store, err
	}
	record, err := store.record(stack)
	if err == nil && len(record.Moving) > 0 {
		err = fmt.Errorf("%w: run `dill recover`", takeover.Interrupted)
	}
	return store, err
}

// refuseBeside refuses an up without --take-over while a container Dill did
// not make runs and holds a service: the two would run at once.
func refuseBeside(ctx context.Context, engine orchestrator.Engine, scope takeover.Scope) error {
	found, err := takeover.Find(ctx, engine, scope)
	if err != nil {
		return err
	}
	var running []string
	for _, c := range found {
		if !c.Running {
			continue
		}
		why := c.Refused
		if why == "" {
			why = "it holds service " + c.Service
		}
		running = append(running, c.Name+" ("+why+")")
	}
	if len(running) == 0 {
		return nil
	}
	return fmt.Errorf("containers Dill did not make are running for this stack, and nothing was changed: %s. Stop them, or run `dill up --take-over`",
		strings.Join(running, "; "))
}

// chooseTakeOver lists the containers that hold the stack's services and are not
// Dill's, and returns them once the operator has said so: by naming them all, or
// by answering the question.
func chooseTakeOver(ctx context.Context, opts commandOptions, engine orchestrator.Engine, scope takeover.Scope) ([]core.Taken, error) {
	stack := scope.Stack
	found, err := takeover.Find(ctx, engine, scope)
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		if len(opts.takeOver.names) > 0 {
			return nil, fmt.Errorf("nothing to take over in stack %s", stack)
		}
		return nil, nil
	}
	ids := make(map[string]string, len(found))
	out := opts.output()
	fmt.Fprintf(out, "Take over stops these containers and starts the stack's in their place. They are kept, stopped.\n")
	for _, c := range found {
		ids[c.Name] = c.ID
		fmt.Fprintf(out, "  %s (service %s, image %s)", c.Name, c.Service, c.Image)
		if c.Refused != "" {
			fmt.Fprintf(out, ": cannot be taken over: %s", c.Refused)
		}
		fmt.Fprintln(out)
		for _, data := range c.Data {
			fmt.Fprintf(out, "    writes %s\n", data)
		}
	}
	asked := opts.takeOver.names
	if len(asked) == 0 {
		for _, c := range found {
			asked = append(asked, c.Name)
		}
	}
	var chosen []string
	for _, name := range asked {
		id, ok := ids[name]
		if !ok {
			return nil, usageError{fmt.Sprintf("--take-over: %q is not one of the containers listed", name)}
		}
		chosen = append(chosen, id)
	}
	slices.Sort(chosen)
	taken, err := takeover.Choose(found, slices.Compact(chosen))
	if errors.Is(err, takeover.ErrChanged) {
		return nil, usageError{"--take-over: name all the containers listed, so that none is left beside the new ones"}
	}
	if err != nil || opts.DryRun || len(opts.takeOver.names) > 0 {
		return taken, err
	}
	answer := takeOverAnswer(ctx)
	if answer == nil {
		return nil, usageError{"cannot ask here: name them, as in --take-over=" + strings.Join(asked, ",")}
	}
	fmt.Fprintf(out, "Back up their data first. If the new containers are not healthy, the old ones come back.\nTake over %d? [y/N] ", len(taken))
	line, err := bufio.NewReader(answer).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if reply := strings.ToLower(strings.TrimSpace(line)); reply != "y" && reply != "yes" {
		return nil, errors.New("nothing was taken over")
	}
	return taken, nil
}

// settleTakeOver notes what became of the containers, and says where they are.
// It runs even when the deployment was interrupted.
func settleTakeOver(ctx context.Context, opts commandOptions, store takeOverStore, stack string, taken []core.Taken, deployed error, open func(context.Context) (orchestrator.Engine, error)) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	var rollback *core.RollbackError
	var err error
	// An incomplete rollback stays for `dill recover`.
	if !errors.As(deployed, &rollback) {
		var engine orchestrator.Engine
		if engine, err = open(ctx); err == nil {
			err = takeover.Settle(ctx, engine, store.dir, store.engineID, stack, deployed == nil)
			engine.Close()
		}
	}
	if err != nil {
		err = fmt.Errorf("the take-over could not be noted, run `dill recover`: %w", err)
	} else if deployed == nil && !opts.Quiet {
		for _, t := range taken {
			fmt.Fprintf(opts.output(), "kept, stopped: %s\n", orchestrator.TakenName(t.Name))
		}
	}
	return errors.Join(deployed, err)
}
