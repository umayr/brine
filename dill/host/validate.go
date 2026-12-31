package host

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
)

// Limits on diagnostics.
const (
	MaxDiagnostics            = 32
	MaxDiagnosticMessageBytes = 300
)

// Diagnostic is one problem in a file of a recipe.
type Diagnostic struct {
	File    string // relative to Recipe.Root, with slashes
	Line    int    // from 1
	Column  int    // from 1, or 0 when unknown
	Message string // see the package documentation on detail text
}

// ValidateOptions locates Pkl, which is required. Stack, if set, is the name the
// recipe is deployed as, as [Request].Stack is for Plan: container names are then
// checked against it, as Plan and dill validate -p check them. Empty means the
// recipe's own name, or the one derived from the entrypoint's path, as dill
// validate does without -p.
type ValidateOptions struct {
	PklPath string
	Stack   string
	// MemoryLimit, when set, is how many bytes of data evaluating the recipe may
	// use; one that needs more is invalid. Only Linux keeps to it, and it does not
	// stop one large allocation, which can take over 2 GB for a moment before
	// Pkl ends. Evaluate one recipe at a time that nobody has read.
	MemoryLimit uint64
}

// DraftMemoryLimit is the MemoryLimit of a [Request.Draft].
const DraftMemoryLimit = 512 << 20

// Validation is what checking a recipe found.
type Validation struct {
	Valid bool
	// Reason and Detail say why an invalid recipe is, with
	// [ReasonEvaluationFailed], [ReasonSecretUnavailable] or [ReasonInvalidConfig].
	Reason Reason
	Detail string
	// Diagnostics locate the problems Dill could place. A recipe can be invalid
	// with none.
	Diagnostics []Diagnostic
	// Jobs are the names of a valid recipe's jobs, sorted.
	Jobs []string
	// Snapshots are the services of a valid recipe that have a snapshot block,
	// sorted, and SnapshotsStop says that saving one of them stops it.
	Snapshots     []string
	SnapshotsStop bool
	// Binds are the relative binds of a valid recipe's services and jobs, sorted
	// by path. [Imports] lists the files it imports.
	Binds []ProjectBind
	// Needs are what a valid recipe asks of the host and the engine, sorted.
	Needs []Need
	// Secrets are the files a valid recipe's services need, as
	// [Host.SecretRequirements] lists them. SecretsConflict says instead that one
	// is granted with different ownership or mode, which only a host refuses.
	Secrets         []SecretGrant
	SecretsConflict bool
}

// Validate evaluates a recipe and checks the configuration, as dill validate
// does, without the network. It needs no engine, takes no lock and writes no
// state, so it does not check what only an engine can.
//
// A non-nil entrypointText is evaluated in place of the entrypoint file's
// contents, confined to Root like the file, which is not written. Dill writes
// the text to a temporary dill-validate-*.pkl beside it and removes that before
// returning, so the directory must be writable.
//
// An invalid recipe is not an error: the error is an [*Error] for a check that
// could not run.
func Validate(ctx context.Context, options ValidateOptions, recipe Recipe, entrypointText *string) (Validation, error) {
	evaluator, path, err := prepare(options, recipe)
	if err != nil {
		return Validation{}, err
	}
	if entrypointText != nil {
		// Beside the entrypoint, so that relative imports resolve as they would.
		file, err := os.CreateTemp(filepath.Dir(path), "dill-validate-*.pkl")
		if err != nil {
			return Validation{}, &Error{Reason: ReasonInvalidRequest, Detail: "cannot write beside the entrypoint"}
		}
		defer os.Remove(file.Name())
		_, err = file.WriteString(*entrypointText)
		if err = errors.Join(err, file.Close()); err != nil {
			return Validation{}, &Error{Reason: ReasonInternal}
		}
		evaluator.Name = recipe.Entrypoint
		path = file.Name()
	}
	cfg, err := evaluator.Load(ctx, path)
	if err == nil {
		// The stack name Plan or dill validate would check names against.
		stack := options.Stack
		if stack == "" {
			stack = cfg.Name
		}
		if stack == "" {
			stack = config.DerivedStackName(filepath.Join(recipe.Root, recipe.Entrypoint))
		}
		if err = config.ValidateNames(cfg, stack); err != nil {
			err = &config.InvalidError{Err: err}
		}
	}
	if err == nil {
		grants, conflict := secretGrants(cfg)
		saved := cfg.SnapshotServices()
		stops := slices.ContainsFunc(saved, func(name string) bool { return !cfg.Services[name].Snapshot.WhileRunning() })
		// Relative binds resolve against BindRoot's part for the entrypoint, or
		// else against the folder that path is in.
		base := evaluator.BindBase
		if base == "" {
			base = filepath.Dir(path)
		}
		bound, err := binds(cfg, base)
		if err != nil {
			return Validation{}, &Error{Reason: ReasonInternal}
		}
		return Validation{Valid: true, Jobs: slices.Sorted(maps.Keys(cfg.Jobs)), Snapshots: saved, SnapshotsStop: stops, Binds: bound, Needs: needs(cfg), Secrets: grants, SecretsConflict: conflict != nil}, nil
	}

	return invalidity(ctx, err, recipe, evaluator)
}

// Imports names the files that a recipe imports, directly or through others,
// relative to Root and with slashes, without the entrypoint. Those outside Root
// start with ../ and are inside Repository. It evaluates nothing.
func Imports(ctx context.Context, options ValidateOptions, recipe Recipe) ([]string, error) {
	evaluator, path, err := prepare(options, recipe)
	if err != nil {
		return nil, err
	}
	files, err := evaluator.Imports(ctx, path)
	if err != nil {
		return nil, recipeError(ctx, err, recipe, evaluator)
	}
	return files, nil
}

