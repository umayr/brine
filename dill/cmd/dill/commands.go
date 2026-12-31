package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"slices"

	"github.com/umayr/brine/dill/internal/loader"
)

type command struct {
	name, does string
	run        func(context.Context, commandOptions, []string) error // nil: run answers it before the global flags
	// secretFiles is set for what can handle a stack that uses target secret
	// files. Every other command keeps rejecting such configurations.
	secretFiles bool
	// ownEnvFile is set for what loads its effective env file after parsing its
	// own flags, so setup errors use the selected output format.
	ownEnvFile bool
	// noDryRun is set for what writes and cannot say what it would, which
	// refuses --dry-run.
	noDryRun bool
}

var commands = []command{
	{name: "diagnostics", does: "Export a local private support bundle; application logs are opt-in", run: runDiagnostics, secretFiles: true, noDryRun: true},
	{name: "lock", does: "Pin project images; --update NAME refreshes a service or job", run: runLock},
	{name: "up", does: "Start all services", run: runUp, secretFiles: true},
	{name: "down", does: "Stop and remove services; retain networks", run: runDown, secretFiles: true},
	{name: "teardown", does: "Remove containers, images and networks; --delete-volumes also deletes data", run: runTeardown, secretFiles: true},
	{name: "stop", does: "Stop services without removing containers", run: runStop, secretFiles: true},
	{name: "start", does: "Start previously stopped containers", run: runStart, secretFiles: true},
	{name: "restart", does: "Restart services", run: runRestart, secretFiles: true},
	{name: "recover", does: "Settle an interrupted up --rollback (--previous or --current)", run: runRecover, secretFiles: true},
	{name: "ps", does: "List containers in the stack", run: runPs, secretFiles: true},
	{name: "logs", does: "Fetch container logs", run: runLogs, secretFiles: true},
	{name: "pull", does: "Pull service images without starting", run: runPull, secretFiles: true},
	{name: "images", does: "List images used by the config", run: runImages, secretFiles: true},
	{name: "volumes", does: "List stack-owned volumes", run: runVolumes, secretFiles: true},
	{name: "catalog", does: "Print what the config exposes to other tools (JSON, no engine)", run: runCatalog},
	{name: "job", does: "Run a named one-shot job (does not start missing prerequisites); --retry after an unknown outcome", run: runJob, secretFiles: true},
	{name: "exec", does: "Execute a command in a running container", run: runExec, secretFiles: true, noDryRun: true},
	{name: "plan", does: "Show what would change if you ran up", run: runPlan, secretFiles: true, ownEnvFile: true},
	{name: "cutover", does: "Read-only report of what blocks moving a Compose stack to Dill (exit 3: action required)", run: runCutover, secretFiles: true, ownEnvFile: true},
	{name: "diff", does: "Show desired vs live changes", run: runDiff, secretFiles: true, ownEnvFile: true},
	{name: "status", does: "Show stack status", run: runStatus, secretFiles: true},
	{name: "stacks", does: "List dill-managed stacks (alias: ls)", run: runStacks},
	{name: "ls", run: runStacks},
	{name: "doctor", does: "Check local dill, Pkl, and engine readiness", run: runDoctor},
	{name: "caps", does: "Show known adapter limitations as JSON", run: func(_ context.Context, o commandOptions, args []string) error {
		return runCaps(o, args)
	}},
	{name: "secrets", does: "requirements|status|write|remove target secret files (JSON)", run: func(ctx context.Context, o commandOptions, args []string) error {
		return runSecretFiles(ctx, o, args, interruptibleReader{ctx, os.Stdin}, os.Stdout)
	}},
	{name: "coordination", does: "Inspect/acknowledge qualified local crash state (offline)"},
	{name: "rm", does: "Remove stopped containers in the stack", run: runRm, secretFiles: true},
	{name: "wait", does: "Wait for services to become ready", run: runWait, secretFiles: true},
	{name: "port", does: "Print published ports for a service", run: runPort, secretFiles: true},
	{name: "top", does: "Show processes in a running container", run: runTop, secretFiles: true},
	{name: "cp", does: "Copy files between a container and the host", run: runCp, secretFiles: true, noDryRun: true},
	{name: "config", does: "Print the resolved config (--format json|yaml, env values redacted unless --show-env)", run: runConfig, secretFiles: true},
	{name: "init", does: "Create a starter compose.pkl in the current directory", run: func(_ context.Context, o commandOptions, args []string) error {
		return runInit(o, args)
	}},
	{name: "validate", does: "Check a .pkl config file for errors", run: runValidate, secretFiles: true, ownEnvFile: true},
	{name: "fmt", does: "Format a .pkl config file in-place", run: runFmt},
	{name: "licenses", does: "Print the licence and notice texts of the Pkl dill runs", run: func(_ context.Context, _ commandOptions, args []string) error {
		if err := ensureNoArgs(args, "licenses"); err != nil {
			return err
		}
		_, err := fmt.Print(loader.Licenses())
		return err
	}},
	{name: "version", does: "Print the dill version", run: func(_ context.Context, _ commandOptions, args []string) error {
		return runVersion(args)
	}},
}

func commandNamed(name string) (command, bool) {
	i := slices.IndexFunc(commands, func(c command) bool { return c.name == name })
	if i < 0 {
		return command{}, false
	}
	return commands[i], true
}

func usage(fs *flag.FlagSet) {
	fmt.Fprint(os.Stderr, "Usage: dill [flags] <command>\n\nCommands:\n")
	for _, c := range commands {
		if c.does != "" {
			fmt.Fprintf(os.Stderr, "  %-13s %s\n", c.name, c.does)
		}
	}
	fmt.Fprint(os.Stderr, "  import        Convert Compose or Quadlet files with dill-import, if it is on PATH\n\nFlags:\n")
	printFlags(fs)
	fmt.Fprint(os.Stderr, "  -v/-vv/-vvv/-vvvv\n    \tVerbosity level\n")
}
