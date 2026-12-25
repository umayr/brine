package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"

	"github.com/umayr/brine/dill/internal/loader"
)

// InvalidError identifies invalid evaluated configuration independently of operational failures.
type InvalidError struct{ Err error }

func (e *InvalidError) Error() string { return e.Err.Error() }
func (e *InvalidError) Unwrap() error { return e.Err }

// EvaluatorError is a Pkl process failure whose cause cannot be reliably classified.
type EvaluatorError struct {
	Err error
	// Diagnostics are best-effort source locations parsed from Pkl's report.
	Diagnostics []Diagnostic
}

func (e *EvaluatorError) Error() string { return e.Err.Error() }
func (e *EvaluatorError) Unwrap() error { return e.Err }

// Load evaluates a .pkl config file and returns the parsed DillConfig.
// The pkl binary is located automatically (see internal/pklbin).
func Load(ctx context.Context, path string) (*DillConfig, error) { return load(ctx, path, true) }

// LoadAsWritten is Load without applying dill.lock, so image references are the
// ones the configuration declares.
func LoadAsWritten(ctx context.Context, path string) (*DillConfig, error) {
	return load(ctx, path, false)
}

// LoadForImageLock evaluates original references only for explicit lock generation.
func LoadForImageLock(ctx context.Context, path string) (*DillConfig, error) {
	return load(WithMachineEvaluation(ctx), path, false)
}

