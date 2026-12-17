package host

import "context"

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

// ValidateOptions locates Pkl. Both fields are required.
type ValidateOptions struct {
	PklPath     string
	PklCacheDir string
}

// Validation is what checking a recipe found.
type Validation struct {
	Valid bool
	// Reason and Detail say why an invalid recipe is, with
	// [ReasonEvaluationFailed] or [ReasonInvalidConfig].
	Reason Reason
	Detail string
	// Diagnostics locate the problems Dill could place. A recipe can be invalid
	// with none.
	Diagnostics []Diagnostic
}

// Validate evaluates a recipe and checks the configuration, as dill validate
// does. It needs no engine, takes no lock and writes no state, so it does not
// check what only an engine can.
//
// A non-nil entrypointText is evaluated in place of the entrypoint file's
// contents, confined to Root like the file, which is not written.
//
// An invalid recipe is not an error: the error is an [*Error] for a check that
// could not run.
func Validate(ctx context.Context, options ValidateOptions, recipe Recipe, entrypointText *string) (Validation, error) {
	return Validation{}, ErrNotImplemented
}

// Format returns text formatted as Pkl source. It reads no file.
func Format(ctx context.Context, options ValidateOptions, text string) (string, error) {
	return "", ErrNotImplemented
}
