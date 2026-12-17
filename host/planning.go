package host

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/umayr/dill/core"
	"github.com/umayr/dill/internal/config"
	"github.com/umayr/dill/internal/orchestrator"
	"github.com/umayr/dill/internal/plan"
	"github.com/umayr/dill/internal/secretfiles"
)

const redactedValue = "[redacted]"

// Plan evaluates the recipe and compares it with the engine. It changes
// nothing, takes no lock and records nothing. Failures are an [*Error].
//
// It computes what dill up --dry-run would, and never pulls. It refuses what
// Apply would refuse before its first change: a recipe for another engine
// ([ReasonInvalidConfig]), privileged services without AllowPrivileged,
// secret files that cannot be mounted and a stack a broker manages. A manual
// job that has not succeeded is not refused here.
//
// This version plans [Up] only.
func (h *Host) Plan(ctx context.Context, request Request) (Plan, error) {
	prepared, err := h.prepareUp(ctx, request)
	if err != nil {
		return Plan{}, err
	}
	return prepared.plan, nil
}

// preparedUp is a reviewed deployment: what to run and what it would do.
type preparedUp struct {
	plan     Plan
	engineID string
}

func (h *Host) prepareUp(ctx context.Context, request Request) (*preparedUp, error) {
	if err := checkUp(request); err != nil {
		return nil, err
	}
	recipe := *request.Recipe
	evaluator, path, err := prepare(h.pkl, recipe)
	if err != nil {
		return nil, err
	}
	cfg, err := config.Load(config.WithConfinedEvaluation(ctx, evaluator), path)
	if err != nil {
		found, err := invalidity(ctx, err, recipe, evaluator)
		if err != nil {
			return nil, err
		}
		return nil, &Error{Reason: found.Reason, Detail: found.Detail, Diagnostics: found.Diagnostics}
	}
	if cfg.Engine != "" && cfg.Engine != string(h.kind) {
		return nil, &Error{Reason: ReasonInvalidConfig, Detail: "the recipe is for " + cfg.Engine + ", not " + string(h.kind)}
	}
	cfg.Engine = string(h.kind)
	for _, name := range request.Services {
		if cfg.Services[name] == nil {
			return nil, &Error{Reason: ReasonInvalidRequest, Detail: "the recipe has no service " + name}
		}
	}
	stack := request.Stack
	if stack == "" {
		stack = cfg.Name
	}
	if stack == "" {
		stack = config.DerivedStackName(filepath.Join(recipe.Root, recipe.Entrypoint))
	}
	declaresFiles := config.HasSecretDeclarations(cfg)
	if declaresFiles && cfg.Name != "" && cfg.Name != stack {
		return nil, &Error{Reason: ReasonInvalidRequest, Detail: "a recipe with secrets cannot be given another stack name"}
	}
	values := knownValues(recipe.Variables, marshal(cfg))
	if err := config.ValidateContainerNames(cfg.Services, stack); err != nil {
		return nil, &Error{Reason: ReasonInvalidConfig, Detail: detail(err.Error(), values)}
	}
	if err := config.ValidateSecrets(cfg); err != nil {
		return nil, &Error{Reason: ReasonInvalidConfig, Detail: config.ErrSecretUnavailable.Error()}
	}
	files, err := h.secrets.Resolve(stack, cfg)
	if err != nil {
		return nil, h.unavailableFiles(ctx, stack, cfg)
	}
	ctx = config.WithSecretFiles(ctx, files)

	var (
		engine   orchestrator.Engine
		engineID string
		computed *plan.Plan
		live     []liveState
		liveErr  error
	)
	err = core.Deploy(ctx, cfg, core.DeployOptions{
		Stack:           stack,
		Services:        request.Services,
		NoDeps:          request.NoDeps,
		NoPrune:         !request.Prune,
		ForceRecreate:   request.ForceRecreate,
		PullPolicy:      string(request.Pull),
		AllowPrivileged: request.AllowPrivileged,
		DryRun:          true,
		// Deploy closes the engine it is given.
		Open: func(ctx context.Context, _ *core.Config) (core.DeployEngine, error) {
			opened, err := h.connect(ctx)
			if err != nil {
				return nil, err
			}
			check := func() error {
				var err error
				if engineID, err = h.identify(ctx, opened); err != nil {
					return err
				}
				if len(files.Mounts) > 0 {
					if err := orchestrator.CheckSecretFilesSupported(ctx, opened); err != nil {
						return err
					}
				}
				if declaresFiles {
					return orchestrator.RejectBrokerStack(ctx, opened, stack)
				}
				return nil
			}
			if err := check(); err != nil {
				opened.Close()
				return nil, err
			}
			engine = opened
			return opened, nil
		},
		Planned: func(p *core.Plan) {
			computed = p
			live, liveErr = observe(ctx, engine, cfg, stack, p)
		},
	})
	if err = cmp.Or(err, liveErr); err != nil {
		return nil, planError(ctx, err, values)
	}
	if computed == nil {
		return nil, &Error{Reason: ReasonInternal}
	}

	result := Plan{Stack: stack, Action: Up, Changes: changes(cfg, stack, computed, live), Hooks: []Hook{}}
	for _, hook := range computed.Hooks {
		result.Hooks = append(result.Hooks, Hook{Phase: hook.Phase, Job: hook.Job, Services: hook.Services, Manual: hook.Manual})
	}
	// Everything a reviewer's answer depends on. The keyed hash keeps the
	// values in it from being guessed.
	review := marshal(struct {
		Request Request
		Stack   string
		Engine  string
		Config  json.RawMessage
		Files   any
		Plan    *core.Plan
		Live    []liveState
	}{request, stack, engineID, marshal(cfg), files.Mounts, computed, live})
	if review == nil {
		return nil, &Error{Reason: ReasonInternal}
	}
	result.Digest = h.state.Sign(review)
	return &preparedUp{plan: result, engineID: engineID}, nil
}

