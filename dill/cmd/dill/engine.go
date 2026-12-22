package main

import (
	"context"
	"fmt"
	"os"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/log"
	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

func newEngine(ctx context.Context, engineName string, opts commandOptions) (orchestrator.Engine, error) {
	endpoint, err := localEngineSocket(opts)
	if err != nil {
		return nil, err
	}
	if opts.operation != nil && opts.operation.engine != nil {
		if opts.operation.engine.Adapter != engineName || opts.operation.endpoint != endpoint {
			return nil, usageError{"operation target changed"}
		}
		return opts.operation.engine, nil
	}
	var engine orchestrator.Engine
	// Checked before the engine is wrapped, which hides the adapter.
	checkFiles := func(engine orchestrator.Engine) error {
		if files, ok := config.SecretFilesFrom(ctx); ok && !files.Unread && files.Any() {
			return orchestrator.CheckSecretFilesSupported(ctx, engine)
		}
		return nil
	}
	if opts.operation != nil && opts.operation.coordination != nil {
		coord := opts.operation.coordination
		if coord.target == nil || coord.guard == nil || engineName != coord.target.Engine() || (coord.broker == nil && engineName != "docker") {
			return nil, usageError{"qualified target is not initialized"}
		}
		if coord.broker == nil {
			engine, err = orchestrator.NewDockerEngineWithClient(coordination.Endpoint, coord.target.Client())
		} else if engineName == "podman" {
			engine, err = orchestrator.NewBrokerPodmanEngine(ctx, coord.podman, opts.operation.config, coord.broker)
		} else {
			engine, err = orchestrator.NewBrokerDockerEngine(coord.target, opts.operation.config, coord.broker)
		}
		if err == nil {
			if err = checkFiles(engine); err != nil {
				return nil, err
			}
			if coord.broker == nil {
				// What a restore marks is looked for past the guardrails.
				coord.guard.adapter = engine
			}
			if coord.namedReadOnly {
				engine = orchestrator.DenyMutations(engine)
			}
			coord.guard.Engine = engine
			engine = coord.guard
		}
	} else {
		engine, err = engineFactory(ctx, engineName, endpoint)
		if err == nil {
			if err = checkFiles(engine); err != nil {
				_ = engine.Close()
			}
		}
	}
	if err != nil {
		return nil, err
	}
	if s := opts.secretFiles; s != nil && s.stack != "" {
		if err := orchestrator.RejectBrokerStack(ctx, engine, s.stack); err != nil {
			if opts.operation == nil {
				_ = engine.Close()
			}
			return nil, err
		}
	}
	if opts.operation != nil {
		opts.operation.engine = &operation.Engine{Engine: engine, Recorder: opts.operation.recorder, Adapter: engineName, Borrowed: true}
		opts.operation.endpoint = endpoint
		return opts.operation.engine, nil
	}
	return engine, nil
}

var engineFactory = defaultEngineFactory

func defaultEngineFactory(ctx context.Context, engineName, endpoint string) (orchestrator.Engine, error) {
	switch engineName {
	case "docker":
		if endpoint != "" {
			return orchestrator.NewDockerEngineAt(endpoint)
		}
		return orchestrator.NewDockerEngine()
	case "podman", "":
		if endpoint != "" {
			return orchestrator.NewPodmanEngine(ctx, endpoint)
		}
		return newPodmanEngine(ctx)
	default:
		return nil, usageError{"unknown engine " + engineName + " (supported: podman, docker)"}
	}
}

func newPodmanEngine(ctx context.Context) (orchestrator.Engine, error) {
	socket := os.Getenv("PODMAN_SOCKET")
	if socket == "" {
		socket = podmanSocket(ctx)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	logger.Debug("connecting to podman", "socket", socket)
	return orchestrator.NewPodmanEngine(ctx, socket)
}

// ownedServiceID resolves the configured name, verifies labels, and binds the
// subprocess to the inspected immutable ID rather than a reusable name.
func ownedServiceID(ctx context.Context, engine orchestrator.Engine, stack, service string, svc *config.Service) (string, error) {
	name := svc.EffectiveContainerName(stack, service)
	id, err := orchestrator.OwnedID(ctx, engine, name, stack, service)
	if err != nil {
		return "", err
	}
	if id == "" {
		return "", fmt.Errorf("service %q: %w: %s", service, orchestrator.ErrNotFound, name)
	}
	return id, nil
}

// engineCommand pins subprocesses to the endpoint used by the SDK. Global
// flags precede the subcommand and override separately selected CLI contexts.
func engineCommand(e orchestrator.Engine, args ...string) (string, []string) {
	binary := engineBinary(e)
	if target, ok := e.(interface{ CLIEndpoint() string }); ok && target.CLIEndpoint() != "" {
		flag := "--url"
		if binary == "docker" {
			flag = "--host"
		}
		args = append([]string{flag, target.CLIEndpoint()}, args...)
	}
	return binary, args
}

func engineBinary(e orchestrator.Engine) string {
	if named, ok := e.(interface{ EngineName() string }); ok {
		return named.EngineName()
	}
	switch e.(type) {
	case *orchestrator.DockerEngine:
		return "docker"
	default:
		return "podman"
	}
}
