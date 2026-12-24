package host

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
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

// ValidateOptions locates Pkl, and both paths are required. Stack, if
// set, is the name the recipe is deployed as, as [Request].Stack is for Plan:
// container names are then checked against it, as Plan and dill validate -p
// check them. Empty means the recipe's own name, or the one derived from the
// entrypoint's path, as dill validate does without -p.
type ValidateOptions struct {
	PklPath     string
	PklCacheDir string
	Stack       string
	// NoNetwork refuses every https: read and import, and with them the
	// download of a package that is not in PklCacheDir yet. A recipe that needs
	// one is reported with NeedsNetwork and was not checked.
	NoNetwork bool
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
	// NeedsNetwork says that the recipe could not be evaluated without the
	// network, which NoNetwork refused: nothing is known about it either way.
	NeedsNetwork bool
	// Needs are what a valid recipe asks of the host and the engine, sorted.
	Needs []Need
	// Secrets are the files a valid recipe's services need, as
	// [Host.SecretRequirements] lists them. SecretsConflict says instead that one
	// is granted with different ownership or mode, which only a host refuses.
	Secrets         []SecretGrant
	SecretsConflict bool
}

// Validate evaluates a recipe and checks the configuration, as dill validate
// does. It needs no engine, takes no lock and writes no state, so it does not
// check what only an engine can.
//
// A non-nil entrypointText is evaluated in place of the entrypoint file's
// contents, confined to Root like the file, which is not written. Dill writes
// the text to a temporary dill-validate-*.pkl beside it and removes that before
// returning, so the directory must be writable.
//
// For a recipe that evaluates and declares secrets, an invalid result has a
// fixed Detail and no diagnostics. One that does not evaluate cannot be known to
// declare any, and is reported like any other, as dill validate does.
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
	cfg, err := config.Load(config.WithConfinedEvaluation(ctx, evaluator), path)
	if err == nil {
		// The stack name Plan or dill validate would check container names against.
		stack := options.Stack
		if stack == "" {
			stack = cfg.Name
		}
		if stack == "" {
			stack = config.DerivedStackName(filepath.Join(recipe.Root, recipe.Entrypoint))
		}
		if err = config.ValidateContainerNames(cfg.Services, stack); err != nil {
			err = &config.InvalidError{Err: err}
		}
	}
	if err == nil {
		grants, conflict := secretGrants(cfg)
		return Validation{Valid: true, Jobs: slices.Sorted(maps.Keys(cfg.Jobs)), Needs: needs(cfg), Secrets: grants, SecretsConflict: conflict != nil}, nil
	}

	return invalidity(ctx, err, recipe, evaluator)
}

// invalidity says why loading a recipe failed: an invalid recipe is a
// Validation, and a check that could not run is an error.
func invalidity(ctx context.Context, err error, recipe Recipe, evaluator *config.Confined) (Validation, error) {
	values := knownValues(recipe.Variables, evaluator.Output)
	var evaluation *config.EvaluatorError
	var invalid *config.InvalidError
	switch {
	case ctx.Err() != nil:
		return Validation{}, contextError(ctx)
	// Once a recipe is known to declare secrets, why it is invalid is not
	// repeated, as config.Load does for the command.
	case errors.Is(err, config.ErrSecretUnavailable) || declaresSecrets(evaluator.Output):
		return Validation{Reason: ReasonSecretUnavailable, Detail: config.ErrSecretUnavailable.Error()}, nil
	case errors.As(err, &evaluation) && evaluator.NoNetwork && refusedNetwork(evaluation.Error()):
		return Validation{Reason: ReasonEvaluationFailed, Detail: "needs the network", NeedsNetwork: true}, nil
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

// refusedNetwork reports whether Pkl stopped at its allowlist on an https:
// address.
var refusedNetworkPattern = regexp.MustCompile("Refusing to (?:load module|read resource) `https:")

func refusedNetwork(message string) bool { return refusedNetworkPattern.MatchString(message) }

// declaresSecrets reports whether an evaluated configuration declares or grants
// a secret.
func declaresSecrets(evaluated []byte) bool {
	var out struct {
		Config struct {
			Secrets  []json.RawMessage
			Services map[string]struct{ Secrets []json.RawMessage }
			Jobs     map[string]struct{ Secrets []json.RawMessage }
		}
	}
	// A shape that does not decode still fills what it can.
	_ = json.Unmarshal(evaluated, &out)
	for _, service := range out.Config.Services {
		if len(service.Secrets) > 0 {
			return true
		}
	}
	for _, job := range out.Config.Jobs {
		if len(job.Secrets) > 0 {
			return true
		}
	}
	return len(out.Config.Secrets) > 0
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
	for _, path := range []string{o.PklPath, o.PklCacheDir} {
		if !cleanAbsolute(path) {
			return &Error{Reason: ReasonInvalidRequest, Detail: "PklPath and PklCacheDir must be clean absolute paths"}
		}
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
		if name == "" || strings.HasPrefix(name, "DILL_") || strings.ContainsAny(name, "=\x00") || strings.ContainsRune(value, 0) {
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
	confined := &config.Confined{Pkl: options.PklPath, CacheDir: options.PklCacheDir, Root: root, Variables: recipe.Variables}
	confined.NoNetwork, confined.MemoryLimit = options.NoNetwork, options.MemoryLimit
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
