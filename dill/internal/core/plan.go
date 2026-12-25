package core

import (
	"context"
	"errors"
	"fmt"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
)

// Config and Service describe evaluated Dill configuration. These types are
// shared with the CLI; callers constructing them must provide normalized Pkl
// equivalents, including BaseDir for relative mounts.
type Config = config.DillConfig
type VolumeDeclaration = config.VolumeDeclaration
type VolumeOwnership = config.VolumeOwnership

const (
	VolumeManaged  = config.VolumeManaged
	VolumeExternal = config.VolumeExternal
)

type Service = config.Service
type HealthCheck = config.HealthCheck
type SecretRequirement = config.SecretRequirement
type SecretGrant = config.SecretGrant

// LiveConfig is the engine's observed container configuration.
type LiveConfig = orchestrator.LiveConfig

// ErrNotFound signals that an inspected container does not exist.
var ErrNotFound = orchestrator.ErrNotFound

// PlanSource is the read-only capability required to compute a plan.
// InspectConfig must return current ownership labels for each existing container,
// including orphan candidates: ListStack alone does not prove ownership.
type PlanSource = plan.Source

// Plan, Change, FieldDiff and ChangeKind describe the shared CLI plan.
type Plan = plan.Plan
type Change = plan.Change
type FieldDiff = plan.FieldDiff
type ChangeKind = plan.ChangeKind

const (
	Create   = plan.KindCreate
	Recreate = plan.KindRecreate
	Remove   = plan.KindRemove
	Noop     = plan.KindNoop
)

// ErrSecretPlanningUnsupported indicates that the public planning API cannot
// authorize file-secret delivery. It never falls back to unchecked planning.
var ErrSecretPlanningUnsupported = errors.New("file-secret planning is unsupported by core")

// ComputePlan computes the same ordinary read-only plan as the CLI. It does
// not authorize file-secret plans or deployments. The source remains owned by
// the caller. Stack selection and endpoint authorization are caller duties.
func ComputePlan(ctx context.Context, cfg *Config, source PlanSource, stack string) (*Plan, error) {
	if cfg == nil || source == nil {
		return nil, errors.New("config and plan source are required")
	}
	if config.RejectUnresolvedSecretDelivery(ctx, cfg) != nil {
		return nil, ErrSecretPlanningUnsupported
	}
	if err := config.ValidateRuntime(cfg); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if err := config.ValidateContainerNames(cfg.Services, stack); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	p, err := plan.Compute(ctx, cfg, source, stack)
	if err != nil {
		return nil, err
	}
	if err := plan.PropagateReplacements(p, cfg.Services, nil); err != nil {
		return nil, err
	}
	p.PopulateHooks(cfg)
	return p, nil
}
