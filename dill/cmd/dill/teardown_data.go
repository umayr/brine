package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// storedSnapshots says whether the host has a stored snapshot of the stack on
// record.
func storedSnapshots(held hostStack, stack string) (bool, error) {
	if held.state == nil {
		return false, nil
	}
	data, err := held.state.ReadSnapshots(held.engineID, stack)
	if err != nil || data == nil {
		return false, err
	}
	var file struct {
		Records []host.SnapshotRecord `json:"records"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return false, fmt.Errorf("the snapshot records cannot be read: %w", err)
	}
	return slices.ContainsFunc(file.Records, func(r host.SnapshotRecord) bool { return r.State != host.SnapshotRemoved }), nil
}

// ownedSummary is what a teardown will do to the stack's networks and volumes,
// each by its exact name.
func ownedSummary(owned []orchestrator.Owned) []string {
	var out []string
	for _, o := range owned {
		switch {
		case o.Keep != "":
			out = append(out, fmt.Sprintf("keep %s %s: %s", o.Kind, o.Name, o.Keep))
		case o.Kind == "volume":
			line := fmt.Sprintf("DELETE volume %s and its data, which cannot be undone", o.Name)
			if o.Note != "" {
				line += " (" + o.Note + ")"
			}
			out = append(out, line)
		default:
			out = append(out, "remove network "+o.Name)
		}
	}
	return out
}

// removeOwned removes what was reviewed for removal and reports each by name.
// Without gone a container of the stack is left, and no volume is touched. With
// a state folder the volumes are recorded in its journal, before and after.
func removeOwned(ctx context.Context, opts commandOptions, engine orchestrator.Engine, scope orchestrator.OwnedScope, owned []orchestrator.Owned, gone bool, held hostStack) error {
	record := coordination.RequestRecord{Stack: scope.Stack, Engine: held.engineID, Action: string(host.Teardown), Phase: coordination.PhaseRunning}
	for _, o := range owned {
		verb := "remove"
		if o.Keep != "" {
			verb = "keep"
		}
		record.Resources = append(record.Resources, coordination.RequestResource{Kind: o.Kind, Name: o.Name, Verb: verb, State: string(host.ResourceNotAttempted), Detail: o.Keep})
	}
	note := func() error {
		if held.state == nil || !scope.Data {
			return nil
		}
		return held.state.Note(record)
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return err
	}
	record.ID = hex.EncodeToString(id)
	// Nothing is removed that cannot be recorded.
	if err := note(); err != nil {
		return fmt.Errorf("record the teardown: %w", err)
	}
	if held.state != nil && scope.Data && !opts.Quiet {
		fmt.Fprintf(hostLockOutput, "This teardown is recorded as request %s.\n", record.ID)
	}
	var errs []error
	outcome := coordination.OutcomeSucceeded
	for i, o := range owned {
		state, detail := host.ResourceKept, o.Keep
		// A cancelled run removes nothing more and has not succeeded.
		if ctx.Err() != nil && o.Keep == "" {
			errs = append(errs, ctx.Err())
			outcome = coordination.OutcomeFailed
			break
		}
		switch {
		case o.Keep != "":
		case o.Kind == "volume" && !gone:
			detail = "a container of the stack was not removed"
		case outcome == coordination.OutcomeUnknown:
			detail = "not attempted: an earlier result is unknown"
		default:
			// Recorded as unknown before it is tried, so that a process that
			// dies here leaves no removed volume as not attempted.
			record.Resources[i].State = string(host.ResourceUnknown)
			if err := note(); err != nil {
				record.Resources[i].State = string(host.ResourceNotAttempted)
				return errors.Join(append(errs, fmt.Errorf("record the teardown: %w", err))...)
			}
			var kept string
			err := dag.Whole(ctx, 0, func(ctx context.Context) (err error) {
				kept, err = o.Remove(ctx, engine, scope)
				return err
			})
			switch {
			case err != nil:
				state, detail, outcome = host.ResourceUnknown, err.Error(), coordination.OutcomeUnknown
				errs = append(errs, &orchestrator.ResourceError{Operation: "remove " + o.Kind + " (outcome unknown)", Resource: o.Name, Err: err})
			case kept != "":
				detail = kept
			default:
				state, detail = host.ResourceDone, ""
			}
		}
		if state == host.ResourceKept && o.Keep == "" && o.Kind == "volume" {
			errs = append(errs, &orchestrator.ResourceError{Operation: "volume kept", Resource: o.Name, Err: errors.New(detail)})
		}
		record.Resources[i].State, record.Resources[i].Detail = string(state), detail
		if err := note(); err != nil {
			errs = append(errs, fmt.Errorf("record the teardown: %w", err))
		}
		if !opts.Quiet {
			word := map[host.ResourceState]string{host.ResourceDone: "removed", host.ResourceKept: "kept", host.ResourceUnknown: "unknown"}[state]
			printProgress(o.Name, strings.TrimSuffix(o.Kind+" "+word+": "+detail, ": "))
		}
	}
	record.Phase, record.Outcome = coordination.PhaseFinished, outcome
	if outcome == coordination.OutcomeSucceeded && len(errs) > 0 {
		record.Outcome = coordination.OutcomeFailed
	}
	if err := note(); err != nil {
		errs = append(errs, fmt.Errorf("record the teardown: %w", err))
	}
	return errors.Join(errs...)
}
