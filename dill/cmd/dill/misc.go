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
	"path/filepath"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/loader"
)

func runInit(opts commandOptions, args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	addFileFlag(fs, &opts)
	addActionFlags(fs, &opts)
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if err := ensureNoArgs(fs.Args(), "init"); err != nil {
		return err
	}
	if opts.DryRun {
		_, err := fmt.Printf("would create %s\n", opts.ConfigFile)
		return err
	}
	if _, err := os.Stat(opts.ConfigFile); err == nil {
		return fmt.Errorf("%s already exists", opts.ConfigFile)
	}
	if err := os.WriteFile(opts.ConfigFile, []byte(starterTemplate), 0644); err != nil {
		return fmt.Errorf("writing %s: %w", opts.ConfigFile, err)
	}
	if !opts.Quiet {
		if _, err := fmt.Printf("created %s\n", opts.ConfigFile); err != nil {
			return fmt.Errorf("creation completed, but writing confirmation failed: %w", err)
		}
	}
	return nil
}

func runValidate(ctx context.Context, opts commandOptions, args []string) (retErr error) {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	format := fs.String("format", "text", "output format: text, json, or operation-v1")
	stdin := fs.Bool("stdin", false, "read config from stdin instead of file")
	stack := ""
	stdinFile := ""
	defer func() {
		if opts.secretMode() {
			retErr = fixedSecretError(retErr)
		}
		if *format == "operation-v1" {
			outcome := "succeeded"
			if retErr != nil {
				outcome = "failed"
				if errors.Is(retErr, context.Canceled) || errors.Is(retErr, context.DeadlineExceeded) {
					outcome = "cancelled"
				} else if failureKind(retErr) == "invalid_input" {
					outcome = "invalid_input"
				}
			}
			result := struct {
				Version       string `json:"version"`
				Operation     string `json:"operation"`
				Outcome       string `json:"outcome"`
				EngineEffects string `json:"engineEffects"`
				Stack         string `json:"stack"`
			}{"dill.validate/1", "validate", outcome, "none", stack}
			if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
				retErr = fmt.Errorf("rendering failure: %w", err)
			}
		}
		if *format == "json" && retErr != nil {
			invalid := false
			var evaluator *config.EvaluatorError
			if stdinFile != "" && errors.As(retErr, &evaluator) {
				// Report the configured name, not the private temp file.
				for i := range evaluator.Diagnostics {
					if evaluator.Diagnostics[i].File == stdinFile {
						evaluator.Diagnostics[i].File = filepath.Base(opts.ConfigFile)
					}
				}
			}
			if err := json.NewEncoder(os.Stdout).Encode(failureObject(retErr, &invalid)); err != nil {
				retErr = fmt.Errorf("rendering failure: %w", err)
			}
		}
	}()
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if err := validateFormat(*format, "text", "json", "operation-v1"); err != nil {
		return err
	}
	if err := ensureNoArgs(fs.Args(), "validate"); err != nil {
		return err
	}
	if err := validateEngineOverride(opts.Engine); err != nil {
		return err
	}
	if opts.EnvFile != "" {
		if err := loadEnvFile(opts.EnvFile); err != nil {
			return fmt.Errorf("loading env file: %w", err)
		}
	}

	target := opts.ConfigFile
	if *stdin {
		abs, err := filepath.Abs(opts.ConfigFile)
		if err != nil {
			abs = opts.ConfigFile
		}
		tmp, err := os.CreateTemp(filepath.Dir(abs), "dill-validate-*.pkl")
		if err != nil {
			return fmt.Errorf("creating temp file: %w", err)
		}
		defer os.Remove(tmp.Name())

		if _, err := io.Copy(tmp, interruptibleReader{ctx, os.Stdin}); err != nil {
			tmp.Close()
			return fmt.Errorf("reading stdin: %w", err)
		}
		tmp.Close()
		target = tmp.Name()
		stdinFile = filepath.Base(target)
	}

	if opts.secretMode() {
		ctx = config.WithPrivateEvaluation(ctx)
	}
	var cfg *config.DillConfig
	var validateErr error
	cfg, validateErr = configLoader(ctx, target)
	if validateErr == nil {
		validateErr = validateTrustedStack(opts, cfg)
	}
	if validateErr == nil {
		if opts.Engine != "" {
			cfg.Engine = opts.Engine
		}
		if err := config.ValidateContainerNames(cfg.Services, resolveStackNameWithOptions(cfg, opts)); err != nil {
			validateErr = &config.InvalidError{Err: err}
		}
	}
	rejectSecrets := hasSecretGrants(cfg) && !opts.acceptsSecretFiles()
	if rejectSecrets {
		opts.secretDiagnostics.enable()
		opts.SafeSecrets = true
	}
	if validateErr == nil && rejectSecrets {
		validateErr = config.ErrSecretUnavailable
	}
	if opts.secretMode() {
		validateErr = fixedSecretError(validateErr)
	}

	if *format == "operation-v1" {
		if validateErr == nil {
			stack = resolveStackNameWithOptions(cfg, opts)
		}
		return validateErr
	}

	if *format == "json" {
		enc := json.NewEncoder(os.Stdout)
		if validateErr == nil {
			return enc.Encode(map[string]any{"valid": true})
		}
		return validateErr
	}

	if validateErr != nil {
		return validateErr
	}
	source := opts.ConfigFile
	if *stdin {
		source = "stdin"
	}
	if _, err := fmt.Fprintf(opts.output(), "%s is valid\n", source); err != nil {
		return fmt.Errorf("writing validation result: %w", err)
	}
	return nil
}

func runFmt(ctx context.Context, opts commandOptions, args []string) error {
	fs := flag.NewFlagSet("fmt", flag.ContinueOnError)
	addFileFlag(fs, &opts)
	addActionFlags(fs, &opts)
	stdin := fs.Bool("stdin", false, "read config from stdin, write formatted output to stdout")
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if err := ensureNoArgs(fs.Args(), "fmt"); err != nil {
		return err
	}

	bin, err := loader.FindPkl(ctx)
	if err != nil {
		return err
	}

	if *stdin {
		tmp, err := os.CreateTemp("", "dill-fmt-*.pkl")
		if err != nil {
			return fmt.Errorf("creating temp file: %w", err)
		}
		defer os.Remove(tmp.Name())

		if _, err := io.Copy(tmp, interruptibleReader{ctx, os.Stdin}); err != nil {
			tmp.Close()
			return fmt.Errorf("reading stdin: %w", err)
		}
		tmp.Close()

		cmd := exec.CommandContext(ctx, bin, "format", "-w", tmp.Name())
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("pkl format: %w", err)
		}

		out, err := os.ReadFile(tmp.Name())
		if err != nil {
			return fmt.Errorf("reading formatted output: %w", err)
		}
		_, err = os.Stdout.Write(out)
		return err
	}

	if opts.DryRun {
		_, err := fmt.Printf("would format %s\n", opts.ConfigFile)
		return err
	}

	if err := checkRecipeExists(opts.ConfigFile); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, bin, "format", "-w", opts.ConfigFile)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("pkl format: %w", err)
	}
	if !opts.Quiet {
		if _, err := fmt.Printf("formatted %s\n", opts.ConfigFile); err != nil {
			return fmt.Errorf("formatting completed, but writing confirmation failed: %w", err)
		}
	}
	return nil
}
