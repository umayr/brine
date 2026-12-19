package engine

import (
	"context"
	"errors"
	"slices"
)

// SecretFilesSupported reports whether the engine can hold Dill secret files:
// it must be rootful and must not remap user namespaces. An engine that does
// not say, or cannot be asked, is reported as unsupported.
func (e *DockerEngine) SecretFilesSupported(ctx context.Context) (bool, error) {
	info, err := e.cli.Info(ctx)
	if err != nil {
		return false, err
	}
	for _, option := range info.SecurityOptions {
		if slices.Contains([]string{"name=rootless", "name=userns"}, option) {
			return false, nil
		}
	}
	return true, nil
}

// SecretFilesSupported asks the wrapped engine. One that cannot say is
// reported as unsupported.
func (g *LifecycleGuard) SecretFilesSupported(ctx context.Context) (bool, error) {
	if asker, ok := g.Engine.(interface {
		SecretFilesSupported(context.Context) (bool, error)
	}); ok {
		return asker.SecretFilesSupported(ctx)
	}
	return false, errors.New("engine did not report its security options")
}
