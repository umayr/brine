package main

import (
	"context"
	"errors"
	"os"

	"github.com/umayr/dill/internal/config"
	"github.com/umayr/dill/internal/orchestrator"
	"github.com/umayr/dill/internal/secretfiles"
)

// secretFileState marks an invocation that accepts configurations declaring
// file secrets. stack is set once such a configuration is loaded, and keeps
// every engine opened afterwards away from broker-managed stacks.
type secretFileState struct{ stack string }

// secretFileCommands can handle a stack that uses target secret files. Every
// other command keeps rejecting such configurations.
var secretFileCommands = map[string]bool{
	cmdUp: true, cmdDown: true, cmdTeardown: true, cmdStop: true, cmdStart: true, cmdRestart: true,
	cmdPlan: true, cmdDiff: true, "job": true, cmdPs: true, cmdStatus: true, cmdLogs: true,
	cmdExec: true, cmdWait: true, cmdPort: true, cmdTop: true, cmdCp: true, cmdImages: true,
	cmdPull: true, cmdVolumes: true, cmdRm: true, cmdValidate: true, cmdConfig: true,
}

func (o commandOptions) acceptsSecretFiles() bool { return o.secretFiles != nil && !o.SafeSecrets }

func (o commandOptions) secretFilesLoaded(cfg *config.DillConfig) {
	if config.HasSecretDeclarations(cfg) {
		o.secretFiles.stack = resolveStackNameWithOptions(cfg, o)
	}
}

// removalContext lets down hooks run for a stack with file secrets without
// reading any file. No service can start on it: none has resolved mounts.
func (o commandOptions) removalContext(ctx context.Context, cfg *config.DillConfig) context.Context {
	if cfg == nil || !o.acceptsSecretFiles() || !config.HasSecretDeclarations(cfg) {
		return ctx
	}
	return config.WithSecretFiles(ctx, config.SecretFiles{})
}

// resolveSecretFiles validates the file of every granted secret and returns a
// context that lets the engine adapters mount them. Only commands that create
// or start containers, or plan doing so, need it.
func resolveSecretFiles(ctx context.Context, opts commandOptions, cfg *config.DillConfig) (context.Context, error) {
	dir := opts.SecretsDir
	if dir == "" {
		dir = os.Getenv(secretfiles.RootEnv)
	}
	if dir == "" {
		dir = secretfiles.DefaultRoot
	}
	root, err := secretfiles.NewRoot(dir)
	if err != nil {
		if config.HasSecretDeclarations(cfg) {
			return ctx, usageError{"the secrets directory must be an absolute, clean path"}
		}
		return ctx, nil
	}
	if err := config.ValidateSecrets(cfg); err != nil {
		return ctx, config.ErrSecretUnavailable
	}
	// Without declarations this only names the stack's directory, so that
	// mounts left by removed grants are still recognised.
	files, err := root.Resolve(resolveStackNameWithOptions(cfg, opts), cfg)
	if err != nil {
		return ctx, err
	}
	return config.WithSecretFiles(ctx, files), nil
}

func secretFilesUnavailable(err error) bool {
	var unavailable *secretfiles.UnavailableError
	return errors.As(err, &unavailable)
}

// ownSecretFile reports whether a live mount is a secret file mounted by an
// earlier file-secret deployment, which the checked profile otherwise refuses.
func ownSecretFile(ctx context.Context, live *orchestrator.LiveConfig, mount config.VolumeMount) bool {
	files, ok := config.SecretFilesFrom(ctx)
	if !ok || live == nil {
		return false
	}
	_, labelled := live.SystemLabels[orchestrator.SecretFilesLabel]
	return labelled && files.Owns(mount)
}
