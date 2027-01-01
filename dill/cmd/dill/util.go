package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/envfile"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

type commandOptions struct {
	allowPrivileged bool
	rollback        bool         // up: put replaced containers back if it fails
	skipSnapshots   []string     // up: services replaced without their save
	takeOver        takeOverFlag // up: replace containers Dill did not make
	stopAnyway      bool         // stop services without asking their canStop jobs
	// defaults are the limits for what sets none, and minFreeDisk what a
	// command that pulls images leaves free.
	defaults          config.HostDefaults
	minFreeDisk       int64
	secretDiagnostics *secretDiagnostics
	secretFiles       *secretFileState
	SecretsDir        string
	SafeSecrets       bool
	StackNameSet      bool
	ConfigFileSet     bool
	ConfigFile        string
	Timeout           time.Duration
	EnvFile           string
	Engine            string
	EngineSocket      string
	EngineSocketSet   bool
	NetworkRange      netip.Prefix
	StackName         string
	Quiet             bool
	DryRun            bool
	Yes               bool
	ForceRecreate     bool
	NoPrune           bool
}

// output is where a command writes what it would do.
func (o commandOptions) output() io.Writer { return os.Stdout }

// printProgress writes a clean, fixed-width progress line to stdout.
func printProgress(service, status string) {
	fmt.Printf("  %-14s %s\n", status, service)
}

func (o commandOptions) progress() dag.Progress {
	if o.Quiet {
		return nil
	}
	return printProgress
}

// addFileFlag registers the -f config-file flag for commands that only need
// the path (init, fmt) and do not resolve a full config.
func addFileFlag(fs *flag.FlagSet, opts *commandOptions) {
	addConfigFileFlag(fs, opts)
}

// addEngineFlag registers the --engine override used to select which container
// runtime a command operates against.
func addEngineFlag(fs *flag.FlagSet, opts *commandOptions) {
	fs.StringVar(&opts.Engine, "engine", opts.Engine, "container engine override: podman or docker")
}

// addEngineSocketFlag preserves an explicitly empty value so it cannot silently
// fall back to an ambient endpoint.
func addEngineSocketFlag(fs *flag.FlagSet, opts *commandOptions) {
	fs.Func("engine-socket", "explicit local engine socket: absolute path or unix:///path", func(value string) error {
		opts.EngineSocket, opts.EngineSocketSet = value, true
		return nil
	})
}

// addNetworkRangeFlag refuses a range that cannot be used before anything is
// done.
func addNetworkRangeFlag(fs *flag.FlagSet, opts *commandOptions) {
	fs.Func("network-range", "where a new network gets addresses when the engine has none left (default "+orchestrator.DefaultNetworkRange+")", func(value string) (err error) {
		opts.NetworkRange, err = orchestrator.ParseNetworkRange(value)
		return err
	})
}

func addConfigFileFlag(fs *flag.FlagSet, opts *commandOptions) {
	fs.Func("f", "path to the .pkl config file", func(v string) error {
		if v == "-" {
			return errors.New("stdin is not a configuration path; only validate --stdin reads a configuration from stdin")
		}
		opts.ConfigFile = v
		opts.ConfigFileSet = true
		return nil
	})
}

// addConfigFlags registers the flags shared by every command that resolves a
// config file: the path itself, the stack/project name, the engine override,
// and an optional env file.
func addConfigFlags(fs *flag.FlagSet, opts *commandOptions) {
	if opts.secretMode() {
		fs.SetOutput(io.Discard)
	}
	addFileFlag(fs, opts)
	addStackFlags(fs, opts)
	addEngineFlag(fs, opts)
	addEngineSocketFlag(fs, opts)
	addNetworkRangeFlag(fs, opts)
	fs.StringVar(&opts.EnvFile, "env-file", opts.EnvFile, "path to an env file to load before running")
}

