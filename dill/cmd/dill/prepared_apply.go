package main

import (
	"context"
	"errors"
	"slices"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/prepared"
)

// executeSavedUpdate has no caller since the Dill host agent was removed. A
// caller must supply an admit callback that rechecks current policy, stage, expiry, and predecessor
// and durably reserves the original request. Supply a bounded execution
// context independent of the observer's connection. A nil report means that
// execution was never authorized here; the callback may still report uncertain
// admission and require reconciliation in the original deployment journal.
func executeSavedUpdate(verify, execute context.Context, socket, daemon, stateDir string, saved prepared.BoundUpdate, owned operation.ManagedExpectation, admit func() error) (*operation.Result, error) {
	if _, bounded := execute.Deadline(); !bounded || admit == nil || execute.Err() != nil {
		return nil, prepared.ErrEvidence
	}
	saved.Replacements = slices.Clone(saved.Replacements)
	owned.Resources = slices.Clone(owned.Resources)
	state, err := openSavedUpdateGuard(verify, socket, daemon, stateDir, saved, owned)
	if err != nil {
		return nil, err
	}
	c := state.coordination
	// An unexpected panic still leaves the already-durable in-progress state
	// for reconciliation, but must not leak the connection or locks.
	defer func() {
		_ = state.releaseEngine()
		_ = c.close()
	}()
	if err := errors.Join(verify.Err(), execute.Err()); err != nil {
		return nil, errors.Join(err, finalizeSavedUpdate(state, "cancelled", "none"))
	}
	// Probe the exact replacement specs before the request is journaled.
	if err := probeReplacements(execute, state.engine, state.config.Services, saved); err != nil {
		return nil, errors.Join(err, finalizeSavedUpdate(state, "failed", "none"))
	}
	if err := admit(); err != nil {
		return nil, errors.Join(err, finalizeSavedUpdate(state, "failed", "none"))
	}

	result := &operation.Result{Version: operation.Version, OperationID: c.session.OperationID(), Operation: "up", Stack: saved.Stack,
		Target:  &operation.Target{Engine: saved.Target.Engine, EndpointDigest: saved.Target.EndpointDigest, QualifiedIdentityDigest: saved.Target.QualifiedIdentityDigest},
		Outcome: "failed", Errors: []operation.Error{}}
	ids, started := replaceInOrder(orchestrator.WithSavedReplacementStart(execute), state.engine, state.config.Services, saved)
	if started == len(saved.Replacements) {
		resources, err := prepared.VerifyNativeDockerReplacements(execute, c.target, saved, ids)
		if err == nil {
			result.Outcome, result.ManagedResources = "succeeded", &resources
		} else {
			result.Outcome = "unknown"
		}
	}
	state.recorder.Finish(result)
	if result.Outcome == "unknown" || result.Effects == "unknown" {
		result.Outcome, result.Effects, result.ManagedResources = "unknown", "unknown", nil
	}
	if err := finalizeSavedUpdate(state, result.Outcome, result.Effects); err != nil {
		result.Outcome, result.Effects, result.ManagedResources = "unknown", "unknown", nil
	}
	if result.Outcome != "succeeded" {
		result.Errors = []operation.Error{{Code: "PREPARED_UPDATE_INCOMPLETE", Message: "Prepared update could not be confirmed; inspect the original request."}}
	}
	return result, nil
}

func probeReplacements(ctx context.Context, engine orchestrator.Engine, services map[string]*config.Service, saved prepared.BoundUpdate) error {
	if err := engine.RemoveProbes(ctx, saved.Stack); err != nil {
		return err
	}
	order, err := replacementOrder(services, saved.Replacements)
	if err != nil {
		return err
	}
	for _, i := range order {
		service := saved.Replacements[i].Service
		if err := engine.ProbeService(ctx, service, services[service], saved.Stack); err != nil {
			return err
		}
	}
	return nil
}

// replacementOrder returns indexes into replacements, prerequisites first.
// Services with no node in the config keep their saved order after the graph.
func replacementOrder(services map[string]*config.Service, replacements []prepared.Replacement) ([]int, error) {
	graph, err := config.DependencyOrder(services)
	if err != nil {
		return nil, err
	}
	rank := make(map[string]int, len(graph))
	for i, service := range graph {
		rank[service] = i
	}
	order := make([]int, len(replacements))
	for i := range order {
		order[i] = i
	}
	key := func(i int) int {
		if r, ok := rank[replacements[i].Service]; ok {
			return r
		}
		return len(graph)
	}
	slices.SortStableFunc(order, func(a, b int) int { return key(a) - key(b) })
	return order, nil
}

// replaceInOrder applies the exact saved replacement set; only its order
// follows the dependency graph. It stops and removes every old container,
// dependents first, then starts the new ones, prerequisites first. Without
// readiness waits, replacing one service at a time in either direction would
// swap a prerequisite under a running dependent or the reverse. It stops at the
// first failure; ids[i] is the new ID for saved.Replacements[i], or empty.
func replaceInOrder(ctx context.Context, engine orchestrator.Engine, services map[string]*config.Service, saved prepared.BoundUpdate) (ids []string, started int) {
	ids = make([]string, len(saved.Replacements))
	order, err := replacementOrder(services, saved.Replacements)
	if err != nil {
		return ids, 0
	}
	owned := func(replacement prepared.Replacement) bool {
		live, err := orchestrator.OwnedID(ctx, engine, replacement.ContainerName, saved.Stack, replacement.Service)
		return err == nil && live == replacement.OldID
	}
	// Check every identity before the first mutation, so a stale one found
	// later cannot leave earlier replacements stopped and removed.
	for _, replacement := range saved.Replacements {
		if ctx.Err() != nil || !owned(replacement) {
			return ids, 0
		}
	}
	for n := len(order) - 1; n >= 0; n-- {
		replacement := saved.Replacements[order[n]]
		// Recheck immediately before touching the old immutable ID.
		if ctx.Err() != nil || !owned(replacement) {
			return ids, 0
		}
		if engine.StopService(ctx, replacement.OldID) != nil || engine.RemoveService(ctx, replacement.OldID) != nil {
			return ids, 0
		}
	}
	for _, i := range order {
		if ctx.Err() != nil {
			break
		}
		service := saved.Replacements[i].Service
		id, err := engine.StartService(ctx, service, services[service], saved.Stack)
		if err != nil {
			break
		}
		ids[i] = id
		started++
	}
	return ids, started
}

func finalizeSavedUpdate(state *operationState, outcome, effects string) error {
	c := state.coordination
	closeErr := errors.Join(state.releaseEngine(), c.closeTransport())
	if closeErr != nil {
		outcome, effects = "unknown", "unknown"
	}
	commitErr := c.session.Finish(outcome, effects)
	return errors.Join(closeErr, commitErr, c.close())
}
