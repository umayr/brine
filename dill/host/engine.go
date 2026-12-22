package host

import (
	"context"
	"errors"
	"runtime/debug"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

const modulePath = "github.com/umayr/dill"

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
	source, ok := engine.(interface {
		Identity(context.Context) (string, string, uint32, error)
	})
	if !ok {
		return "", "", &Error{Reason: ReasonInternal}
	}
	daemonID, graphRoot, uid, err := source.Identity(ctx)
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

// Info reports what the Host can do and which engine it is on.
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
	info := Info{API: APIVersion, Version: moduleVersion(), Engine: h.kind, EngineID: id, Checks: true, PinnedImages: true, Snapshots: true, HostSnapshots: true, Restore: true, SnapshotRemoval: true, Actions: []Action{Up, Stop, Down, Remove, Teardown, Start, Restart, Job, Recover}}
	switch err := orchestrator.CheckSecretFilesSupported(ctx, engine); {
	case err == nil:
		info.SecretFiles = true
	case !errors.Is(err, orchestrator.ErrSecretFilesUnsupported):
		return Info{}, engineError(ctx, ReasonEngineUnavailable, err, nil)
	}
	return info, nil
}

// moduleVersion is the version of Dill this program was built with.
func moduleVersion() string {
	build, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	if build.Main.Path == modulePath {
		return build.Main.Version
	}
	for _, dependency := range build.Deps {
		if dependency.Path == modulePath {
			return dependency.Version
		}
	}
	return "unknown"
}
