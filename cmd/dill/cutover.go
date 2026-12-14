package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"

	"github.com/umayr/dill/internal/config"
	"github.com/umayr/dill/internal/cutover"
)

// errCutoverActionRequired is returned when the report lists at least one
// item that needs explicit operator action. The report is already rendered;
// the exit code (3) is the machine-readable signal.
var errCutoverActionRequired = errors.New("cutover requires action")

var composeProjectName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

func runCutover(ctx context.Context, opts commandOptions, args []string) (retErr error) {
	opts, restore := secretCommandOptions(opts, args)
	defer restore()

	fs := flag.NewFlagSet("cutover", flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	format := fs.String("format", "text", "output format: text or json")
	project := fs.String("compose-project", "", "Compose project name the stack was deployed under (Portainer: the stack name)")
	defer func() {
		if opts.secretMode() {
			retErr = fixedSecretError(retErr)
		}
		if *format == "json" && retErr != nil && !errors.Is(retErr, errCutoverActionRequired) {
			if err := json.NewEncoder(os.Stdout).Encode(map[string]any{"error": retErr.Error(), "kind": failureKind(retErr)}); err != nil {
				retErr = fmt.Errorf("rendering failure: %w", err)
			}
		}
	}()
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if err := validateFormat(*format, "text", "json"); err != nil {
		return err
	}
	if err := ensureNoArgs(fs.Args(), "cutover"); err != nil {
		return err
	}
	if *project != "" && !composeProjectName.MatchString(*project) {
		return usageError{"cutover: --compose-project must be a Compose project name (lowercase letters, digits, '_' or '-', starting with a letter or digit)"}
	}
	if opts.proofRequested() || opts.secretMode() {
		return config.ErrSecretUnavailable
	}
	cfg, err := loadConfig(ctx, opts)
	if err != nil {
		return err
	}
	if requiresSecretPreflight(opts, cfg) {
		return config.ErrSecretUnavailable
	}
	engine, err := openEngine(ctx, cfg, opts)
	if err != nil {
		return fmt.Errorf("initialising engine: %w", err)
	}
	defer engine.Close()
	// cutover.Source has inspection methods only: the report cannot mutate.
	src, ok := engine.(cutover.Source)
	if !ok {
		return fmt.Errorf("the %s engine adapter cannot inspect volumes, networks and ports; cutover is unavailable", cfg.Engine)
	}

	stack := resolveStackNameWithOptions(cfg, opts)
	if err := config.ValidateRuntime(cfg); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}
	if err := config.ValidateContainerNames(cfg.Services, stack); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}
	report, err := cutover.Build(ctx, cfg, stack, src, cutover.Options{ComposeProject: *project})
	if err != nil {
		return fmt.Errorf("building cutover report: %w", err)
	}
	if *format == "json" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			return fmt.Errorf("rendering report: %w", err)
		}
	} else if err := renderCutoverText(report, os.Stdout); err != nil {
		return fmt.Errorf("rendering report: %w", err)
	}
	if !report.Ready {
		return errCutoverActionRequired
	}
	return nil
}

var cutoverGroups = []struct {
	title string
	kinds []string
}{
	{"Containers", []string{cutover.KindContainer, cutover.KindComposeContainer, cutover.KindForeignContainer}},
	{"Volumes", []string{cutover.KindVolume, cutover.KindMissingExternalVolume, cutover.KindVolumeConflict, cutover.KindUnreferencedComposeVol}},
	{"Networks", []string{cutover.KindNetwork, cutover.KindMissingExternalNetwork, cutover.KindNetworkConflict}},
	{"Host ports", []string{cutover.KindPortInUse}},
	{"Bind sources (manual checks)", []string{cutover.KindBindCheck}},
}

func renderCutoverText(r *cutover.Report, w io.Writer) error {
	var err error
	printf := func(format string, a ...any) {
		if err == nil {
			_, err = fmt.Fprintf(w, format, a...)
		}
	}
	printf("Cutover report for stack %s\n", r.Stack)
	for _, g := range cutoverGroups {
		var items []cutover.Item
		for _, it := range r.Items {
			for _, k := range g.kinds {
				if it.Kind == k {
					items = append(items, it)
				}
			}
		}
		if len(items) == 0 {
			continue
		}
		printf("\n%s\n", g.title)
		for _, it := range items {
			printf("  [%s] %s %s: %s\n", it.Status, it.Kind, it.Resource, it.Detail)
			if it.Action != "" {
				printf("        action: %s\n", it.Action)
			}
		}
	}
	if n := r.Actions(); n > 0 {
		printf("\n%d action(s) required\n", n)
	} else {
		printf("\nReady for cutover\n")
	}
	return err
}
