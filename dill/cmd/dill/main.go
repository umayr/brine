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
	"github.com/umayr/brine/dill/internal/schema"
)

// version is set at build time via -ldflags "-X main.version=<tag>".
var version = "dev"

// starterTemplate is written by `dill init`.
const starterTemplate = `amends "` + schema.URI + `"

config {
  name   = "myapp"
  engine = "podman" // or "docker"
  services {
    ["web"] {
      image = "docker.io/library/nginx:alpine"
      ports {
        new Port { target = 80; published = 8080 }
      }
    }
  }
}
`

// usageError signals a user mistake (unknown command, bad flag) rather than a
// system failure. main() prints it plainly to stderr without the ERRO prefix.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

// protocolExit sets the exit code of a command whose JSON answer is already
// written (or cannot be delivered), so nothing more is logged.
type protocolExit struct{ code int }

func (protocolExit) Error() string { return "command failed" }

func main() {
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
	var pe protocolExit
	if errors.As(err, &pe) {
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
	fs.DurationVar(&opts.Timeout, "timeout", 5*time.Minute, "timeout for the entire stack to become ready")
	fs.StringVar(&opts.EnvFile, "env-file", "", "path to an env file to load before running")
	fs.BoolVar(&opts.ForceRecreate, "force-recreate", false, "force recreate containers even if nothing changed")
	fs.BoolVar(&opts.Quiet, "quiet", false, "suppress progress output")
	fs.BoolVar(&opts.DryRun, "dry-run", false, "show what would happen without changing containers")
	fs.BoolVar(&opts.Yes, "yes", false, "assume yes for destructive prompts")
	fs.BoolVar(&opts.Yes, "y", false, "assume yes for destructive prompts")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, `Usage: dill [flags] <command>

Commands:
  diagnostics   Export a local private support bundle; application logs are opt-in
  lock          Pin project images; --update NAME refreshes a service or job
  up            Start all services (default)
  down          Stop and remove services; retain networks
  teardown      Remove containers, images and networks; --delete-volumes also deletes data
  stop          Stop services without removing containers
  start         Start previously stopped containers
  restart       Restart services
  recover       Settle an interrupted up --rollback (--previous or --current)
  ps            List containers in the stack
  logs          Fetch container logs
  pull          Pull service images without starting
  images        List images used by the config
  volumes       List stack-owned volumes
  catalog       Print what the config exposes to other tools (JSON, no engine)
  job           Run a named one-shot job (does not start missing prerequisites); --retry after an unknown outcome
  exec          Execute a command in a running container
  plan          Show what would change if you ran up
  cutover       Read-only report of what blocks moving a Compose stack to Dill (exit 3: action required)
  diff          Show desired vs live changes
  status        Show stack status
  stacks        List dill-managed stacks (alias: ls)
  doctor        Check local dill, Pkl, and engine readiness
  caps          Show known adapter limitations as JSON
  secrets       requirements|status|write|remove target secret files (JSON)
  coordination  Inspect/acknowledge qualified local crash state (offline)
  rm            Remove stopped containers in the stack
  wait          Wait for services to become ready
  port          Print published ports for a service
  top           Show processes in a running container
  cp            Copy files between a container and the host
  config        Print the resolved config (--format json|yaml, env values redacted unless --show-env)
  init          Create a starter compose.pkl in the current directory
  validate      Check a .pkl config file for errors
  fmt           Format a .pkl config file in-place
  version       Print the dill version
  import        Convert a Compose file with dill-import, if it is on PATH

Flags:
`)
		fs.PrintDefaults()
		fmt.Fprintf(os.Stderr, "  -v/-vv/-vvv/-vvvv\n    \tVerbosity level\n")
	}

	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}

	cmd := cmdUp
	if fs.NArg() > 0 {
		cmd = fs.Arg(0)
	}

	// These commands load their effective env file after parsing their own
	// flags so setup errors use the selected output format.
	if cmd != cmdValidate && cmd != cmdPlan && cmd != cmdDiff && cmd != cmdCutover && opts.EnvFile != "" {
		if err := loadEnvFile(opts.EnvFile); err != nil {
			return fmt.Errorf("loading env file: %w", err)
		}
	}
	if secretFileCommands[cmd] {
		opts.secretFiles = &secretFileState{}
	}
	commandArgs := fs.Args()
	if len(commandArgs) > 0 {
		commandArgs = commandArgs[1:]
	}

	switch cmd {
	case cmdUp:
		return runUp(ctx, opts, commandArgs)
	case cmdDown:
		return runDown(ctx, opts, commandArgs)
	case cmdTeardown:
		return runTeardown(ctx, opts, commandArgs)
	case cmdStop:
		return runStop(ctx, opts, commandArgs)
	case cmdStart:
		return runStart(ctx, opts, commandArgs)
	case cmdRestart:
		return runRestart(ctx, opts, commandArgs)
	case cmdPs:
		return runPs(ctx, opts, commandArgs)
	case cmdLogs:
		return runLogs(ctx, opts, commandArgs)
	case cmdPull:
		return runPull(ctx, opts, commandArgs)
	case cmdImages:
		return runImages(ctx, opts, commandArgs)
	case cmdVolumes:
		return runVolumes(ctx, opts, commandArgs)
	case "job":
		return runJob(ctx, opts, commandArgs)
	case cmdExec:
		return runExec(ctx, opts, commandArgs)
	case cmdPlan:
		return runPlan(ctx, opts, commandArgs)
	case cmdCutover:
		return runCutover(ctx, opts, commandArgs)
	case cmdRecover:
		return runRecover(ctx, opts, commandArgs)
	case cmdDiff:
		err := runDiff(ctx, opts, commandArgs)
		// diff is for humans and exits successfully when it renders drift.
		// plan keeps the CI-oriented non-zero exit for changes.
		if errors.Is(err, errPlanHasChanges) {
			return nil
		}
		return err
	case cmdStatus:
		return runStatus(ctx, opts, commandArgs)
	case "diagnostics":
		return runDiagnostics(ctx, opts, commandArgs)
	case cmdDoctor:
		return runDoctor(ctx, opts, commandArgs)
	case cmdCaps:
		return runCaps(opts, commandArgs)
	case cmdStacks, cmdLs:
		return runStacks(ctx, opts, commandArgs)
	case cmdRm:
		return runRm(ctx, opts, commandArgs)
	case cmdWait:
		return runWait(ctx, opts, commandArgs)
	case cmdPort:
		return runPort(ctx, opts, commandArgs)
	case cmdTop:
		return runTop(ctx, opts, commandArgs)
	case cmdCp:
		return runCp(ctx, opts, commandArgs)
	case cmdCatalog:
		return runCatalog(ctx, opts, commandArgs)
	case cmdConfig:
		return runConfig(ctx, opts, commandArgs)
	case "lock":
		return runLock(ctx, opts, commandArgs)
	case cmdInit:
		return runInit(opts, commandArgs)
	case cmdValidate:
		return runValidate(ctx, opts, commandArgs)
	case cmdFmt:
		return runFmt(ctx, opts, commandArgs)
	case cmdVersion:
		return runVersion(commandArgs)
	case cmdSecretFiles:
		return runSecretFiles(ctx, opts, commandArgs, interruptibleReader{ctx, os.Stdin}, os.Stdout)
	default:
		msg := fmt.Sprintf("unknown command %q", cmd)
		if s := closestCommand(cmd); s != "" {
			msg += fmt.Sprintf(", did you mean %q?", s)
		} else {
			msg += " (run 'dill --help' for usage)"
		}
		return usageError{msg}
	}
}
