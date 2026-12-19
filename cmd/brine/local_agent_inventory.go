package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/legacybroker"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/dill/host"
)

// localInventory is what a read-only look at this machine's stacks needs. Each
// source may be nil when it could not be opened; the report then says which
// check did not run.
type localInventory struct {
	// stacks lists the readable stacks and the names of those that are not.
	stacks    func() ([]*store.Stack, []string, error)
	protected func(stack string) (bool, error)
	// containers lists the engine's containers.
	containers func(ctx context.Context) ([]engine.ContainerInfo, error)
	// confined evaluates the stack's recipe as an agent does, inside its own
	// folder. It reports whether the recipe reaches outside it.
	confined func(ctx context.Context, stack *store.Stack) (outside bool, err error)
}

// outsideRoot is the words Pkl uses when a recipe reads a file outside the
// folder it was given.
const outsideRoot = "not within the root directory"

// Exit statuses of the inventory: incomplete wins over findings.
const (
	inventoryClear      = 0
	inventoryIncomplete = 1
	inventoryFindings   = 2
)

// exitStatus is an exit status that run returns without an error message.
type exitStatus int

func (e exitStatus) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

// report writes what would be refused or behave differently once local stacks
// use Brine's own agent. It writes names and reasons only: no variable value,
// secret path or file content. It returns the exit status: inventoryClear for
// nothing to report, inventoryFindings for findings, and inventoryIncomplete
// when a check could not run, which wins over findings.
func (in localInventory) report(ctx context.Context, out io.Writer) int {
	complete := true
	incomplete := func(format string, args ...any) {
		complete = false
		fmt.Fprintf(out, "could not check: "+format+"\n", args...)
	}
	stacks, unreadable, err := in.stacks()
	if err != nil {
		incomplete("the stacks cannot be read")
		return inventoryIncomplete
	}
	for _, name := range unreadable {
		incomplete("stack %s cannot be read", name)
	}
	var local []*store.Stack
	for _, s := range stacks {
		if s.Host == "" {
			local = append(local, s)
		}
	}
	sort.Slice(local, func(i, j int) bool { return local[i].Name < local[j].Name })

	var containers []engine.ContainerInfo
	haveContainers := false
	if in.containers != nil {
		if containers, err = in.containers(ctx); err != nil {
			incomplete("the engine does not answer, so containers labelled for the broker or strict secrets are not listed")
		} else {
			haveContainers = true
		}
	}
	findings := 0
	say := func(stack, kind, format string, args ...any) {
		findings++
		fmt.Fprintf(out, "%s: %s: %s\n", stack, kind, fmt.Sprintf(format, args...))
	}
	for _, s := range local {
		if in.protected != nil {
			if protected, err := in.protected(s.Name); err != nil {
				incomplete("whether %s uses the retired secret broker is unreadable", s.Name)
			} else if protected {
				say(s.Name, "refused", "it uses the retired secret broker, so the agent path refuses to plan or deploy it; stop and teardown are not blocked by that")
			}
		}
		if haveContainers {
			for _, c := range containers {
				if c.Stack != s.Name {
					continue
				}
				var labels []string
				for k := range c.Labels {
					if k == "dill.secret-enabled" || strings.HasPrefix(k, "dill.broker") {
						labels = append(labels, k)
					}
				}
				if len(labels) == 0 {
					continue
				}
				sort.Strings(labels)
				say(s.Name, "refused", "container %s carries %s, so the agent path refuses it as managed by the broker or strict secrets", containerName(c), strings.Join(labels, ", "))
			}
		}
		if in.confined == nil {
			continue
		}
		outside, err := in.confined(ctx, s)
		switch {
		case err != nil:
			incomplete("whether the recipe of %s stays inside its folder (%v)", s.Name, err)
		case outside:
			say(s.Name, "differs", "its recipe reads outside its folder; the agent evaluates only that folder, so validate, plan and deploy fail there")
		}
	}
	switch {
	case findings == 0 && complete:
		fmt.Fprintln(out, "nothing would change")
	case findings == 0:
		fmt.Fprintln(out, "no finding, but the inventory is incomplete")
	}
	switch {
	case !complete:
		return inventoryIncomplete
	case findings > 0:
		return inventoryFindings
	}
	return inventoryClear
}

