package main

import (
	"context"
	"errors"

	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/prepared"
)

// openSavedUpdateGuard opens the existing native coordination session with
// finite inputs reconstructed from the saved actions. It performs no engine
// mutation, source load, planning, or agent journal admission. On success the
// caller owns the locked session. Before executing it must validate the live
// policy/expiry/stage, durably admit the original request, and ensure the
// existing operation finalization/recovery semantics apply.
func openSavedUpdateGuard(ctx context.Context, socket, daemon, stateDir string, saved prepared.BoundUpdate, owned operation.ManagedExpectation) (_ *operationState, retErr error) {
	if !qualifiedNativeHost() || ctx.Err() != nil {
		return nil, prepared.ErrEvidence
	}
	cfg, err := saved.GuardConfig()
	if err != nil {
		return nil, err
	}
	c := &operationCoordination{options: coordinationOptions{directory: stateDir, layout: coordination.NativeDockerLayout, daemonID: daemon, source: "brine"}}
	state := &operationState{recorder: &operation.Recorder{}, coordination: c, config: cfg, ctx: ctx}
	opts := commandOptions{StackName: saved.Stack, StackNameSet: true, Engine: "docker", EngineSocket: socket, EngineSocketSet: true, NoPrune: true, operation: state}
	endpoint, err := localEngineSocket(opts)
	if err != nil || endpoint == "" {
		return nil, prepared.ErrEvidence
	}
	opts.EngineSocket = endpoint
	defer func() {
		if retErr == nil {
			return
		}
		// Admission is not possible on this path; no engine write has run.
		retErr = errors.Join(retErr, state.releaseEngine(), c.closeTransport())
		if c.session != nil {
			retErr = errors.Join(retErr, c.session.Finish("failed", "none"))
		}
		retErr = errors.Join(retErr, c.close())
	}()
	if err := c.prepare(ctx, opts, cfg, "up", "never"); err != nil {
		return nil, err
	}
	if err := prepared.RevalidateNativeDockerUpdate(ctx, c.target, saved, owned); err != nil {
		return nil, err
	}
	images := make(map[string]orchestrator.PreparedImage, len(saved.Replacements))
	for _, replacement := range saved.Replacements {
		images[replacement.Service] = orchestrator.PreparedImage{Reference: replacement.Image, ID: replacement.ImageID}
	}
	if err := c.guard.EnforcePreparedImages(images); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return state, nil
}
