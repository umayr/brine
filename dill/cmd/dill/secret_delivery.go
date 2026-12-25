package main

import (
	"maps"
	"os"
	"slices"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/secretfiles"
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
	cmdPull: true, cmdVolumes: true, cmdRecover: true, cmdRm: true, cmdValidate: true, cmdConfig: true,
	cmdCutover: true, "diagnostics": true,
}

func (o commandOptions) acceptsSecretFiles() bool { return o.secretFiles != nil && !o.SafeSecrets }

func (o commandOptions) secretFilesLoaded(cfg *config.DillConfig) {
	if config.HasSecretDeclarations(cfg) {
		o.secretFiles.stack = resolveStackNameWithOptions(cfg, o)
	}
}

// nameSecretFiles serves operations that create and start no service: stopping
// and removing a stack must work after its secret files are gone.
func (o commandOptions) nameSecretFiles(cfg *config.DillConfig) {
	if cfg == nil || !o.acceptsSecretFiles() || !config.HasSecretDeclarations(cfg) {
		return
	}
	cfg.Files = &config.SecretFiles{Unread: true}
	if root, err := secretfiles.NewRoot(o.secretsRoot()); err == nil {
		*cfg.Files = root.Unread(resolveStackNameWithOptions(cfg, o), cfg)
	}
}

func (o commandOptions) secretsRoot() string {
	if o.SecretsDir != "" {
		return o.SecretsDir
	}
	if dir := os.Getenv(secretfiles.RootEnv); dir != "" {
		return dir
	}
	return secretfiles.DefaultRoot
}

// downHooksReadSecrets reports whether a down hook of the named services, or
// of any service when none are named, runs a job that is granted a secret.
func downHooksReadSecrets(cfg *config.DillConfig, services []string) bool {
	if cfg == nil {
		return false
	}
	if len(services) == 0 {
		services = slices.Collect(maps.Keys(cfg.Services))
	}
	seen := map[string]bool{}
	var reads func(string) bool
	reads = func(name string) bool {
		job := cfg.Jobs[name]
		if job == nil || job.Manual() || seen[name] {
			return false
		}
		seen[name] = true
		return len(job.Secrets) > 0 || slices.ContainsFunc(job.AfterJobs, reads)
	}
	for _, name := range services {
		svc := cfg.Services[name]
		if svc == nil || svc.Hooks == nil {
			continue
		}
		for _, hook := range slices.Concat(svc.Hooks.BeforeDown, svc.Hooks.AfterDown) {
			if reads(hook.Job) {
				return true
			}
		}
	}
	return false
}

// resolveSecretFiles validates the file of every granted secret and gives cfg
// the files, which lets the engine adapters mount them. Only commands that
// create or start containers, or plan doing so, need it.
func resolveSecretFiles(opts commandOptions, cfg *config.DillConfig) error {
	root, err := secretfiles.NewRoot(opts.secretsRoot())
	if err != nil {
		if config.HasSecretDeclarations(cfg) {
			return usageError{"the secrets directory must be an absolute, clean path"}
		}
		return nil
	}
	if err := config.ValidateSecrets(cfg); err != nil {
		return config.ErrSecretUnavailable
	}
	// Without declarations this only names the stack's directory, so that
	// mounts left by removed grants are still recognised.
	files, err := root.Resolve(resolveStackNameWithOptions(cfg, opts), cfg)
	if err != nil {
		return err
	}
	cfg.Files = &files
	return nil
}
