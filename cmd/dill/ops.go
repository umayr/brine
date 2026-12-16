package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/umayr/dill/core"
	"github.com/umayr/dill/internal/config"
	"github.com/umayr/dill/internal/dag"
	"github.com/umayr/dill/internal/loader"
	"github.com/umayr/dill/internal/orchestrator"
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

	return renderStatusText(os.Stdout, out)
}

func renderStatusText(dst io.Writer, out core.StatusResult) error {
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
		out.Stack, out.Engine, out.ConfigFile, out.Services, running, notRunning); err != nil {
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
		engineName := opts.Engine
		if engineName == "" {
			engineName = "podman"
		}
		engine, err := newEngine(ctx, engineName, opts)
		add("engine", err, engineName)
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
	engineName := opts.Engine
	if engineName == "" {
		engineName = "podman"
	}
	engine, err := newEngine(ctx, engineName, opts)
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
	engine, err := newEngine(ctx, st.Engine, opts)
	if err != nil {
		return err
	}
	defer engine.Close()

	names := []string{}
	if len(args) > 0 {
		cfg := st.Config
		for _, name := range args {
			names = append(names, cfg.Services[name].EffectiveContainerName(sn, name))
		}
	} else {
		names, err = engine.ListStack(ctx, sn)
		if err != nil {
			return fmt.Errorf("listing stack: %w", err)
		}
	}
	// Only a whole-stack ordinary rm clears job records.
	var jobs []string
	if len(args) == 0 && opts.operation == nil {
		if je, ok := any(engine).(orchestrator.JobEngine); ok {
			if jobs, err = je.ListJobs(ctx, sn); err != nil {
				return fmt.Errorf("listing job containers: %w", err)
			}
		}
	}
	if len(names) == 0 && len(jobs) == 0 {
		if !opts.Quiet {
			_, err := fmt.Printf("no containers found for stack %s\n", sn)
			return err
		}
		return nil
	}
	targets := make([]orchestrator.RemovalTarget, 0, len(names))
	for _, name := range names {
		service := ""
		for _, svc := range args {
			if st.Config.Services[svc].EffectiveContainerName(sn, svc) == name {
				service = svc
				break
			}
		}
		targets = append(targets, orchestrator.RemovalTarget{Name: name, Service: service})
	}
	intent, err := orchestrator.CaptureRemovalIntent(ctx, engine, sn, targets)
	if err != nil {
		return err
	}
	order, err := dag.NewRemovalOrder(st.Config, sn)
	if err != nil {
		return err
	}
	order.SortResources(intent.Resources)
	if err := opts.replaceRemovalIntent(intent, "removeStoppedCandidate", nil); err != nil {
		return err
	}
	if !opts.DryRun {
		msg := fmt.Sprintf("This will remove stopped containers for stack %s: %s", sn, removalSummary(intent))
		if len(jobs) > 0 {
			msg += fmt.Sprintf("\nStopped job containers and their recorded outcomes: %s", strings.Join(jobs, ", "))
		}
		ok, err := confirmDestructive(msg, opts)
		if err != nil {
			return fmt.Errorf("reading confirmation: %w", err)
		}
		if !ok {
			if !opts.Quiet {
				fmt.Fprintln(os.Stderr, "aborted")
			}
			return nil
		}
	}
	var errs []error
	for _, resource := range intent.Resources {
		name, id := resource.Name, resource.ID
		if err := order.Check(resource.Service); err != nil {
			errs = append(errs, err)
			continue
		}
		ok, err := intent.Revalidate(ctx, engine, resource)
		if err != nil {
			order.KeepPrerequisites(resource.Service)
			errs = append(errs, err)
			continue
		}
		if !ok {
			continue
		}
		cs, err := engine.ServiceStatus(ctx, id)
		if err != nil {
			if errors.Is(err, orchestrator.ErrNotFound) {
				continue
			}
			order.KeepPrerequisites(resource.Service)
			errs = append(errs, &orchestrator.ResourceError{Operation: "status", Resource: name, ID: id, Err: err})
			continue
		}
		if cs.State == "running" {
			order.KeepPrerequisites(resource.Service)
			if !opts.Quiet {
				if _, err := fmt.Printf("skipping running container %s\n", name); err != nil {
					errs = append(errs, err)
				}
			}
			continue
		}
		if opts.DryRun {
			if _, err := fmt.Fprintf(opts.output(), "would remove %s\n", name); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		if !opts.Quiet {
			printProgress(name, "removing")
		}
		ok, err = intent.Revalidate(ctx, engine, resource)
		if err != nil {
			order.KeepPrerequisites(resource.Service)
			errs = append(errs, err)
			continue
		}
		if !ok {
			continue
		}
		if err := engine.RemoveService(ctx, id); err != nil && !errors.Is(err, orchestrator.ErrNotFound) {
			order.KeepPrerequisites(resource.Service)
			errs = append(errs, &orchestrator.ResourceError{Operation: "remove (resource may be retained)", Resource: name, ID: id, Err: err})
		}
	}
	if opts.DryRun {
		for _, name := range jobs {
			if _, err := fmt.Fprintf(opts.output(), "would remove stopped job container %s\n", name); err != nil {
				errs = append(errs, err)
			}
		}
	} else if len(errs) == 0 && len(jobs) > 0 {
		_, err := orchestrator.RemoveJobs(ctx, engine, sn, false)
		errs = append(errs, err)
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
	binary, cmdArgs := engineCommand(engine, cmdArgs...)
	c := exec.CommandContext(ctx, binary, cmdArgs...)
	c.Env = engineEnvironment(engine)
	c.Stdout = os.Stdout
	c.Stderr = os.Stderr
	return c.Run()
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
	binary, cmdArgs := engineCommand(engine, cmdArgs...)
	c := exec.CommandContext(ctx, binary, cmdArgs...)
	c.Env = engineEnvironment(engine)
	c.Stdout = os.Stdout
	c.Stderr = os.Stderr
	return c.Run()
}
