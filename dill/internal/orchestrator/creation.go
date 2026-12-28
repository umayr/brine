package orchestrator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/log"
)

// creation is a container that an adapter makes for a service. The first fields
// are what is asked; the rest is what both adapters read of it alike.
type creation struct {
	name, stack string
	svc         *config.Service
	options     StartOptions
	probe       string // with it, the service is only tried, as a container of this name

	container, image string
	secrets          []config.ResolvedSecret
	secretTarget     string
	// As the recipe has them, or through the helper of secret variables.
	entrypoint, command []string
	files               []config.ResolvedSecret // secrets, and the helper
	ports               []config.PortBinding
	volumes             []config.VolumeMount
	resources           config.ResourceLimits
	networks            []config.ResolvedNetwork
}

// authorize refuses a service that may not run on the engine as it is.
func (c *creation) authorize(ctx context.Context, engine Engine) (err error) {
	if c.secrets, c.secretTarget, err = secretMounts(c.options.Files, c.name, c.svc); err != nil {
		return err
	}
	if len(c.secrets) > 0 {
		if err := engine.SecretFilesSupported(ctx); err != nil {
			return err
		}
	}
	if c.svc.RequiresPrivilege() && c.options.Privilege.engine != engine {
		return privilegeError(c.svc)
	}
	for key := range c.svc.Labels {
		if strings.HasPrefix(key, config.SystemLabelPrefix) {
			return config.ErrSecretUnavailable
		}
	}
	return nil
}

// through settles the entrypoint and command, and what is mounted beside the
// volumes. A probe runs nothing, and needs no helper.
func (c *creation) through(ctx context.Context, engine Engine) error {
	c.entrypoint, c.command, c.files = c.svc.Entrypoint, c.svc.Command, c.secrets
	if c.probe != "" {
		return nil
	}
	helper, err := throughHelper(ctx, engine, c.image, c.entrypoint, c.command, c.secrets)
	if err != nil {
		return c.failed(err)
	}
	if helper != nil {
		c.entrypoint, c.command = helper.entrypoint, helper.command
		c.files = append(slices.Clone(c.secrets), helper.mount)
	}
	return nil
}

// read normalizes the service's settings.
func (c *creation) read() (err error) {
	c.container, c.image = c.svc.EffectiveContainerName(c.stack, c.name), cmp.Or(c.svc.PinnedImage, c.svc.Image)
	logger.Debug("starting service", "service", c.name, "image", c.svc.Image)
	if c.ports, err = config.NormalizePorts(c.svc.Ports); err != nil {
		return c.failed(err)
	}
	if c.volumes, err = c.svc.NormalizedVolumes(); err != nil {
		return c.failed(err)
	}
	if c.resources, err = config.NormalizeResources(c.svc); err != nil {
		return c.failed(err)
	}
	return nil
}

func (c *creation) failed(err error) error { return fmt.Errorf("service %s: %w", c.name, err) }

func (c *creation) labels() (map[string]string, error) {
	hash, err := config.SecretServiceConfigHash(c.stack, c.name, c.svc, c.secretTarget, c.secrets)
	if err != nil {
		return nil, c.failed(err)
	}
	labels := map[string]string{
		"dill.managed":     "true",
		"dill.service":     c.name,
		"dill.stack":       c.stack,
		"dill.config-hash": hash,
	}
	if c.svc.DownHookDigest != "" {
		labels["dill.down-hooks-sha256"] = c.svc.DownHookDigest
	}
	if c.secretTarget == config.SecretFileTarget {
		labels[SecretFilesLabel] = "1"
	}
	if len(c.svc.CarriedVolumes) > 0 {
		labels[CarriedVolumesLabel] = "1"
	}
	maps.Copy(labels, c.svc.Labels)
	return labels, nil
}

// joinNetworks settles the networks the container joins, and has those that the
// recipe declares made. A probe joins none.
func (c *creation) joinNetworks(ctx context.Context, engine Engine) (err error) {
	if c.networks, err = c.svc.ResolveNetworks(c.stack, c.name); err != nil {
		return c.failed(err)
	}
	if len(c.networks) > 0 {
		if err := engine.CheckNetworkAttachments(c.name, len(c.networks)); err != nil {
			return err
		}
	}
	if c.probe != "" {
		return nil
	}
	if len(c.networks) > 0 {
		if err := engine.EnsureAddressedNetworks(ctx, c.stack, c.networks); err != nil {
			return c.failed(err)
		}
	}
	if c.svc.NetworkOwner != "" && c.svc.NamespaceID == "" {
		return errors.New("network namespace owner ID required")
	}
	return nil
}

// notCreated is the failure of a create, after which the container may be there.
func (c *creation) notCreated(err error) error {
	return propagationRejected(c.name, c.volumes, fmt.Errorf("create %s: outcome may be unknown; container %q may be retained: %w", c.name, c.container, err))
}

// start starts the created container. One that does not start is removed,
// unless the data it carries is on no other: that one is stopped and kept.
func (c *creation) start(ctx context.Context, engine Engine, id string, start func() error, remove func(context.Context, string) error) (string, error) {
	keep := len(c.svc.CarriedVolumes) > 0 && !c.svc.CarriedHeld
	if keep {
		remove = nil
	}
	if err := startCreated(ctx, ctx, c.name, c.container, id, func() error {
		if err := c.options.beforeStart(ctx, id); err != nil {
			return err
		}
		return propagationRejected(c.name, c.volumes, start())
	}, remove); err != nil {
		if keep {
			stopKept(ctx, func(ctx context.Context) error { return engine.StopService(ctx, id) })
			return "", &KeptError{err}
		}
		return "", err
	}
	logger.Debug("container started", "service", c.name, "id", id[:12])
	return id, nil
}