func containerName(c engine.ContainerInfo) string {
	name := strings.TrimPrefix(c.Name, "/")
	if name == "" {
		return c.ID
	}
	return name
}

// runLocalAgentInventory prints the inventory for the data directory and
// engine in cfg and exits without starting Brine. It changes nothing: it
// creates no folder, takes no lock of Brine's or of the agent, and never opens
// the agent's state or Dill's host package. Evaluating recipes runs Pkl, as
// validating them does, with a cache that is removed afterwards.
func runLocalAgentInventory(cfg *config.Config, out io.Writer) error {
	if err := normalizeDataDir(cfg); err != nil {
		return err
	}
	st, err := store.OpenReadOnly(cfg.DataDir)
	if err != nil {
		return err
	}
	in := localInventory{stacks: st.ListReadable}

	records := legacybroker.Open(cfg.DataDir)
	if state, err := legacybroker.OpenStateReadOnly(cfg.DataDir, records); err == nil {
		defer state.Close()
		in.protected = state.Protected
	} else {
		in.protected = func(string) (bool, error) { return false, err }
	}

	docker, err := engine.NewDockerEngineWithHost(effectiveEngineHost(cfg))
	if err == nil {
		defer docker.Close()
		in.containers = docker.ListContainers
	} else {
		in.containers = func(context.Context) ([]engine.ContainerInfo, error) { return nil, err }
	}

	cache, err := os.MkdirTemp("", "brine-inventory-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(cache)
	in.confined = confinedCheck(cfg.DataDir, st, cache)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	switch status := in.report(ctx, out); status {
	case inventoryClear:
		return nil
	default:
		return exitStatus(status)
	}
}

// confinedCheck evaluates a stack's recipe the way an agent does, with its own
// folder as the only readable root. It reads the stack's variables only if
// Brine has already made their folder.
func confinedCheck(dataDir string, st store.StackStore, cache string) func(context.Context, *store.Stack) (bool, error) {
	// Variables are read only if their folder exists. A folder that cannot be
	// opened leaves every recipe unchecked: evaluating without its variables
	// could stop before the read that matters.
	var vars *configvars.Store
	varsUnreadable := false
	if _, err := os.Lstat(filepath.Join(dataDir, "config-variables")); err == nil {
		if vars, err = configvars.New(dataDir, st); err != nil {
			vars, varsUnreadable = nil, true
		}
	} else if !os.IsNotExist(err) {
		varsUnreadable = true
	}
	var pklErr error
	pkl, err := exec.LookPath("pkl")
	if err == nil {
		pkl, err = filepath.Abs(pkl)
	}
	if err != nil {
		pklErr = errors.New("pkl is not installed")
	}
	return func(ctx context.Context, s *store.Stack) (bool, error) {
		if pklErr != nil {
			return false, pklErr
		}
		if varsUnreadable {
			return false, errors.New("its variables are unreadable")
		}
		var variables map[string]string
		if vars != nil {
			var err error
			if variables, err = vars.Effective(s.Name); err != nil {
				return false, errors.New("its variables are unreadable")
			}
		}
		recipe := host.Recipe{Root: filepath.Dir(s.PklPath), Entrypoint: filepath.Base(s.PklPath), Variables: variables}
		result, err := host.Validate(ctx, host.ValidateOptions{PklPath: pkl, PklCacheDir: cache, Stack: s.Name}, recipe, nil)
		if err != nil {
			return false, errors.New("Dill could not evaluate it")
		}
		if result.Valid {
			return false, nil
		}
		for _, d := range result.Diagnostics {
			if strings.Contains(d.Message, outsideRoot) {
				return true, nil
			}
		}
		if strings.Contains(result.Detail, outsideRoot) {
			return true, nil
		}
		// Invalid for another reason: that is the editor's to report, and it
		// would fail the same way through the dill program.
		return false, nil
	}
}
