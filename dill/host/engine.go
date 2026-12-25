package host

import (
	"context"
	"errors"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// connect opens a connection of one operation's own. The caller closes it.
func (h *Host) connect(ctx context.Context) (orchestrator.Engine, error) {
	var engine orchestrator.Engine
	var err error
	if h.engines != nil {
		return h.engines(ctx)
	}
	if h.kind == Docker {
		engine, err = orchestrator.NewDockerEngineAt(h.socket)
	} else {
		engine, err = orchestrator.NewPodmanEngine(ctx, h.socket)
	}
	if err != nil {
		return nil, engineError(ctx, ReasonEngineUnavailable, err, nil)
	}
	return engine, nil
}

// identify asks the engine which one it is.
func (h *Host) identify(ctx context.Context, engine orchestrator.Engine) (string, error) {
	id, _, err := h.identifyDaemon(ctx, engine)
	return id, err
}

// identifyDaemon also returns the engine's own ID of itself.
func (h *Host) identifyDaemon(ctx context.Context, engine orchestrator.Engine) (id, daemonID string, err error) {
	daemonID, graphRoot, uid, err := engine.Identity(ctx)
	if err != nil {
		return "", "", engineError(ctx, ReasonEngineUnavailable, err, nil)
	}
	id, err = EngineIdentity(h.kind, daemonID, graphRoot, uid)
	return id, daemonID, err
}

// engineError is a failure of the engine, or of the caller to wait for it.
func engineError(ctx context.Context, reason Reason, err error, values []string) error {
	if ctx.Err() != nil {
		return contextError(ctx)
	}
	return &Error{Reason: reason, Detail: detail(err.Error(), values)}
}

// Info reports which engine the Host is on.
func (h *Host) Info(ctx context.Context) (Info, error) {
	engine, err := h.connect(ctx)
	if err != nil {
		return Info{}, err
	}
	defer engine.Close()
	id, err := h.identify(ctx, engine)
	if err != nil {
		return Info{}, err
	}
	info := Info{Engine: h.kind, EngineID: id}
	switch err := engine.SecretFilesSupported(ctx); {
	case err == nil:
		info.SecretFiles = true
	case !errors.Is(err, orchestrator.ErrSecretFilesUnsupported):
		return Info{}, engineError(ctx, ReasonEngineUnavailable, err, nil)
	}
	return info, nil
}
