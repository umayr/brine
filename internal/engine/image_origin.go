package engine

import (
	"context"
	"errors"

	"github.com/umayr/brine/internal/registrycheck"
)

// ImageOriginReader is an optional engine capability, not part of Engine: where
// an image was pulled from, and its platform.
type ImageOriginReader interface {
	ImageOrigin(ctx context.Context, id string) (registrycheck.Local, error)
}

func (e *DockerEngine) ImageOrigin(ctx context.Context, id string) (registrycheck.Local, error) {
	if e == nil || e.cli == nil {
		return registrycheck.Local{}, errors.New("no engine")
	}
	detail, err := e.cli.ImageInspect(ctx, id)
	if err != nil {
		return registrycheck.Local{}, err
	}
	local := registrycheck.Local{RepoDigests: detail.RepoDigests, OS: detail.Os, Architecture: detail.Architecture, Variant: detail.Variant}
	if detail.Config != nil {
		local.Source = detail.Config.Labels["org.opencontainers.image.source"]
	}
	return local, nil
}

// ImageOrigin forwards only the optional capability.
func (g *LifecycleGuard) ImageOrigin(ctx context.Context, id string) (registrycheck.Local, error) {
	if g != nil {
		if r, ok := g.Engine.(ImageOriginReader); ok {
			return r.ImageOrigin(ctx, id)
		}
	}
	return registrycheck.Local{}, errors.New("this engine cannot say where an image came from")
}
