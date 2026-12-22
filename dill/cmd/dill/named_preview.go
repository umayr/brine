package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/umayr/brine/dill/internal/brokersecret"
	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
	"github.com/umayr/brine/dill/internal/preflight"
	"github.com/umayr/brine/dill/internal/prepared"
)

var finishNamedSession = func(s *coordination.Session, outcome, effects string) error {
	return s.Finish(outcome, effects)
}

// finalizeNamedPreview buffers a possible successful review before publishing
// its terminal journal entry. It never exposes rows after a cleanup failure.
func finalizeNamedPreview(out io.Writer, r preflight.Result, state *operationState, code int) error {
	c := state.coordination
	buffer := func(exit int) ([]byte, error) {
		if state.broker != nil {
			return r.BufferBroker(exit)
		}
		return r.Buffer(exit)
	}
	if c != nil && c.operationID != "" {
		r.OperationID = c.operationID
	}
	cancelSuccess := func() {
		if r.Outcome == "succeeded" && state.ctx != nil && state.ctx.Err() != nil {
			r.Withdraw()
			r.Outcome, code = "cancelled", 1
			r.Errors = append(r.Errors, preflight.FixedError("CANCELLED"))
		}
	}
	// Cancellation can already be known at entry or become known during a
	// successful transport close. Only change a prospective success; never
	// replace an earlier primary failure or rewrite a published terminal.
	cancelSuccess()
	var candidate []byte
	if r.Outcome == "succeeded" {
		validate := r.Validate
		if state.broker != nil {
			validate = r.ValidateBroker
		}
		if err := validate(0); err != nil {
			r.Withdraw()
			r.Outcome, code = "failed", 1
			r.Errors = append(r.Errors, preflight.FixedError("PREFLIGHT_UNAVAILABLE"))
		} else {
			var err error
			candidate, err = buffer(0)
			if err != nil {
				r.Withdraw()
				r.ResourcesTruncated = true
				r.Outcome, code = "failed", 1
				r.Errors = append(r.Errors, preflight.FixedError("PREFLIGHT_LIMIT_EXCEEDED"))
			}
		}
	}
	closeErr := state.releaseEngine()
	if c != nil {
		closeErr = errors.Join(closeErr, c.closeTransport())
	}
	cancelSuccess()
	if closeErr != nil {
		r.Withdraw()
		r.Outcome = "unknown"
		code = 1
		r.CoordinationEffects = "none"
		if c != nil && c.namedStateAttempted {
			r.CoordinationEffects = "unknown"
		}
		r.Errors = append(r.Errors, preflight.FixedError("ENGINE_CLOSE_FAILED"))
	}
	if c != nil && c.session != nil {
		cancelSuccess()
		journalOutcome, journalEffects := r.Outcome, "none"
		if journalOutcome == "unknown" {
			journalEffects = "unknown"
		}
		if err := finishNamedSession(c.session, journalOutcome, journalEffects); err != nil {
			r.Withdraw()
			r.Outcome = "unknown"
			r.CoordinationEffects = "unknown"
			code = 1
			r.Errors = append(r.Errors, preflight.FixedError("COORDINATION_COMMIT_FAILED"))
		}
	}
	if c != nil {
		if err := c.close(); err != nil {
			r.Withdraw()
			r.Outcome = "unknown"
			r.CoordinationEffects = "unknown"
			code = 1
			r.Errors = append(r.Errors, preflight.FixedError("COORDINATION_RELEASE_FAILED"))
		}
	}
	if r.Outcome != "succeeded" {
		var err error
		candidate, err = buffer(code)
		if err != nil {
			return protocolExit{1}
		}
	}
	if n, err := out.Write(candidate); err != nil || n != len(candidate) {
		return protocolExit{1}
	}
	if code != 0 {
		return protocolExit{code}
	}
	return nil
}

// runNamedPreview is deliberately separate from operation/1: it proves engine
// none while retaining the existing conservative metadata journal axes.
func runNamedPreview(ctx context.Context, args []string, out io.Writer) error {
	return runNamedPreviewScoped(ctx, args, out, nil, nil, nil)
}
func runNamedPreviewScoped(ctx context.Context, args []string, out io.Writer, broker *brokersecret.Materialized, cfgInput *config.DillConfig, planOut **plan.Plan, profiles ...*coordination.BrokerProfile) error {
	return runNamedPreviewInvocation(ctx, args, out, broker, cfgInput, planOut, nil, profiles...)
}

type namedPreparedCapture struct {
	owned operation.ManagedExpectation
	bound prepared.BoundUpdate
}

