package orchestrator

import (
	"context"
	"errors"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
)

// SecretFilesLabel marks a container that mounts target secret files. It is
// deliberately not SecretEnabledLabel, which keeps meaning broker delivery.
const SecretFilesLabel = "dill.secret-files"

// The labels a secret broker put on the containers it created. Nothing writes
// them any more; a container that carries one is still refused.
const (
	BrokerRegistrationLabel = "dill.broker-registration"
	BrokerGenerationLabel   = "dill.broker-generation"
	BrokerHandleLabel       = "dill.broker-handle"
)

// ErrSecretFilesUnsupported: file ownership means nothing to the container
// unless the engine is rootful and does not remap users.
var ErrSecretFilesUnsupported = errors.New("SECRET_FILES_UNSUPPORTED: secret files need a rootful engine without user namespace remapping")

// CheckSecretFilesSupported fails unless the engine can mount secret files.
func CheckSecretFilesSupported(ctx context.Context, engine Engine) error {
	checker, ok := engine.(interface{ secretFilesSupported(context.Context) error })
	if !ok {
		return ErrSecretFilesUnsupported
	}
	return checker.secretFilesSupported(ctx)
}

// RejectBrokerStack keeps broker-managed stacks on the broker path: none of
// their containers may be handled through a file-secret configuration.
func RejectBrokerStack(ctx context.Context, engine Engine, stack string) error {
	names, err := engine.ListStack(ctx, stack)
	if err != nil {
		return err
	}
	for _, name := range names {
		live, err := engine.InspectConfig(ctx, name)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil || live == nil {
			return config.ErrSecretUnavailable
		}
		for _, label := range []string{SecretEnabledLabel, BrokerRegistrationLabel, BrokerGenerationLabel, BrokerHandleLabel} {
			if _, marked := live.SystemLabels[label]; marked {
				return config.ErrSecretUnavailable
			}
		}
	}
	return nil
}

// secretMounts returns the mounts an entry point authorized for a
// service that declares secrets.
func secretMounts(ctx context.Context, name string, svc *config.Service) ([]config.ResolvedSecret, string, error) {
	if svc == nil {
		return nil, "", config.ErrSecretUnavailable
	}
	if len(svc.Secrets) == 0 {
		return nil, "", nil
	}
	files, ok := config.SecretFilesFrom(ctx)
	if !ok || files.Unread || len(files.Mounts[name]) != len(svc.Secrets) {
		return nil, "", config.ErrSecretUnavailable
	}
	return files.Mounts[name], config.SecretFileTarget, nil
}

// withoutSecretFiles hides resolved secret files from profile checks that only
// know ordinary storage.
func withoutSecretFiles(ctx context.Context, cfg *config.DillConfig) *config.DillConfig {
	files, ok := config.SecretFilesFrom(ctx)
	if !ok || cfg == nil {
		return cfg
	}
	out := *cfg
	out.Secrets = nil
	out.Services = make(map[string]*config.Service, len(cfg.Services))
	for name, svc := range cfg.Services {
		if svc != nil && len(files.Mounts[name]) == len(svc.Secrets) {
			cp := *svc
			cp.Secrets = nil
			svc = &cp
		}
		out.Services[name] = svc
	}
	return &out
}

func (d *DockerEngine) secretFilesSupported(ctx context.Context) error {
	info, err := d.cli.Info(ctx)
	if err != nil {
		return err
	}
	if info.OSType != "linux" || len(info.SecurityOptions) == 0 {
		return ErrSecretFilesUnsupported
	}
	for _, option := range info.SecurityOptions {
		if o := strings.ToLower(option); strings.Contains(o, "rootless") || strings.Contains(o, "name=userns") {
			return ErrSecretFilesUnsupported
		}
	}
	return nil
}

func (p *PodmanEngine) secretFilesSupported(ctx context.Context) error {
	rootless, err := p.rootless(ctx)
	if err != nil {
		return err
	}
	if rootless {
		return ErrSecretFilesUnsupported
	}
	return nil
}