// checkUp refuses fields that up does not have.
func checkUp(r Request) error {
	refuse := func(why string) error { return &Error{Reason: ReasonInvalidRequest, Detail: why} }
	switch {
	case r.Action == Stop || r.Action == Start || r.Action == Restart || r.Action == Down || r.Action == Remove || r.Action == Teardown || r.Action == Job:
		return &Error{Reason: ReasonUnsupported, Detail: "this version plans up only"}
	case r.Action != Up:
		return refuse("unknown action")
	case r.Recipe == nil:
		return refuse("up needs a recipe")
	case r.JobName != "" || r.RetryJob || r.ForceImageRemoval:
		return refuse("a field does not apply to up")
	case r.NoDeps && len(r.Services) == 0:
		return refuse("NoDeps needs Services")
	case r.Prune && len(r.Services) > 0:
		return refuse("Prune needs the whole stack")
	case r.Pull != PullAsConfigured && r.Pull != PullAlways && r.Pull != PullMissing && r.Pull != PullNever:
		return refuse("unknown pull policy")
	case r.Timeout < 0:
		return refuse("negative timeout")
	}
	return nil
}

// unavailableFiles reports the files a stack needs and cannot use.
func (h *Host) unavailableFiles(ctx context.Context, stack string, cfg *config.DillConfig) error {
	failure := &Error{Reason: ReasonSecretFileUnavailable}
	var grants []SecretGrant
	for _, need := range secretfiles.Requirements(cfg) {
		grant := SecretGrant{Name: need.Name, UID: need.Grant.UID, GID: need.Grant.GID, Mode: uint32(need.Grant.Mode)}
		if need.Conflict {
			failure.Secrets = append(failure.Secrets, SecretState{SecretGrant: grant, Status: SecretConflictingGrants})
			continue
		}
		grants = append(grants, grant)
	}
	states, err := h.SecretStatus(ctx, stack, grants)
	if err != nil {
		failure.Detail = "a stack with secrets is named with a lowercase letter followed by up to 62 lowercase letters, digits or '-'"
		return failure
	}
	for _, state := range states {
		if state.Status != SecretPresent {
			failure.Secrets = append(failure.Secrets, state)
		}
	}
	return failure
}

// liveState is what the engine had for one container when the plan was made.
type liveState struct {
	Name  string
	State string
	Live  *orchestrator.LiveConfig
}

