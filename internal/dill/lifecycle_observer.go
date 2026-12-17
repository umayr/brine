package dill

import "context"

// LifecycleObserver is a control-plane journal, never execution authorization.
// The runner retains every source, protection, endpoint and ownership check.
// Factories are configured once before serving; nil observers are no-ops.
type LifecycleObserver interface {
	Started() error
	Finished(error)
}
type LifecycleObserverFactory func(context.Context, string, string) (LifecycleObserver, error)
type lifecycleObserverContextKey struct{}
type requestLifecycleObserverKey struct{}

// WithLifecycleObserver adds an observer scoped to one admitted request. It
// does not replace the server's existing observer or grant execution authority.
func WithLifecycleObserver(ctx context.Context, observer LifecycleObserver) context.Context {
	return context.WithValue(ctx, requestLifecycleObserverKey{}, observer)
}

type lifecycleObservers []LifecycleObserver

func (o lifecycleObservers) Started() error {
	for _, observer := range o {
		if err := observer.Started(); err != nil {
			return err
		}
	}
	return nil
}

func (o lifecycleObservers) Finished(err error) {
	for _, observer := range o {
		observer.Finished(err)
	}
}

func (r *Runner) observeLifecycle(ctx context.Context, path, action string) (context.Context, func(error), error) {
	var observers lifecycleObservers
	if observer, ok := ctx.Value(requestLifecycleObserverKey{}).(LifecycleObserver); ok {
		observers = append(observers, observer)
	}
	if r.ObserveLifecycle != nil {
		observer, err := r.ObserveLifecycle(ctx, path, action)
		if err != nil {
			return ctx, nil, err
		}
		if observer != nil {
			observers = append(observers, observer)
		}
	}
	if len(observers) == 0 {
		return ctx, func(error) {}, nil
	}
	return context.WithValue(ctx, lifecycleObserverContextKey{}, observers), observers.Finished, nil
}
func markLifecycleStarted(ctx context.Context) error {
	if observer, ok := ctx.Value(lifecycleObserverContextKey{}).(LifecycleObserver); ok {
		return observer.Started()
	}
	return nil
}

// Operation forwards evidence to observers that want it.
func (o lifecycleObservers) Operation(ev OperationEvidence) {
	for _, observer := range o {
		if recorder, ok := observer.(OperationObserver); ok {
			recorder.Operation(ev)
		}
	}
}

func recordOperation(ctx context.Context, ev OperationEvidence) {
	if observer, ok := ctx.Value(lifecycleObserverContextKey{}).(OperationObserver); ok {
		observer.Operation(ev)
	}
}