// addSecretsDirFlag registers the root of the target secret files.
func addSecretsDirFlag(fs *flag.FlagSet, opts *commandOptions) {
	fs.StringVar(&opts.SecretsDir, "secrets-dir", opts.SecretsDir, "root of target secret files (default $DILL_SECRETS_DIR or /var/lib/dill/secrets)")
}

// addActionFlags registers the flags shared by commands that mutate state:
// progress suppression, dry-run preview, and destructive-confirmation override.
func addActionFlags(fs *flag.FlagSet, opts *commandOptions) {
	fs.BoolVar(&opts.Quiet, "quiet", opts.Quiet, "suppress progress output")
	fs.BoolVar(&opts.DryRun, "dry-run", opts.DryRun, "show what would happen without changing containers")
	fs.BoolVar(&opts.Yes, "yes", opts.Yes, "assume yes for destructive prompts")
	fs.BoolVar(&opts.Yes, "y", opts.Yes, "assume yes for destructive prompts")
}

// addTimeoutFlag registers the --timeout flag for commands that wait on
// container readiness (up, start, restart, wait).
func addTimeoutFlag(fs *flag.FlagSet, opts *commandOptions) {
	fs.DurationVar(&opts.Timeout, "timeout", opts.Timeout, "timeout for the entire stack to become ready")
}

// confirmDestructive asks before a removal, and says that it does not happen.
func confirmDestructive(ctx context.Context, action string, opts commandOptions) (bool, error) {
	if opts.Yes {
		return true, nil
	}
	fmt.Fprintf(os.Stderr, "%s. Continue? [y/N] ", action)
	reader := bufio.NewReader(interruptibleReader{ctx, os.Stdin})
	answer, err := reader.ReadString('\n')
	if err != nil && len(answer) == 0 {
		return false, fmt.Errorf("reading confirmation: %w", err)
	}
	answer = strings.TrimSpace(strings.ToLower(answer))
	ok := answer == "y" || answer == "yes"
	if !ok && !opts.Quiet {
		fmt.Fprintln(os.Stderr, "aborted")
	}
	return ok, nil
}

// resolveStackName returns cfg.Name when set, otherwise derives a deterministic
// adjective-animal name from the absolute path of the config file.
func resolveStackName(cfg *config.DillConfig, configFile string) string {
	if cfg.Name != "" {
		return cfg.Name
	}
	return config.DerivedStackName(configFile)
}

func resolveStackNameWithOptions(cfg *config.DillConfig, opts commandOptions) string {
	if opts.StackName != "" {
		return opts.StackName
	}
	return resolveStackName(cfg, opts.ConfigFile)
}

func loadConfig(ctx context.Context, opts commandOptions) (result *config.DillConfig, retErr error) {
	if opts.secretMode() {
		return nil, config.ErrSecretUnavailable
	}
	discovered := false
	defer func() {
		if opts.secretMode() || discovered || (!opts.acceptsSecretFiles() && hasSecretGrants(result)) {
			retErr = fixedSecretError(retErr)
		}
	}()

	if err := validateEngineOverride(opts.Engine); err != nil {
		return nil, err
	}
	if opts.EnvFile != "" {
		if err := loadEnvFile(opts.EnvFile); err != nil {
			return nil, fmt.Errorf("loading env file: %w", err)
		}
	}
	cfg, err := configLoader(ctx, opts.ConfigFile, opts.secretMode())
	result = cfg
	discovered = !opts.acceptsSecretFiles() && hasSecretGrants(cfg)
	if discovered {
		opts.secretDiagnostics.enable()
	}
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}
	if discovered {
		return nil, config.ErrSecretUnavailable
	}
	if err := validateTrustedStack(opts, cfg); err != nil {
		return nil, err
	}
	if opts.Engine != "" {
		cfg.Engine = opts.Engine
	}
	if err := config.ValidateNames(cfg, resolveStackNameWithOptions(cfg, opts)); err != nil {
		return nil, &config.InvalidError{Err: err}
	}
	if opts.acceptsSecretFiles() {
		opts.secretFilesLoaded(cfg)
	}
	return cfg, nil
}

