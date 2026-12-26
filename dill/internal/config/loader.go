package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/loader"
	"github.com/umayr/brine/dill/internal/schema"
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

// evaluation is how a recipe is evaluated and what of a failure is told. At most
// one of confined, private and masked is set.
type evaluation struct {
	confined *Confined
	private  bool // bounded, and every failure is ErrSecretUnavailable
	masked   bool // bounded, and a failure says no more than its kind
	lock     bool // apply dill.lock
}

// Load evaluates a .pkl config file and returns the parsed DillConfig.
// The pkl binary is located automatically (see internal/pklbin).
func Load(ctx context.Context, path string) (*DillConfig, error) {
	return load(ctx, path, evaluation{lock: true})
}

// LoadPrivate is Load for a recipe known to use secrets: a failure says nothing
// of its cause. It is no sandbox.
func LoadPrivate(ctx context.Context, path string) (*DillConfig, error) {
	return load(ctx, path, evaluation{private: true, lock: true})
}

// LoadAsWritten is Load without applying dill.lock, so image references are the
// ones the configuration declares.
func LoadAsWritten(ctx context.Context, path string) (*DillConfig, error) {
	return load(ctx, path, evaluation{})
}

// LoadForImageLock evaluates original references only for explicit lock generation.
func LoadForImageLock(ctx context.Context, path string) (*DillConfig, error) {
	return load(ctx, path, evaluation{masked: true})
}

func load(ctx context.Context, path string, how evaluation) (result *DillConfig, retErr error) {
	confined, bounded := how.confined, how.private || how.masked
	if bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}
	var cfg DillConfig
	var out []byte
	defer func() {
		if how.private && retErr != nil {
			retErr = ErrSecretUnavailable
			return
		}
		// A confined evaluation's caller knows the variables, and does this itself.
		var invalid *InvalidError
		if !bounded && confined == nil && errors.As(retErr, &invalid) {
			said := invalid.Error()
			if text := Redact(said, KnownValues(readVariables(path, nil), out)); text != said {
				retErr = &InvalidError{Err: errors.New(text)}
			}
		}
		if how.masked && retErr != nil {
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
	} else if bounded {
		_, err = schema.Evaluate(path, []string{"eval"}, func(from schema.Source, command []string) (report string, err error) {
			out, report, err = privatePklOutput(ctx, pkl, slices.Concat(command, offline(from, "file:"), []string{path}))
			return report, err
		})
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, &EvaluatorError{Err: err}
		}
	} else {
		var report string
		report, err = schema.Evaluate(path, []string{"eval"}, func(from schema.Source, command []string) (string, error) {
			var stderr bytes.Buffer
			cmd := exec.CommandContext(ctx, pkl, slices.Concat(command, offline(from, "file:"), []string{path})...)
			cmd.Stderr = &stderr
			var err error
			out, err = cmd.Output()
			return stderr.String(), err
		})
		if err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("pkl eval: %w", ctx.Err())
			}
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				if plain, ok := missingImage([]byte(report)); ok {
					return nil, &EvaluatorError{Err: errors.New(plain)}
				}
				if missing, ok := missingSetting([]byte(report), path, filepath.Base(path)); ok {
					return nil, missing
				}
				values := KnownValues(readVariables(path, []byte(report)), nil)
				report = plainReport(report)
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
	normalized, err := decodeNetworkKey(r["config"])
	if err != nil {
		return nil, &InvalidError{Err: err}
	}
	normalized, conditions, err := decodeDependencies(normalized)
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
	if how.lock {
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

// variablePrefix begins the environment name of a stack's variable.
// dill:helpers reads it by a name that no recipe file has to spell out.
const variablePrefix = "DILL_VAR_"

// readVariables is the variables of the environment whose values are not to be
// shown: every variable of the stack that is set, and those that a recipe file
// and the source lines Pkl quotes in a report say they read.
func readVariables(path string, report []byte) map[string]string {
	source, _ := os.ReadFile(path)
	read := map[string]string{}
	for _, text := range [][]byte{source, report} {
		for _, m := range readVariable.FindAllSubmatch(text, -1) {
			read[string(m[1])] = os.Getenv(string(m[1]))
		}
	}
	for _, entry := range os.Environ() {
		if name, value, _ := strings.Cut(entry, "="); strings.HasPrefix(name, variablePrefix) {
			read[name] = value
		}
	}
	return read
}
