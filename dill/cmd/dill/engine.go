package main

import (
	"context"
	"fmt"
	"os"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/log"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// newEngine opens an engine that can mount files, if there are any.
func newEngine(ctx context.Context, engineName string, opts commandOptions, files *config.SecretFiles) (orchestrator.Engine, error) {
	endpoint, err := localEngineSocket(opts)
	if err != nil {
		return nil, err
	}
	engine, err := engineFactory(ctx, engineName, endpoint)
	if err != nil {
		return nil, err
	}
	orchestrator.SetNetworkRange(engine, opts.NetworkRange)
	if files.Any() && !files.Unread {
		if err := engine.SecretFilesSupported(ctx); err != nil {
			_ = engine.Close()
			return nil, err
		}
	}
	if s := opts.secretFiles; s != nil && s.stack != "" {
		if err := orchestrator.RejectBrokerStack(ctx, engine, s.stack); err != nil {
			_ = engine.Close()
			return nil, err
		}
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
	case "podman":
		if endpoint != "" {
			return orchestrator.NewPodmanEngine(ctx, endpoint)
		}
		return newPodmanEngine(ctx)
	default:
		return nil, usageError{"unknown engine " + engineName + " (supported: podman, docker)"}
	}
}

func newPodmanEngine(ctx context.Context) (orchestrator.Engine, error) {
	socket, err := podmanEndpoint(ctx)
	if err != nil {
		return nil, err
	}
	logger.Debug("connecting to podman", "socket", socket)
	return orchestrator.NewPodmanEngine(ctx, socket)
}

// podmanEndpoint is where Podman is on this machine, or nothing if it has no
// socket.
func podmanEndpoint(ctx context.Context) (string, error) {
	if socket := os.Getenv("PODMAN_SOCKET"); socket != "" {
		return socket, nil
	}
	socket, err := podmanSocket(ctx)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if host := os.Getenv("CONTAINER_HOST"); socket == "" && host != "" {
		return host, nil
	}
	return socket, err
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
	binary := e.EngineName()
	if e.CLIEndpoint() != "" {
		flag := "--url"
		if binary == "docker" {
			flag = "--host"
		}
		args = append([]string{flag, e.CLIEndpoint()}, args...)
	}
	return binary, args
}