// recipeError is invalidity as an error.
func recipeError(ctx context.Context, err error, recipe Recipe, evaluator *config.Confined) error {
	found, err := invalidity(ctx, err, recipe, evaluator)
	if err != nil {
		return err
	}
	return &Error{Reason: found.Reason, Detail: found.Detail, Diagnostics: found.Diagnostics}
}

// invalidity says why loading a recipe failed: an invalid recipe is a
// Validation, and a check that could not run is an error.
func invalidity(ctx context.Context, err error, recipe Recipe, evaluator *config.Confined) (Validation, error) {
	values := config.KnownValues(recipe.Variables, evaluator.Output)
	var evaluation *config.EvaluatorError
	var invalid *config.InvalidError
	switch {
	case ctx.Err() != nil:
		return Validation{}, contextError(ctx)
	case errors.Is(err, config.ErrSecretUnavailable):
		return Validation{Reason: ReasonSecretUnavailable, Detail: config.ErrSecretUnavailable.Error()}, nil
	case errors.As(err, &evaluation):
		return Validation{
			Reason:      ReasonEvaluationFailed,
			Detail:      detail(evaluation.Error(), values),
			Diagnostics: diagnostics(evaluation.Diagnostics, values),
		}, nil
	case errors.As(err, &invalid):
		return Validation{Reason: ReasonInvalidConfig, Detail: detail(invalid.Error(), values)}, nil
	}
	return Validation{}, &Error{Reason: ReasonInternal, Detail: detail(err.Error(), values)}
}

// Format returns text formatted as Pkl source. It reads no file.
func Format(ctx context.Context, options ValidateOptions, text string) (string, error) {
	if err := options.check(); err != nil {
		return "", err
	}
	formatted, err := (&config.Confined{Pkl: options.PklPath}).Format(ctx, text)
	switch {
	case err == nil:
		return formatted, nil
	case ctx.Err() != nil:
		return "", contextError(ctx)
	case errors.Is(err, config.ErrFormatSyntax):
		return "", &Error{Reason: ReasonEvaluationFailed, Detail: detail(err.Error(), nil)}
	}
	return "", &Error{Reason: ReasonInternal, Detail: detail(err.Error(), nil)}
}

func (o ValidateOptions) check() error {
	if !cleanAbsolute(o.PklPath) {
		return &Error{Reason: ReasonInvalidRequest, Detail: "PklPath must be a clean absolute path"}
	}
	return nil
}

// prepare checks a recipe and returns how to evaluate it and the path of its
// entrypoint, with symlinks resolved.
func prepare(options ValidateOptions, recipe Recipe) (*config.Confined, string, error) {
	refuse := func(why string) (*config.Confined, string, error) {
		return nil, "", &Error{Reason: ReasonInvalidRequest, Detail: why}
	}
	if err := options.check(); err != nil {
		return nil, "", err
	}
	for name, value := range recipe.Variables {
		// DILL_VAR_ names are the ones dill:helpers reads; the rest are Dill's own.
		reserved := strings.HasPrefix(name, "DILL_") && !strings.HasPrefix(name, "DILL_VAR_")
		if name == "" || reserved || strings.ContainsAny(name, "=\x00") || strings.ContainsRune(value, 0) {
			return refuse("Variables has a name or value that is not allowed")
		}
	}
	if !cleanAbsolute(recipe.Root) || !filepath.IsLocal(recipe.Entrypoint) {
		return refuse("Root must be a clean absolute path and Entrypoint a path inside it")
	}
	root, err := filepath.EvalSymlinks(recipe.Root)
	if err != nil {
		return refuse("Root cannot be read")
	}
	// The directory is resolved, not the file: a replacement text may stand in
	// for one that is not there.
	joined := filepath.Join(root, recipe.Entrypoint)
	dir, err := filepath.EvalSymlinks(filepath.Dir(joined))
	if err != nil {
		return refuse("the entrypoint's directory cannot be read")
	}
	path := filepath.Join(dir, filepath.Base(joined))
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	if inside, err := filepath.Rel(root, path); err != nil || !filepath.IsLocal(inside) {
		return refuse("Entrypoint leads outside Root")
	}
	repository := ""
	if recipe.Repository != "" {
		repository, err = filepath.EvalSymlinks(recipe.Repository)
		if err != nil || !cleanAbsolute(recipe.Repository) {
			return refuse("Repository must be a clean absolute path that can be read")
		}
		if within, err := filepath.Rel(repository, root); err != nil || !filepath.IsLocal(within) {
			return refuse("Root is not inside Repository")
		}
	}
	confined := &config.Confined{Pkl: options.PklPath, Repository: repository, Root: root, Variables: recipe.Variables, MemoryLimit: options.MemoryLimit}
	if recipe.BindRoot != "" {
		if !cleanAbsolute(recipe.BindRoot) {
			return refuse("BindRoot must be a clean absolute path")
		}
		info, err := os.Lstat(recipe.BindRoot)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0o022 != 0 {
			return refuse("BindRoot must be an existing directory, not a symlink, that only its owner can write")
		}
		// The entrypoint's directory inside Root, with Root's own path left out.
		within, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil || !filepath.IsLocal(within) {
			return refuse("Entrypoint leads outside Root")
		}
		confined.BindBase = filepath.Join(recipe.BindRoot, within)
	}
	return confined, path, nil
}

func cleanAbsolute(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path
}