// captureNamedPreparedUpdate is internal: ownership must come from the agent's
// journal. No route or command exposes this evidence or persists a candidate.
func captureNamedPreparedUpdate(ctx context.Context, args []string, owned operation.ManagedExpectation) (prepared.BoundUpdate, error) {
	capture := namedPreparedCapture{owned: owned}
	if err := runNamedPreviewInvocation(ctx, args, io.Discard, nil, nil, nil, &capture); err != nil {
		return prepared.BoundUpdate{}, err
	}
	return capture.bound, nil
}

func runNamedPreviewInvocation(ctx context.Context, args []string, out io.Writer, broker *brokersecret.Materialized, cfgInput *config.DillConfig, planOut **plan.Plan, capture *namedPreparedCapture, profiles ...*coordination.BrokerProfile) error {
	restore := silenceSecretLogs()
	defer restore()
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return protocolExit{1}
	}
	r := preflight.NewResult("op_"+hex.EncodeToString(random[:]), "")
	state := &operationState{recorder: &operation.Recorder{}, broker: broker, config: cfgInput}
	fail := func(code int, outcome, reason string) error {
		r.Outcome = outcome
		r.Withdraw()
		r.Errors = append(r.Errors, preflight.FixedError(reason))
		if reason == "SECRET_UNAVAILABLE" {
			r.Target = nil
			r.Stack = ""
		}
		return finalizeNamedPreview(out, r, state, code)
	}
	profile, profileErr := scopedBrokerProfile(broker, profiles)
	if profileErr != nil {
		return fail(2, "invalid_input", "INVALID_TARGET")
	}
	inv, reason := preflight.ParseInvocation(args, false)
	if broker != nil {
		inv, reason = preflight.ParseBrokerInvocation(args, false)
	}
	r.Operation = inv.Operation
	if reason != "" {
		return fail(2, "invalid_input", reason)
	}
	if !qualifiedNativeHost() || (capture != nil && (broker != nil || inv.Operation != "up" || inv.Source != "brine" || !inv.NoPrune || inv.ForceRecreate || inv.Pull != "never" || capture.owned.Mode != "update" || !capture.owned.Valid())) {
		return fail(2, "invalid_input", "UNSUPPORTED_PREFLIGHT")
	}
	opts := commandOptions{ConfigFile: inv.ConfigFile, ConfigFileSet: true, StackName: inv.Stack, StackNameSet: true, Engine: inv.Engine, EngineSocket: inv.Socket, EngineSocketSet: true, Timeout: inv.Timeout, Quiet: true, ForceRecreate: inv.ForceRecreate, NoPrune: inv.NoPrune, operation: state}
	endpoint, err := localEngineSocket(opts)
	if err != nil {
		return fail(2, "invalid_input", "INVALID_TARGET")
	}
	opts.EngineSocket = endpoint
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, inv.Timeout)
	defer cancel()
	state.ctx = ctx
	if ctx.Err() != nil {
		return fail(1, "cancelled", "CANCELLED")
	}
	if broker == nil {
		opts.secretFiles = &secretFileState{}
	}
	cfg, err := loadConfig(ctx, opts)
	// Saved updates support mount-free stacks only.
	if errors.Is(err, config.ErrSecretUnavailable) || (capture != nil && config.HasSecretDeclarations(cfg)) {
		return fail(1, "failed", "SECRET_UNAVAILABLE")
	}
	if err != nil {
		var invalid *config.InvalidError
		if errors.As(err, &invalid) {
			return fail(2, "invalid_input", "CONFIG_INVALID")
		}
		if ctx.Err() != nil {
			return fail(1, "cancelled", "CANCELLED")
		}
		return fail(1, "failed", "EVALUATION_FAILED")
	}
	if err = config.ValidateRuntime(cfg); err != nil {
		return fail(2, "invalid_input", "CONFIG_INVALID")
	}
	if broker == nil {
		if inv.Operation == "stop" || inv.Operation == "down" {
			ctx = opts.filelessContext(ctx, cfg)
		} else if ctx, err = resolveSecretFiles(ctx, opts, cfg); err != nil {
			return fail(1, "failed", "SECRET_UNAVAILABLE")
		}
		state.ctx = ctx
	}
	if namedDeclaredLimitExceeded(cfg, inv.Stack) {
		r.ResourcesTruncated = true
		return fail(1, "failed", "PREFLIGHT_LIMIT_EXCEEDED")
	}
	var preparedInput prepared.UpdateInput
	if capture != nil {
		preparedInput, err = prepared.ProjectUpdateInput(cfg, inv.Stack)
		if err != nil {
			return fail(2, "invalid_input", "CONFIG_INVALID")
		}
	}
	// Use an effective copy for the same supported never-pull profile as prepare,
	// without replacing any desired image reference or service hash provenance.
	effective := *cfg
	effective.Services = make(map[string]*config.Service, len(cfg.Services))
	for name, svc := range cfg.Services {
		if svc == nil {
			return fail(2, "invalid_input", "CONFIG_INVALID")
		}
		copy := *svc
		if inv.Operation != "up" || inv.Pull == "never" {
			copy.PullPolicy = "never"
		}
		effective.Services[name] = &copy
	}
	if broker == nil {
		err = orchestrator.ValidateDisposableProfile(ctx, &effective)
	} else {
		err = orchestrator.ValidateBrokerConfig(&effective, broker)
	}
	if err != nil {
		return fail(2, "invalid_input", "CONFIG_INVALID")
	}
	state.config = cfg
	c := &operationCoordination{options: coordinationOptions{directory: inv.StateDir, layout: inv.Layout, daemonID: inv.DaemonID, source: inv.Source}, collectNamed: true, namedReadOnly: true, broker: broker}
	c.options.profile = profile
	state.coordination = c
	err = c.prepare(ctx, opts, cfg, inv.Operation, inv.Pull)
	if c.target != nil {
		r.Target = &preflight.Target{Engine: c.target.Engine(), EndpointDigest: operation.Digest(inv.Socket), QualifiedIdentityDigest: "sha256:" + c.target.Identity()}
		r.Stack = inv.Stack
		if broker != nil {
			r.Target.EndpointDigest = broker.Scope().EndpointDigest
		}
	}
	if c.namedStateAttempted {
		r.CoordinationEffects = "unknown"
	}
	if c.session != nil {
		r.CoordinationEffects = "written"
	}
	if err != nil {
		if errors.Is(err, config.ErrSecretUnavailable) {
			return fail(1, "failed", "SECRET_UNAVAILABLE")
		}
		if ctx.Err() != nil {
			return fail(1, "cancelled", "CANCELLED")
		}
		if c.target == nil {
			var invalid usageError
			if errors.As(err, &invalid) {
				return fail(2, "invalid_input", "CONFIG_INVALID")
			}
			return fail(1, "failed", "QUALIFICATION_FAILED")
		}
		if c.session == nil {
			return fail(1, "unknown", "COORDINATION_UNAVAILABLE")
		}
		return fail(1, "failed", "PREFLIGHT_UNAVAILABLE")
	}
	scope, err := c.state.NamedPreflightScope()
	if err != nil {
		return fail(1, "failed", "PREFLIGHT_UNAVAILABLE")
	}
	var selection preflight.Selection
	var selectionDigest string
	if broker == nil {
		_, selection, err = produceNamedCapture(ctx, inv, &effective, c.namedInventory, *r.Target, scope)
		if err == nil {
			selectionDigest, err = selection.Digest()
		}
	} else {
		var capture *namedCapture
		var selected preflight.BrokerSelection
		capture, selected, err = produceBrokerCapture(ctx, inv, &effective, c.namedInventory, *r.Target, scope, broker)
		selection = selected.Named
		if err == nil {
			selectionDigest, err = selected.Digest()
		}
		if err == nil && planOut != nil {
			*planOut = cloneNamedPlan(capture.upPlan)
		}
	}
	if errors.Is(err, config.ErrSecretUnavailable) {
		return fail(1, "failed", "SECRET_UNAVAILABLE")
	}
	if err != nil {
		return fail(1, "failed", "PREFLIGHT_UNAVAILABLE")
	}

	r.InputDigest = &selection.InputDigest
	r.SelectionDigest = &selectionDigest
	r.Resources = selection.Resources
	r.Coverage = selection.Coverage
	r.Outcome = "succeeded"
	r.CoordinationEffects = "written"
	var bound prepared.BoundUpdate
	if capture != nil {
		// Read native evidence before finalization releases the transport and
		// stack/resource locks; never qualify a separate engine connection.
		bound, err = prepared.BindNativeDockerUpdate(ctx, c.target, preparedInput, r, capture.owned)
		if err != nil {
			return fail(1, "failed", "PREFLIGHT_UNAVAILABLE")
		}
	}
	if err := finalizeNamedPreview(out, r, state, 0); err != nil {
		return err
	}
	if capture != nil {
		capture.bound = bound
	}
	return nil
}