// configLoader evaluates a recipe; private says that it uses secrets.
var configLoader = func(ctx context.Context, path string, private bool) (*config.DillConfig, error) {
	if err := checkRecipeExists(path); err != nil && ctx.Err() == nil {
		return nil, err
	}
	if private {
		return config.LoadPrivate(ctx, path)
	}
	return config.Load(ctx, path)
}

// checkRecipeExists says plainly that there is no recipe, where Pkl names a
// module it cannot find.
func checkRecipeExists(path string) error {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return usageError{fmt.Sprintf("there is no %s: dill init writes a starter recipe, and -f names another file", path)}
	}
	return nil
}

// openEngine opens the engine of cfg, which is chosen now if it names none.
func openEngine(ctx context.Context, cfg *config.DillConfig, opts commandOptions) (orchestrator.Engine, error) {
	if _, err := takeEngine(ctx, cfg, opts); err != nil {
		return nil, err
	}
	return newEngine(ctx, cfg.Engine, opts, cfg.Files)
}

func ensureNoArgs(args []string, usage string) error {
	if len(args) > 0 {
		return usageError{fmt.Sprintf("%s: unexpected argument %q", usage, args[0])}
	}
	return nil
}

func validateFormat(format string, allowed ...string) error {
	if slices.Contains(allowed, format) {
		return nil
	}
	return usageError{fmt.Sprintf("unknown format %q (supported: %s)", format, strings.Join(allowed, ", "))}
}

// validateEngineOverride rejects an unsupported --engine value before
// evaluation, so commands that never open an engine reject it too.
func validateEngineOverride(engine string) error {
	switch engine {
	case "", "docker", "podman":
		return nil
	}
	return usageError{"unknown engine " + engine + " (supported: podman, docker)"}
}

func selectServices(all map[string]*config.Service, names []string, includeDeps bool) (map[string]*config.Service, error) {
	if len(names) == 0 {
		return all, nil
	}
	for _, name := range names {
		if _, ok := all[name]; !ok {
			return nil, usageError{fmt.Sprintf("unknown service %q", name)}
		}
	}
	if includeDeps {
		return filterServices(all, names), nil
	}
	out := make(map[string]*config.Service, len(names))
	for _, name := range names {
		out[name] = all[name]
	}
	return out, nil
}

// loadEnvFile reads KEY=VALUE pairs from path and sets them as environment
// variables, skipping keys that are already set. Blank lines and lines
// beginning with # are ignored. Surrounding single or double quotes are
// stripped from values.
func loadEnvFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("opening env file: %w", err)
	}
	defer f.Close()
	pairs, err := envfile.Parse(f)
	if err != nil {
		return err
	}
	for _, p := range pairs {
		if _, exists := os.LookupEnv(p.Key); !exists {
			os.Setenv(p.Key, p.Value)
		}
	}
	return nil
}

// addStackFlags registers -p. Its older spellings go on working, unlisted.
func addStackFlags(fs *flag.FlagSet, o *commandOptions) {
	set := func(v string) error { o.StackName = v; o.StackNameSet = true; return nil }
	fs.Func("p", "stack name override", set)
	fs.Func("stack-name", "", set)
	fs.Func("project-name", "", set)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage of %s:\n", fs.Name())
		printFlags(fs)
	}
}

// printFlags lists the flags that have a description.
func printFlags(fs *flag.FlagSet) {
	listed := flag.NewFlagSet("", flag.ContinueOnError)
	listed.SetOutput(fs.Output())
	fs.VisitAll(func(f *flag.Flag) {
		if f.Usage != "" {
			listed.Var(f.Value, f.Name, f.Usage)
			listed.Lookup(f.Name).DefValue = f.DefValue
		}
	})
	listed.PrintDefaults()
}