func load(ctx context.Context, path string, applyLock bool) (result *DillConfig, retErr error) {
	secretPrivate, _ := ctx.Value(privateEvaluationKey{}).(bool)
	machine, _ := ctx.Value(machineEvaluationKey{}).(bool)
	private := secretPrivate || machine
	if private {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}
	var cfg DillConfig
	var out []byte
	confined, _ := ctx.Value(confinedKey{}).(*Confined)
	defer func() {
		if secretPrivate && retErr != nil {
			retErr = ErrSecretUnavailable
			return
		}
		// A confined evaluation's caller knows the variables, and does this itself.
		var invalid *InvalidError
		if !private && confined == nil && errors.As(retErr, &invalid) {
			said := invalid.Error()
			if text := Redact(said, KnownValues(readVariables(path, nil), out)); text != said {
				retErr = &InvalidError{Err: errors.New(text)}
			}
		}
		if machine && retErr != nil {
			// Replace, do not wrap: no parser/evaluator/path diagnostics or raw
			// causes remain reachable via Error, Unwrap, errors.As or logs.
			var invalid *InvalidError
			var evaluator *EvaluatorError
			switch {
			case errors.Is(retErr, context.Canceled):
				retErr = context.Canceled
			case errors.Is(retErr, context.DeadlineExceeded):
				retErr = context.DeadlineExceeded
			case errors.As(retErr, &invalid):
				retErr = &InvalidError{Err: errors.New("Invalid configuration.")}
			case errors.As(retErr, &evaluator):
				retErr = &EvaluatorError{Err: errors.New("Configuration evaluator failed.")}
			default:
				retErr = errors.New("Configuration evaluation unavailable.")
			}
		}
	}()

	var pkl string
	var err error
	if confined == nil {
		if pkl, err = loader.FindPkl(ctx); err != nil {
			return nil, err
		}
	}

	if confined != nil {
		if out, err = confined.eval(ctx, path); err != nil {
			return nil, err
		}
	} else if private {
		env, scoped := ctx.Value(scopedEnvironmentKey{}).([]string)
		if scoped && !secretPrivate {
			// Resolve before assigning the restricted child environment. Discovery
			// remains the operator's existing parent-side policy.
			if !filepath.IsAbs(pkl) {
				pkl, err = exec.LookPath(pkl)
				if err == nil {
					pkl, err = filepath.Abs(pkl)
				}
				if err != nil {
					return nil, &EvaluatorError{Err: errors.New("Configuration evaluator failed.")}
				}
			}
		} else {
			env = nil
		}
		out, err = privatePklOutput(ctx, pkl, path, env)
		if err != nil {
			if machine && !secretPrivate {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, &EvaluatorError{Err: errors.New("Configuration evaluator failed.")}
			}
			return nil, ErrSecretUnavailable
		}
	} else {
		cmd := exec.CommandContext(ctx, pkl, "eval", path)
		out, err = cmd.Output()
		if err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("pkl eval: %w", ctx.Err())
			}
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				if plain, ok := missingImage(exitErr.Stderr); ok {
					return nil, &EvaluatorError{Err: errors.New(plain)}
				}
				values := KnownValues(readVariables(path, exitErr.Stderr), nil)
				report := plainReport(string(exitErr.Stderr))
				return nil, &EvaluatorError{Err: fmt.Errorf("pkl eval failed:\n%s", Redact(report, values)), Diagnostics: ParsePklDiagnostics([]byte(report), filepath.Dir(path), values...)}
			}
			return nil, fmt.Errorf("pkl eval: %w", err)
		}

	}

	if err := rejectDuplicateKeys(out); err != nil {
		return nil, &InvalidError{Err: fmt.Errorf("parsing pkl output: %w", err)}
	}
	var r map[string]json.RawMessage
	if err := json.Unmarshal(out, &r); err != nil {
		return nil, &InvalidError{Err: fmt.Errorf("parsing pkl output: %w", err)}
	}
	if len(r["config"]) == 0 || string(r["config"]) == "null" {
		return nil, &InvalidError{Err: fmt.Errorf("pkl output missing 'config' field")}
	}
	normalized, conditions, err := decodeDependencies(r["config"])
	if err != nil {
		return nil, &InvalidError{Err: err}
	}
	if err := decodeStrict(normalized, &cfg); err != nil {
		return nil, &InvalidError{Err: fmt.Errorf("parsing pkl output: %w", err)}
	}
	normalizeJobDefaults(cfg.Jobs)
	for name, conds := range conditions {
		cfg.Services[name].Conditions = conds.conditions
		cfg.Services[name].Policies = conds.policies
	}
	if err := validateDecodedShape(r["config"], &cfg); err != nil {
		return nil, &InvalidError{Err: err}
	}
	// Populate BaseDir on every service so relative bind-mount paths can be
	// resolved correctly regardless of the caller's working directory.
	absPath, err := filepath.Abs(path)
	if err != nil {
		absPath = path
	}
	baseDir := filepath.Dir(absPath)
	bindDir := baseDir
	if confined != nil && confined.BindBase != "" {
		bindDir = confined.BindBase
	}
	for _, svc := range cfg.Services {
		if svc != nil {
			svc.BaseDir = bindDir
			if svc.Snapshot != nil {
				svc.Snapshot.BaseDir = bindDir
			}
		}
	}
	for _, job := range cfg.Jobs {
		if job != nil {
			job.BaseDir = bindDir
		}
	}
	if err := BindVolumes(&cfg); err != nil {
		return nil, &InvalidError{Err: err}
	}
	if err := BindNetworks(&cfg); err != nil {
		return nil, &InvalidError{Err: err}
	}
	if err := BindNetworkOwners(&cfg); err != nil {
		return nil, &InvalidError{Err: err}
	}
	if err := ValidateRuntime(&cfg); err != nil {
		return nil, &InvalidError{Err: err}
	}
	if applyLock {
		l, err := ReadImageLock(filepath.Join(baseDir, "dill.lock"))
		if err != nil {
			return nil, &InvalidError{Err: err}
		}
		if l != nil {
			s, j := ImageReferences(&cfg)
			s, j, err = l.Resolve(s, j)
			if err != nil {
				return nil, &InvalidError{Err: err}
			}
			for k, v := range s {
				cfg.Services[k].Image = v
			}
			for k, v := range j {
				cfg.Jobs[k].Image = v
			}
		}
	}
	return &cfg, nil
}

var readVariable = regexp.MustCompile(`env:([A-Za-z_][A-Za-z0-9_]*)`)

// readVariables is the variables of the environment that a recipe file and the
// source lines Pkl quotes in a report say they read.
func readVariables(path string, report []byte) map[string]string {
	source, _ := os.ReadFile(path)
	read := map[string]string{}
	for _, text := range [][]byte{source, report} {
		for _, m := range readVariable.FindAllSubmatch(text, -1) {
			read[string(m[1])] = os.Getenv(string(m[1]))
		}
	}
	return read
}
