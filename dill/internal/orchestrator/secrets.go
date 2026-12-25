package orchestrator

import (
	"context"
	"errors"

	"github.com/umayr/brine/dill/internal/config"
)

const SecretEnabledLabel = "dill.secret-enabled"

// ReadError is a read of the engine that failed in DirectStartIDs. It is still
// config.ErrSecretUnavailable, the one answer the dill command gives, but a
// caller that can tell the difference sees the cause.
type ReadError struct{ Err error }

func (e *ReadError) Error() string        { return config.ErrSecretUnavailable.Error() }
func (e *ReadError) Unwrap() error        { return e.Err }
func (e *ReadError) Is(target error) bool { return target == config.ErrSecretUnavailable }

// DirectStartIDs classifies the entire selected existing set and verifies
// ownership before any mutation. Marker presence (including malformed values)
// blocks direct start/restart.
func DirectStartIDs(ctx context.Context, e Engine, stack string, services map[string]*config.Service, files *config.SecretFiles, full bool) (map[string]string, error) {
	for _, svc := range services {
		if svc != nil && svc.RequiresPrivilege() {
			return nil, privilegeError(svc)
		}
	}
	fail := func() (map[string]string, error) { return nil, config.ErrSecretUnavailable }
	for name, svc := range services {
		if _, _, err := secretMounts(files, name, svc); err != nil {
			return fail()
		}
	}
	listed, err := e.ListStack(ctx, stack)
	if err != nil {
		return nil, &ReadError{Err: err}
	}
	ids := map[string]string{}
	for _, name := range listed {
		live, err := e.InspectConfig(ctx, name)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, &ReadError{Err: err}
		}
		if err != nil || live == nil || live.ID == "" || CheckOwnership(name, stack, live.SystemLabels["dill.service"], live) != nil {
			return fail()
		}
		_, selected := services[live.SystemLabels["dill.service"]]
		if !full && !selected {
			continue
		}
		if _, marked := live.SystemLabels[SecretEnabledLabel]; marked {
			return fail()
		}
		if _, dangerous := config.DangerousCapability(live.CapAdd); live.Privileged || dangerous || live.PIDMode == "host" {
			return nil, ErrPrivilegeDenied
		}
		ids[name] = live.ID
	}
	for service, svc := range services {
		name := svc.EffectiveContainerName(stack, service)
		live, err := e.InspectConfig(ctx, name)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, &ReadError{Err: err}
		}
		if err != nil || live == nil || live.ID == "" || CheckOwnership(name, stack, service, live) != nil {
			return fail()
		}
		if _, marked := live.SystemLabels[SecretEnabledLabel]; marked {
			return fail()
		}
		if _, dangerous := config.DangerousCapability(live.CapAdd); live.Privileged || dangerous || live.PIDMode == "host" {
			return nil, ErrPrivilegeDenied
		}
		ids[name] = live.ID
	}
	return ids, nil
}
