package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/loader"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// errDoctorFoundIssues signals that one or more doctor checks failed. The
// report is already rendered; the caller exits non-zero without extra output.
var errDoctorFoundIssues = errors.New("doctor found issues")

func runStatus(ctx context.Context, opts commandOptions, args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	format := fs.String("format", "text", "output format: text or json")
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if err := validateFormat(*format, "text", "json"); err != nil {
		return err
	}
	if err := ensureNoArgs(fs.Args(), "status"); err != nil {
		return err
	}

	cfg, err := loadConfig(ctx, opts)
	if err != nil {
		return err
	}
	sn := resolveStackNameWithOptions(cfg, opts)
	taken, err := takeEngine(ctx, cfg, opts)
	if err != nil {
		return err
	}
	engine, err := openEngine(ctx, cfg, opts)
	if err != nil {
		return err
	}
	defer engine.Close()

	out, err := core.Status(ctx, engine, sn, cfg.Engine, opts.ConfigFile, len(cfg.Services))
	if err != nil {
		return err
	}
	if *format == "json" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}

	return renderStatusText(os.Stdout, out, taken != "")
}

func renderStatusText(dst io.Writer, out core.StatusResult, taken bool) error {
	engine := out.Engine
	if taken {
		engine += " (the recipe names none)"
	}
	var running, notRunning, inspectionFailed int
	for _, cs := range out.Containers {
		switch cs.State {
		case "running":
			running++
		case "error":
			inspectionFailed++
		default:
			notRunning++
		}
	}
	if _, err := fmt.Fprintf(dst, "Stack: %s\nEngine: %s\nConfig: %s\nServices: %d\nContainers: %d running, %d not running",
		out.Stack, engine, out.ConfigFile, out.Services, running, notRunning); err != nil {
		return err
	}
	if inspectionFailed > 0 {
		if _, err := fmt.Fprintf(dst, ", %d inspection failed", inspectionFailed); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprint(dst, "\n\n"); err != nil {
		return err
	}
	w := tabwriter.NewWriter(dst, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tSTATE\tSTATUS\tIMAGE\tPORTS")
	for _, cs := range out.Containers {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", cs.Name, cs.State, cs.Status, cs.Image, strings.Join(cs.Ports, ", "))
	}
	return w.Flush()
}

type doctorCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

func runDoctor(ctx context.Context, opts commandOptions, args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	format := fs.String("format", "text", "output format: text or json")
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if err := validateFormat(*format, "text", "json"); err != nil {
		return err
	}
	if err := ensureNoArgs(fs.Args(), "doctor"); err != nil {
		return err
	}

	checks := []doctorCheck{}
	add := func(name string, err error, detail string) {
		c := doctorCheck{Name: name, OK: err == nil, Detail: detail}
		if err != nil {
			c.Detail = err.Error()
		}
		checks = append(checks, c)
	}

	pkl, err := loader.FindPkl(ctx)
	if err == nil {
		var version string
		if version, err = loader.Version(ctx, pkl); err == nil {
			pkl = version + " at " + pkl
		}
	}
	add("pkl", err, pkl)

	cfg, err := loadConfig(ctx, opts)
	// Decoded grants can activate the guard even without explicit selectors.
	if opts.secretMode() || errors.Is(err, config.ErrSecretUnavailable) {
		return config.ErrSecretUnavailable
	}
	add("config", err, opts.ConfigFile)
	if err == nil {
		add("validate", config.Validate(ctx, opts.ConfigFile), opts.ConfigFile)
		engine, err := openEngine(ctx, cfg, opts)
		add("engine", err, cfg.Engine)
		if err == nil {
			engine.Close()
		}
	} else {
		// Without the recipe, whatever still names the stack.
		stack := &labelStack{Name: opts.StackName, Engine: opts.Engine}
		engine, err := stack.open(ctx, opts)
		add("engine", err, stack.Engine)
		if err == nil {
			engine.Close()
		}
	}

	ok := true
	for _, c := range checks {
		if !c.OK {
			ok = false
		}
	}
	if *format == "json" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(checks); err != nil {
			return err
		}
		if !ok {
			return errDoctorFoundIssues
		}
		return nil
	}
	return renderDoctorText(os.Stdout, checks)
}

func renderDoctorText(dst io.Writer, checks []doctorCheck) error {
	ok := true
	for _, c := range checks {
		status := "ok"
		if !c.OK {
			status = "fail"
			ok = false
		}
		if _, err := fmt.Fprintf(dst, "%-10s %s", status, c.Name); err != nil {
			return err
		}
		if c.Detail != "" {
			if _, err := fmt.Fprintf(dst, " (%s)", c.Detail); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintln(dst); err != nil {
			return err
		}
	}
	if !ok {
		return errDoctorFoundIssues
	}
	return nil
}

func runStacks(ctx context.Context, opts commandOptions, args []string) error {
	fs := flag.NewFlagSet("stacks", flag.ContinueOnError)
	addEngineFlag(fs, &opts)
	addEngineSocketFlag(fs, &opts)
	format := fs.String("format", "text", "output format: text or json")
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if err := validateFormat(*format, "text", "json"); err != nil {
		return err
	}
	if err := ensureNoArgs(fs.Args(), "stacks"); err != nil {
		return err
	}
	engine, err := (&labelStack{Engine: opts.Engine}).open(ctx, opts)
	if err != nil {
		return err
	}
	defer engine.Close()
	stacks, err := engine.ListStacks(ctx)
	if err != nil {
		return fmt.Errorf("listing stacks: %w", err)
	}
	if *format == "json" {
		if stacks == nil {
			stacks = []orchestrator.StackStatus{}
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(stacks)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tENGINE\tCONTAINERS\tRUNNING\tSTOPPED")
	for _, st := range stacks {
		fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%d\n", st.Name, st.Engine, st.Containers, st.Running, st.Stopped)
	}
	return w.Flush()
}

func runRm(ctx context.Context, opts commandOptions, args []string) error {
	fs := flag.NewFlagSet("rm", flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	addActionFlags(fs, &opts)
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	args = fs.Args()

	st, err := resolveLabelStack(ctx, opts)
	if err != nil {
		return err
	}
	if len(args) > 0 {
		if err := config.CheckNamespaceSelection(st.Config, args); err != nil {
			return err
		}
		if err := st.requireConfig("rm"); err != nil {
			return err
		}
		if _, err := selectServices(st.Config.Services, args, false); err != nil {
			return err
		}
	}
	sn := st.Name
	engine, err := st.open(ctx, opts)
	if err != nil {
		return err
	}
	defer engine.Close()

	release, err := lockHostStack(ctx, opts, engine, st.Engine, sn)
	if err != nil {
		return err
	}
	defer release()

	// Only a whole-stack rm clears job records.
	removal, err := core.ReviewRemoval(ctx, engine, core.RemovalRequest{Action: core.RemovalStopped, Stack: sn, Config: st.Config, Services: args})
	if err != nil {
		return err
	}
	jobs := jobNames(slices.DeleteFunc(slices.Clone(removal.Jobs), func(j orchestrator.JobContainer) bool { return j.Running }))
	if len(removal.Intent.Resources)+len(jobs) == 0 {
		if !opts.Quiet {
			_, err := fmt.Printf("no containers found for stack %s\n", sn)
			return err
		}
		return nil
	}
	if !opts.DryRun {
		msg := fmt.Sprintf("This will remove stopped containers for stack %s: %s", sn, removalSummary(removal.Intent))
		if len(jobs) > 0 {
			msg += "\nStopped job containers and their recorded outcomes: " + strings.Join(jobs, ", ")
		}
		if ok, err := confirmDestructive(ctx, msg, opts); err != nil || !ok {
			return err
		}
	}
	var errs []error
	say := func(format, name string) {
		_, err := fmt.Fprintf(opts.output(), format, name)
		errs = append(errs, err)
	}
	for _, c := range removal.Intent.Resources {
		if removal.Leaves(removal.States[c.ID]) {
			if !opts.Quiet {
				say("skipping running container %s\n", c.Name)
			}
		} else if opts.DryRun {
			say("would remove %s\n", c.Name)
		}
	}
	if !opts.DryRun {
		return errors.Join(append(errs, removal.Run(ctx, engine, engine, &printedRemoval{opts: opts, stack: sn}))...)
	}
	for _, name := range jobs {
		say("would remove stopped job container %s\n", name)
	}
	return errors.Join(errs...)
}

func runWait(ctx context.Context, opts commandOptions, args []string) error {
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	addActionFlags(fs, &opts)
	addTimeoutFlag(fs, &opts)
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if opts.DryRun {
		return usageError{"wait takes no --dry-run: it changes nothing"}
	}
	args = fs.Args()

	cfg, err := loadConfig(ctx, opts)
	if err != nil {
		return err
	}
	services, err := selectServices(cfg.Services, args, false)
	if err != nil {
		return err
	}
	sn := resolveStackNameWithOptions(cfg, opts)
	engine, err := openEngine(ctx, cfg, opts)
	if err != nil {
		return err
	}
	defer engine.Close()

	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	for name, svc := range services {
		containerName := svc.EffectiveContainerName(sn, name)
		for {
			ready, err := engine.IsReady(ctx, containerName, svc.HasHealthCheck())
			if err != nil {
				return fmt.Errorf("service %q readiness check: %w", name, err)
			}
			if ready {
				if !opts.Quiet {
					printProgress(name, "ready")
				}
				break
			}
			select {
			case <-time.After(500 * time.Millisecond):
			case <-ctx.Done():
				if errors.Is(ctx.Err(), context.Canceled) {
					return ctx.Err()
				}
				return fmt.Errorf("service %q did not become ready within timeout", name)
			}
		}
	}
	return nil
}

func runPort(ctx context.Context, opts commandOptions, args []string) error {
	fs := flag.NewFlagSet("port", flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	format := fs.String("format", "text", "output format: text or json")
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if err := validateFormat(*format, "text", "json"); err != nil {
		return err
	}
	if fs.NArg() < 1 || fs.NArg() > 2 {
		return usageError{"usage: dill port [flags] <service> [container-port]"}
	}
	cfg, err := loadConfig(ctx, opts)
	if err != nil {
		return err
	}
	service := fs.Arg(0)
	if _, ok := cfg.Services[service]; !ok {
		return usageError{fmt.Sprintf("unknown service %q", service)}
	}
	sn := resolveStackNameWithOptions(cfg, opts)
	engine, err := openEngine(ctx, cfg, opts)
	if err != nil {
		return err
	}
	defer engine.Close()
	cs, err := engine.ServiceStatus(ctx, cfg.Services[service].EffectiveContainerName(sn, service))
	if err != nil {
		return err
	}
	ports := cs.Ports
	if fs.NArg() == 2 {
		needle := fs.Arg(1)
		filtered := ports[:0]
		for _, p := range ports {
			if strings.Contains(p, "->"+needle+"/") || strings.Contains(p, "->"+needle) {
				filtered = append(filtered, p)
			}
		}
		ports = filtered
	}
	if *format == "json" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(ports)
	}
	return renderPortText(os.Stdout, ports)
}

func renderPortText(dst io.Writer, ports []string) error {
	for _, p := range ports {
		if _, err := fmt.Fprintln(dst, p); err != nil {
			return err
		}
	}
	return nil
}

func runTop(ctx context.Context, opts commandOptions, args []string) error {
	fs := flag.NewFlagSet("top", flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	args = fs.Args()
	if len(args) < 1 {
		return usageError{"usage: dill top <service> [engine args...]"}
	}
	cfg, err := loadConfig(ctx, opts)
	if err != nil {
		return err
	}
	service := args[0]
	if _, ok := cfg.Services[service]; !ok {
		return usageError{fmt.Sprintf("unknown service %q", service)}
	}
	sn := resolveStackNameWithOptions(cfg, opts)
	engine, err := openEngine(ctx, cfg, opts)
	if err != nil {
		return err
	}
	defer engine.Close()
	containerID, err := ownedServiceID(ctx, engine, sn, service, cfg.Services[service])
	if err != nil {
		return err
	}
	cmdArgs := append([]string{"top", containerID}, args[1:]...)
	return runEngineCLI(ctx, engine, nil, cmdArgs...)
}

func runCp(ctx context.Context, opts commandOptions, args []string) error {
	fs := flag.NewFlagSet("cp", flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	args = fs.Args()
	if len(args) != 2 {
		return usageError{"usage: dill cp <service>:<path> <host-path> | <host-path> <service>:<path>"}
	}
	cfg, err := loadConfig(ctx, opts)
	if err != nil {
		return err
	}
	sn := resolveStackNameWithOptions(cfg, opts)
	engine, err := openEngine(ctx, cfg, opts)
	if err != nil {
		return err
	}
	defer engine.Close()
	rewritten := append([]string{}, args...)
	for i, arg := range rewritten {
		service, path, ok := strings.Cut(arg, ":")
		if !ok {
			continue
		}
		svc, exists := cfg.Services[service]
		if !exists {
			return usageError{fmt.Sprintf("unknown service %q", service)}
		}
		id, err := ownedServiceID(ctx, engine, sn, service, svc)
		if err != nil {
			return err
		}
		rewritten[i] = id + ":" + path
	}
	cmdArgs := append([]string{"cp"}, rewritten...)
	return runEngineCLI(ctx, engine, nil, cmdArgs...)
}
