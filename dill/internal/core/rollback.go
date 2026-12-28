package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/dag"
	logger "github.com/umayr/brine/dill/internal/log"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
)

// RolledBackError is a failed deployment after which every container it
// replaced is back.
type RolledBackError = dag.RolledBackError

// RollbackError is a failed deployment whose previous containers could not all
// be put back. The stack needs inspection.
type RollbackError = dag.RollbackError

// Previous is a container an interrupted update left set aside.
type Previous = dag.Previous

// Taken is a container Dill did not make that gives way to a service's.
type Taken = dag.Taken

// Made is a container a take-over creates.
type Made = dag.Made

// SplitGone is [dag.SplitGone].
func SplitGone(ctx context.Context, engine orchestrator.Engine, found []Previous) (left, gone []Previous, err error) {
	return dag.SplitGone(ctx, engine, found)
}

// ErrRollbackUnsupported means a deployment asked for a rollback that putting
// containers back could not give. Nothing was changed.
var ErrRollbackUnsupported = errors.New("this update cannot be rolled back")

// checkRollback refuses, before any change to the stack, what restoring
// containers does not undo.
func checkRollback(cfg *Config, p *plan.Plan) error {
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrRollbackUnsupported, fmt.Sprintf(format, args...))
	}
	owns := map[string]string{}
	for name, svc := range cfg.Services {
		if svc.NetworkOwner != "" {
			owns[svc.NetworkOwner] = name
		}
	}
	var writable []string
	for _, ch := range p.Changes {
		if ch.Kind == plan.KindRemove {
			return refuse("it removes %s", ch.Service)
		}
		if ch.Kind != plan.KindRecreate && ch.Kind != plan.KindCreate {
			continue
		}
		svc := cfg.Services[ch.Service]
		if svc == nil {
			return refuse("service %q is not in the configuration", ch.Service)
		}
		if ch.Kind == plan.KindRecreate {
			if why := sharedNetwork(ch.Service, svc, owns); why != "" {
				return refuse("%s", why)
			}
			mounts, err := svc.NormalizedVolumes()
			if err != nil {
				return fmt.Errorf("service %q: %w", ch.Service, err)
			}
			if slices.ContainsFunc(mounts, func(v config.VolumeMount) bool { return !v.ReadOnly && v.Type != "tmpfs" }) {
				writable = append(writable, ch.Service)
			}
		}
		for _, phase := range []string{"beforeUp", "afterUp"} {
			if jobs := config.MatchedJobs(svc.Hooks, phase, ch.Kind.HookChange()); len(jobs) > 0 {
				return refuse("service %q runs job %q, whose effects stay", ch.Service, jobs[0])
			}
		}
	}
	if len(writable) > 0 {
		slices.Sort(writable)
		logger.Warn("a rollback restores containers, not data: back up first if the new version changes its data", "services", strings.Join(writable, ", "))
	}
	return nil
}

func sharedNetwork(name string, svc *config.Service, owns map[string]string) string {
	if consumer := owns[name]; consumer != "" {
		return fmt.Sprintf("service %q shares its network with %q", name, consumer)
	}
	if svc.NetworkOwner != "" {
		return fmt.Sprintf("service %q uses the network of %q", name, svc.NetworkOwner)
	}
	return ""
}

// ReplaceRefusal says why replacing a service that has a container cannot be
// rolled back, as a deployment with Rollback would refuse it, or "".
func ReplaceRefusal(cfg *Config, name string) string {
	svc := cfg.Services[name]
	if svc == nil {
		return ""
	}
	owns := map[string]string{}
	for other, s := range cfg.Services {
		if s.NetworkOwner != "" {
			owns[s.NetworkOwner] = other
		}
	}
	if why := sharedNetwork(name, svc, owns); why != "" {
		return why
	}
	for _, phase := range []string{"beforeUp", "afterUp"} {
		if jobs := config.MatchedJobs(svc.Hooks, phase, plan.KindRecreate.HookChange()); len(jobs) > 0 {
			return fmt.Sprintf("service %q runs job %q, whose effects stay", name, jobs[0])
		}
	}
	return ""
}

// FindPrevious lists the containers of a stack that updates set aside. While an
// update runs it lists that update's, so the caller must hold the stack's lock.
func FindPrevious(ctx context.Context, engine DeployEngine, stack string) ([]Previous, error) {
	return dag.FindPrevious(ctx, engine, stack)
}

// Recover settles what [FindPrevious] found. With current, the replacements
// stay and the previous containers are removed, refused unless every service
// has a replacement. Otherwise the replacements are removed and the previous
// containers put back.
func Recover(ctx context.Context, engine DeployEngine, stack string, found []Previous, current bool) error {
	return dag.Whole(ctx, dag.StopGrace(nil, nil), func(ctx context.Context) error {
		return dag.RecoverUpdate(ctx, engine, stack, found, current)
	})
}
