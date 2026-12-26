package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// engineAt asks which engine answers at an address.
var engineAt = orchestrator.EngineAt

// engineAnswerLimit bounds the wait for an engine nobody named.
const engineAnswerLimit = 10 * time.Second

const nameTheEngine = `write engine = "docker" or engine = "podman" in the recipe's config, or pass --engine`

// chooseEngine is the engine to use where neither the recipe nor --engine names
// one: the one at the socket that was given, else the only one that answers on
// this machine, else the only one that has something of the stack. The stack is
// empty for a command that is about none.
//
// An engine is absent only where there is no socket. With any other failure, also
// that of a stopped engine, it may have the stack, so nothing is chosen.
func chooseEngine(ctx context.Context, stack string, opts commandOptions) (string, error) {
	endpoint, err := localEngineSocket(opts)
	if err != nil {
		return "", err
	}
	if endpoint != "" {
		kind, _, err := askEngine(ctx, endpoint)
		if err != nil {
			return "", fmt.Errorf("which engine to use: %w", err)
		}
		return kind, nil
	}

	var answers, tried []string
	for _, kind := range []string{"docker", "podman"} {
		endpoint := ""
		if kind == "podman" {
			if endpoint, err = podmanEndpoint(ctx); err != nil {
				return "", fmt.Errorf("no engine is named, and whether Podman is here is unknown: %w: %s", err, nameTheEngine)
			}
			if endpoint == "" {
				tried = append(tried, "Podman: it has no socket here")
				continue
			}
		}
		found, address, err := askEngine(ctx, endpoint)
		switch {
		case errors.Is(err, orchestrator.ErrNoEngine):
			tried = append(tried, address)
		case errors.Is(err, orchestrator.ErrEngineStopped):
			return "", fmt.Errorf("no engine is named, and %s does not answer, so what it has is unknown: %w: start it, or %s", kind, err, nameTheEngine)
		case err != nil:
			return "", fmt.Errorf("no engine is named, and whether %s is here is unknown: %w: %s", kind, err, nameTheEngine)
		case found != kind: // Podman at Docker's address, which Podman is also asked for at its own
			tried = append(tried, fmt.Sprintf("%s, where %s answers: pass --engine-socket to use that one", address, found))
		default:
			answers = append(answers, kind)
		}
	}
	switch {
	case len(answers) == 0:
		return "", fmt.Errorf("no engine is named and none answers. Tried %s", strings.Join(tried, "; "))
	case len(answers) == 1:
		return answers[0], nil
	case stack == "":
		return "", usageError{"both Docker and Podman answer here: pass --engine docker or --engine podman"}
	}

	var holders []string
	for _, kind := range answers {
		holds, err := engineHolds(ctx, kind, stack)
		if err != nil {
			return "", fmt.Errorf("no engine is named, and whether %s has stack %s is unknown: %w: %s", kind, stack, err, nameTheEngine)
		}
		if holds {
			holders = append(holders, kind)
		}
	}
	if len(holders) == 1 {
		return holders[0], nil
	}
	has := "neither has"
	if len(holders) > 1 {
		has = "both have"
	}
	return "", usageError{fmt.Sprintf("no engine is named: both Docker and Podman answer here, and %s something of stack %s: %s", has, stack, nameTheEngine)}
}

// takeEngine chooses the engine of a recipe that names none, and returns it for
// a plan to say.
func takeEngine(ctx context.Context, cfg *config.DillConfig, opts commandOptions) (taken string, err error) {
	if cfg.Engine != "" {
		return "", nil
	}
	cfg.Engine, err = chooseEngine(ctx, resolveStackNameWithOptions(cfg, opts), opts)
	return cfg.Engine, err
}

func askEngine(ctx context.Context, endpoint string) (kind, address string, err error) {
	ctx, cancel := context.WithTimeout(ctx, engineAnswerLimit)
	defer cancel()
	return engineAt(ctx, endpoint)
}

func engineHolds(ctx context.Context, kind, stack string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, engineAnswerLimit)
	defer cancel()
	engine, err := engineFactory(ctx, kind, "")
	if err != nil {
		return false, err
	}
	defer engine.Close()
	return orchestrator.HoldsStack(ctx, engine, stack)
}
