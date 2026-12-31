package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/datareader"
	"github.com/umayr/brine/dill/internal/log"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/schema"
)

// version is set at build time via -ldflags "-X main.version=<tag>".
var version = "dev"

// starterConfig is what `dill init` writes after the line that names the schema.
const starterConfig = `

name = "myapp"
services {
  ["web"] {
    image = "docker.io/library/nginx:alpine"
    ports { ["web"] { target = 80; published = 8080 } }
  }
}
`

func starter() string { return `amends "` + schema.URI() + `"` + starterConfig }

// usageError signals a user mistake (unknown command, bad flag) rather than a
// system failure. main() prints it plainly to stderr without the ERRO prefix.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

// protocolExit sets the exit code of a command whose JSON answer is already
// written (or cannot be delivered), so nothing more is logged.
type protocolExit struct{ code int }

func (protocolExit) Error() string { return "command failed" }

func main() {
	schema.UseRelease("Dill", version)
	// External commands receive their arguments unchanged, including flags
	// that Dill would otherwise interpret as global verbosity options.
	if code, handled := runExternalCommand(os.Args[1:]); handled {
		os.Exit(code)
	}
	// Not in the usage text: the helper container that reads a stack's data runs it.
	if len(os.Args) > 1 && os.Args[1] == datareader.Command {
		os.Exit(datareader.Main("/data", os.Args[2:], os.Stdout, os.Stderr))
	}
	verbosity, remaining := logger.ParseVerbosity(os.Args[1:])
	logger.Init(verbosity)

	err := run(remaining)
	if err != nil {
		var ue usageError
		var pe protocolExit
		switch {
		case errors.Is(err, config.ErrSecretUnavailable):
			fmt.Fprintln(os.Stderr, config.ErrSecretUnavailable.Error())
		case errors.As(err, &pe):
			// The JSON answer is already complete or undeliverable; no prose.
		case errors.Is(err, errPlanHasChanges) || errors.Is(err, errDoctorFoundIssues) || errors.Is(err, errCutoverActionRequired):
			// The command already rendered its result. The non-zero exit code
			// is the machine-readable signal (plan drift / failing checks).
		case errors.As(err, &ue):
			fmt.Fprintln(os.Stderr, "dill: "+err.Error())
		default:
			logger.Error("fatal", "err", err)
		}
	}
	os.Exit(exitCodeFor(err))
}

// exitCodeFor returns the process exit code for a run() result: 0 for success,
// 1 for an operational failure or detected drift/issues, and 2 for a usage
// error (unknown command, bad flag, unknown service, and similar user errors).
// dill cutover exits 3 when its report lists actions that must be taken first.
func exitCodeFor(err error) int {
	if err == nil {
		return 0
	}
	if pe, ok := errors.AsType[protocolExit](err); ok {
		return pe.code
	}
	if errors.Is(err, errCutoverActionRequired) {
		return 3
	}
	var ue usageError
	var invalid *config.InvalidError
	if errors.As(err, &ue) || errors.As(err, &invalid) {
		return 2
	}
	return 1
}

func run(args []string) (retErr error) {
	ctx, stop := interruptible()
	defer stop()
	defer func() {
		// The flag package has printed the help that was asked for.
		if usage := (usageError{}); errors.As(retErr, &usage) && usage.msg == flag.ErrHelp.Error() {
			retErr = nil
		}
	}()
	if len(args) > 0 && args[0] == "coordination" {
		return runCoordination(ctx, args[1:])
	}
	diagnostics := &secretDiagnostics{}
	defer diagnostics.close()
	defer func() {
		if diagnostics.safe {
			retErr = fixedSecretError(retErr)
		}
	}()

	fs := flag.NewFlagSet("dill", flag.ContinueOnError)
	opts := commandOptions{secretDiagnostics: diagnostics}
	opts.ConfigFile = "compose.pkl"
	addConfigFileFlag(fs, &opts)
	addStackFlags(fs, &opts)
	fs.StringVar(&opts.Engine, "engine", "", "container engine override: podman or docker")
	addEngineSocketFlag(fs, &opts)
	addNetworkRangeFlag(fs, &opts)
	fs.DurationVar(&opts.Timeout, "timeout", 5*time.Minute, "timeout for the entire stack to become ready")
	fs.StringVar(&opts.EnvFile, "env-file", "", "path to an env file to load before running")
	fs.BoolVar(&opts.ForceRecreate, "force-recreate", false, "force recreate containers even if nothing changed")
	fs.BoolVar(&opts.Quiet, "quiet", false, "suppress progress output")
	fs.BoolVar(&opts.DryRun, "dry-run", false, "show what would happen without changing containers")
	fs.BoolVar(&opts.Yes, "yes", false, "assume yes for destructive prompts")
	fs.BoolVar(&opts.Yes, "y", false, "assume yes for destructive prompts")
	fs.Usage = func() { usage(fs) }

	if err := fs.Parse(args); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			err = fmt.Errorf("%w (a command's own flags come after its name, as in dill up --rollback)", err)
		}
		return usageError{err.Error()}
	}
	switch {
	case fs.NArg() == 0 && fs.NFlag() == 0:
		usage(fs)
		return nil
	case fs.NArg() == 0:
		return usageError{"no command is given: to deploy, use dill up (run 'dill --help' for the others)"}
	}
	name, rest := fs.Arg(0), fs.Args()[1:]
	cmd, _ := commandNamed(name)
	if opts.EnvFile != "" && !cmd.ownEnvFile {
		if err := loadEnvFile(opts.EnvFile); err != nil {
			return fmt.Errorf("loading env file: %w", err)
		}
	}
	if cmd.run == nil {
		msg := fmt.Sprintf("unknown command %q", name)
		if s := closestCommand(name); s != "" {
			msg += fmt.Sprintf(", did you mean %q?", s)
		} else {
			msg += " (run 'dill --help' for usage)"
		}
		return usageError{msg}
	}
	if opts.DryRun && cmd.noDryRun {
		return usageError{name + " takes no --dry-run: it cannot say what it would do without doing it"}
	}
	if cmd.secretFiles {
		opts.secretFiles = &secretFileState{}
	}
	ctx = orchestrator.ReportNetworkRanges(ctx, func(network, note string) {
		fmt.Fprintf(os.Stderr, "network %s: %s\n", network, note)
	})
	return cmd.run(ctx, opts, rest)
}
