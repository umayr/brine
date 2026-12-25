package core

import (
	"context"
	"fmt"
	"reflect"

	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// DownEngine is the explicit engine capability needed for stack-wide cleanup.
// ListStack must return only names bearing this stack's managed labels. InspectConfig
// must return authoritative IDs and labels; mutation methods must accept IDs.
type DownEngine interface {
	ListStack(context.Context, string) ([]string, error)
	InspectConfig(context.Context, string) (*LiveConfig, error)
	StopService(context.Context, string) error
	RemoveService(context.Context, string) error
}

// DownEvent records an attempted phase. A nil error does not prove deletion:
// the resource may already be absent.
type DownEvent struct {
	Phase, Name string
	Err         error
}

// DownResult records attempts even when Down returns an error. It is not a
// transactional receipt or proof of the final engine state.
type DownResult struct{ Events []DownEvent }

func DownWithConfig(ctx context.Context, engine DownEngine, stack string, cfg *Config, progress func(string, string)) (DownResult, error) {
	var result DownResult
	if ctx == nil {
		return result, fmt.Errorf("context is required")
	}
	if engine == nil {
		return result, fmt.Errorf("down engine is required")
	}
	v := reflect.ValueOf(engine)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Ptr, reflect.Slice:
		if v.IsNil() {
			return result, fmt.Errorf("down engine is required")
		}
	}
	if stack == "" {
		return result, fmt.Errorf("stack name is required")
	}
	order, err := dag.NewRemovalOrder(cfg, stack)
	if err != nil {
		return result, err
	}
	err = dag.DownWithHookEvents(ctx, engine, stack, order, progress, func(i *orchestrator.RemovalIntent) (func() error, error) {
		return PrepareDownHooks(ctx, engine, i, cfg)
	}, func(phase, name string, err error) {
		result.Events = append(result.Events, DownEvent{Phase: phase, Name: name, Err: err})
	})
	return result, err
}
