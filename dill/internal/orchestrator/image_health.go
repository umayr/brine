package orchestrator

import (
	"context"
	"fmt"

	"github.com/containers/podman/v5/pkg/bindings/images"
)

// ImageHealthTest returns the HEALTHCHECK test of a local image, or nil when it
// defines none. It never pulls.
func (d *DockerEngine) ImageHealthTest(ctx context.Context, image string) ([]string, error) {
	data, _, err := d.cli.ImageInspectWithRaw(ctx, image)
	if err != nil {
		return nil, fmt.Errorf("inspect image %q: %w", image, err)
	}
	if data.Config == nil || data.Config.Healthcheck == nil {
		return nil, nil
	}
	return data.Config.Healthcheck.Test, nil
}

// ImageHealthTest returns the HEALTHCHECK test of a local image, or nil when it
// defines none. It never pulls.
func (p *PodmanEngine) ImageHealthTest(ctx context.Context, image string) ([]string, error) {
	data, err := images.GetImage(p.operationContext(ctx), image, nil)
	if err != nil {
		return nil, fmt.Errorf("inspect image %q: %w", image, err)
	}
	if data == nil || data.ImageData == nil {
		return nil, fmt.Errorf("inspect image %q returned no data", image)
	}
	if data.HealthCheck == nil {
		return nil, nil
	}
	return data.HealthCheck.Test, nil
}