// observe reads every container the plan speaks of.
func observe(ctx context.Context, engine orchestrator.Engine, cfg *config.DillConfig, stack string, p *plan.Plan) ([]liveState, error) {
	out := make([]liveState, 0, len(p.Changes))
	for _, change := range p.Changes {
		item := liveState{Name: containerName(cfg, stack, change)}
		live, err := engine.InspectConfig(ctx, item.Name)
		if errors.Is(err, orchestrator.ErrNotFound) {
			out = append(out, item)
			continue
		}
		if err != nil {
			return nil, err
		}
		status, err := engine.ServiceStatus(ctx, item.Name)
		if err != nil {
			return nil, err
		}
		if status != nil {
			item.State = status.State
		}
		item.Live = live
		out = append(out, item)
	}
	return out, nil
}

// containerName is the engine name of a change. A removal is of a container the
// recipe no longer has, and names it.
func containerName(cfg *config.DillConfig, stack string, change plan.Change) string {
	if change.Kind == plan.KindRemove {
		return change.Service
	}
	return cfg.Services[change.Service].EffectiveContainerName(stack, change.Service)
}

func changes(cfg *config.DillConfig, stack string, p *plan.Plan, live []liveState) []Change {
	out := []Change{}
	declared := func(kind ResourceKind, name, action string) {
		verb := VerbNone
		if strings.HasPrefix(action, "create") {
			verb = VerbCreate
		}
		out = append(out, Change{Resource: Resource{Kind: kind, Name: name}, Verb: verb})
	}
	for _, network := range p.Networks {
		declared(Network, network.Name, network.Action)
	}
	for _, volume := range p.Volumes {
		declared(Volume, volume.Name, volume.Action)
	}
	for i, change := range p.Changes {
		item := Change{Resource: Resource{Kind: Container, Name: live[i].Name, Service: change.Service}, Verb: VerbNone}
		switch change.Kind {
		case plan.KindCreate:
			item.Verb = VerbCreate
		case plan.KindRecreate:
			item.Verb = VerbRecreate
		case plan.KindRestart:
			item.Verb = VerbRestart
		case plan.KindRemove:
			item.Verb, item.Resource.Service = VerbRemove, ""
			if live[i].Live != nil {
				item.Resource.Service = live[i].Live.SystemLabels["dill.service"]
			}
		case plan.KindNoop:
			if stopped(live[i].State) && !ranToCompletion(cfg, change.Service, live[i].State) {
				item.Verb = VerbStart
			}
		}
		for _, diff := range change.Diffs {
			item.Fields = append(item.Fields, Field{Name: diff.Field, Before: diff.Before, After: diff.After,
				Redacted: diff.Before == redactedValue || diff.After == redactedValue})
		}
		out = append(out, item)
	}
	return out
}

func stopped(state string) bool { return state != "" && state != "running" }

// ranToCompletion reports a one-shot service that up leaves as it is: another
// waits for it to complete, and it has exited.
func ranToCompletion(cfg *config.DillConfig, service, state string) bool {
	if state != "exited" && state != "stopped" {
		return false
	}
	for _, other := range cfg.Services {
		if slices.Contains(other.DependsOn, service) && other.Conditions[service] == config.Completed {
			return true
		}
	}
	return false
}

// planError gives a failure met while planning its reason.
func planError(ctx context.Context, err error, values []string) error {
	var failure *Error
	switch {
	case ctx.Err() != nil:
		return contextError(ctx)
	case errors.As(err, &failure):
		return failure
	case errors.Is(err, orchestrator.ErrPrivilegeDenied):
		return &Error{Reason: ReasonPrivilegeRequired, Detail: detail(err.Error(), values)}
	case errors.Is(err, orchestrator.ErrOwnershipConflict):
		return &Error{Reason: ReasonOwnershipConflict, Detail: detail(err.Error(), values)}
	case errors.Is(err, orchestrator.ErrSecretFilesUnsupported):
		return &Error{Reason: ReasonSecretFilesUnsupported}
	// Compute and the broker check say only this of a stack a broker manages.
	case errors.Is(err, config.ErrSecretUnavailable):
		return &Error{Reason: ReasonBrokerManaged}
	}
	return &Error{Reason: ReasonEngineError, Detail: detail(err.Error(), values)}
}

// marshal returns nil for what cannot be encoded.
func marshal(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return data
}
