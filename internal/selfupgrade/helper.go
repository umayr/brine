package selfupgrade

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/umayr/brine/internal/agentapi"
)

// noWait stops a container at once.
func noWait() container.StopOptions {
	seconds := 0
	return container.StopOptions{Timeout: &seconds}
}

func startOptions() container.StartOptions { return container.StartOptions{} }

// Run is the helper: it takes the upgrade in dir to its end, from wherever it
// was cut off, and then removes its own container, self.
func Run(ctx context.Context, e Engine, dir, self string, logf func(format string, args ...any)) error {
	for {
		err := finish(ctx, e, dir, logf)
		if err == nil && self != "" {
			err = remove(ctx, e, self)
		}
		if err == nil {
			return nil
		}
		logf("upgrading: %v", err)
		if !sleep(ctx, retry) {
			return ctx.Err()
		}
	}
}

// finish returns nil once nothing is left to do. Every step can be done again.
func finish(ctx context.Context, e Engine, dir string, logf func(format string, args ...any)) error {
	j, err := readJournal(dir)
	if err != nil || j == nil || j.Done {
		return err
	}
	if !j.Started {
		j.Started = true
		if err := writeJournal(dir, j); err != nil {
			return err
		}
	}
	old, hasOld, err := lookup(ctx, e, j.Old)
	if err != nil {
		return err
	}
	if !hasOld {
		// Only the end of a success removes it, or a person did.
		next, found, err := made(ctx, e, j.ID)
		if err != nil {
			return err
		}
		if found && !running(next) {
			if err := e.ContainerStart(ctx, next.ID, startOptions()); err != nil {
				return err
			}
		}
		return removeJournal(dir)
	}
	if j.Verdict == "" {
		verdict, failure, err := try(ctx, e, dir, j, old, logf)
		if ctx.Err() != nil {
			return ctx.Err() // stopped, which decides nothing
		}
		if err != nil {
			logf("upgrading: %v", err)
			j.Detail = err.Error()
			verdict, failure = failed, agentapi.UpgradeCode_UPGRADE_CODE_ENGINE_FAILED
		}
		// Saved before anything is removed, so that a restart goes the same way.
		j.Verdict, j.Failure = verdict, failure
		if err := writeJournal(dir, j); err != nil {
			return err
		}
	}
	if j.Verdict == accepted {
		next, found, err := made(ctx, e, j.ID)
		if err != nil {
			return err
		}
		if found {
			if !running(next) {
				if err := e.ContainerStart(ctx, next.ID, startOptions()); err != nil {
					return err
				}
			}
			if err := remove(ctx, e, j.Old); err != nil {
				return err
			}
			logf("upgraded to %s", j.Version)
			if err := removeJournal(dir); err != nil {
				return err
			}
			// Without a journal: cut off here, the next upgrade does the rest.
			tidy(ctx, e, j, old.Config.Image, logf)
			return nil
		}
		// Someone removed the new one: the old one is what there is.
		j.Verdict, j.Failure = failed, agentapi.UpgradeCode_UPGRADE_CODE_ENGINE_FAILED
		if err := writeJournal(dir, j); err != nil {
			return err
		}
	}
	if err := restore(ctx, e, j); err != nil {
		return err
	}
	logf("the upgrade to %s did not work: the old agent runs again", j.Version)
	j.Done = true
	return writeJournal(dir, j)
}

// try puts the new agent in the old one's place and waits for Brine to accept
// it. An error is one that going back answers.
func try(ctx context.Context, e Engine, dir string, j *journal, old container.InspectResponse, logf func(format string, args ...any)) (string, agentapi.UpgradeCode, error) {
	next, found, err := made(ctx, e, j.ID)
	if err != nil {
		return "", 0, err
	}
	id := ""
	if found {
		id = next.ID
	}
	if !found && named(old, j.Name) {
		if err := e.ContainerRename(ctx, j.Old, j.Name+"-old"); err != nil {
			return "", 0, fmt.Errorf("rename the old agent: %w", err)
		}
	}
	// Never two: the old one stops first. It has its own stop timeout, in which
	// running work ends.
	if running(old) {
		logf("upgrading: stopping the old agent")
		if err := e.ContainerStop(ctx, j.Old, container.StopOptions{}); err != nil {
			return "", 0, fmt.Errorf("stop the old agent: %w", err)
		}
	}
	if !found {
		was, err := e.ImageInspect(ctx, old.Image)
		if err != nil {
			return "", 0, fmt.Errorf("inspect the old image: %w", err)
		}
		config, host, networks := replacement(old, was, j.Image, j.ID)
		created, err := e.ContainerCreate(ctx, config, host, networks, nil, j.Name)
		if err != nil {
			return "", 0, fmt.Errorf("create the new agent: %w", err)
		}
		id = created.ID
	}
	if !found || !running(next) {
		logf("upgrading: starting the new agent")
		if err := e.ContainerStart(ctx, id, startOptions()); err != nil {
			return "", 0, fmt.Errorf("start the new agent: %w", err)
		}
	}
	deadline := time.Now().Add(acceptWait)
	for {
		if data, err := os.ReadFile(filepath.Join(dir, acceptedFile)); err == nil && string(data) == j.ID {
			return accepted, 0, nil
		}
		if time.Now().After(deadline) {
			return failed, agentapi.UpgradeCode_UPGRADE_CODE_NEVER_CONNECTED, nil
		}
		if !sleep(ctx, poll) {
			return "", 0, errors.New("stopped")
		}
	}
}

// restore leaves the old agent as the only one, running under its name.
func restore(ctx context.Context, e Engine, j *journal) error {
	next, found, err := made(ctx, e, j.ID)
	if err != nil {
		return err
	}
	if found {
		// Brine never accepted it, so it has no work to finish. Podman's forced
		// removal would still wait out its stop timeout.
		if running(next) {
			_ = e.ContainerStop(ctx, next.ID, noWait()) // the removal says what is wrong
		}
		if err := remove(ctx, e, next.ID); err != nil {
			return fmt.Errorf("remove the new agent: %w", err)
		}
	}
	old, found, err := lookup(ctx, e, j.Old)
	if err != nil || !found {
		return err
	}
	var rename error
	if !named(old, j.Name) {
		rename = e.ContainerRename(ctx, j.Old, j.Name)
	}
	// Running matters more than the name.
	if !running(old) {
		if err := e.ContainerStart(ctx, j.Old, startOptions()); err != nil {
			return errors.Join(rename, fmt.Errorf("start the old agent: %w", err))
		}
	}
	return rename
}
