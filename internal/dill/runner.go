package dill

import (
	"context"
	"errors"
	"regexp"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/secretbindings"
)

// Runner holds what Brine checks before it touches a stack on this machine:
// the stack lock, the source and protected-state gates, and validation and
// formatting with Dill's host package inside Brine. It runs no dill program;
// stacks deploy through Brine's own agent.
type Runner struct {
	Engine       string
	Socket       string
	ResolveStack func(string) (string, error)
	CheckSource  func(string) error
	Variables    *configvars.Store // non-secret evaluation variables

	// BeforeLegacyAction is configured at startup to prohibit downgrade of known secret deployments.
	BeforeLegacyAction   func(context.Context, string) error
	BeforeLegacyValidate func(context.Context, string) error
	// InProcess is how Validate, ValidateContent and Fmt open Dill's host
	// package. Without it they answer that validation is unavailable. Set at
	// startup.
	InProcess *host.ValidateOptions
	// Source retention additionally requires affirmative, current protection-state classification.
	CheckSourceProtection func(string) error

	Coordinator secretbindings.Coordinator
}

// ErrSecretUnavailable refuses an action on a stack whose secret state cannot
// be classified.
var ErrSecretUnavailable = errors.New("strict secret functionality is disabled")

// errNoHostPackage answers when Dill's host package could not be opened.
var errNoHostPackage = errors.New("Dill's host package is unavailable, so the file cannot be checked; see Brine's log")

// New returns a Runner.
func New() *Runner { return &Runner{} }

// LockStack coordinates Brine workspace and lifecycle operations for one stack.
func (r *Runner) LockStack(name string) func() {
	return r.Coordinator.Lock(secretbindings.DeploymentID(name))
}

// LockStackContext waits for the same coordinator lock as LockStack.
func (r *Runner) LockStackContext(ctx context.Context, name string) (func(), error) {
	return r.Coordinator.LockContext(ctx, secretbindings.DeploymentID(name))
}

// ConfigureQuarantine runs before the Runner is shared with handlers. A stack
// with a process quarantine record left by an earlier release stays refused
// until the record is recovered offline.
func (r *Runner) ConfigureQuarantine(q *secretbindings.Quarantine) {
	if q != nil {
		r.Coordinator.CheckAdmission = q.Check
	}
}

// checkSource rejects unsafe recipe paths before source-consuming commands.
func (r *Runner) checkSource(path string) error {
	if r.CheckSource != nil {
		return r.CheckSource(path)
	}
	return nil
}

// Validate checks the .pkl file with Dill's host package. It returns nil, an
// *EvaluatorError, or an error with Dill's message.
func (r *Runner) Validate(ctx context.Context, pklPath string) error {
	return r.validate(ctx, pklPath, nil)
}

// ValidateContent checks content in place of the file at pklPath, which gives
// the folder its imports resolve in.
func (r *Runner) ValidateContent(ctx context.Context, pklPath, content string) error {
	return r.validate(ctx, pklPath, &content)
}

func (r *Runner) validate(ctx context.Context, pklPath string, content *string) error {
	if err := r.checkSource(pklPath); err != nil {
		return err
	}
	if r.BeforeLegacyValidate != nil {
		if err := r.BeforeLegacyValidate(ctx, pklPath); err != nil {
			return err
		}
	}
	if r.InProcess == nil {
		return errNoHostPackage
	}
	return r.validateInProcess(ctx, pklPath, content)
}

// Fmt formats content with Dill's host package. pklPath names the file the
// content is for.
func (r *Runner) Fmt(ctx context.Context, pklPath, content string) (string, error) {
	if err := r.checkSource(pklPath); err != nil {
		return "", err
	}
	if r.InProcess == nil {
		return "", errNoHostPackage
	}
	return r.formatInProcess(ctx, content)
}

// Diagnostic is one Pkl source location reported by Dill for an evaluator
// failure. File is relative to the config file's directory with "/" separators.
type Diagnostic struct {
	File    string
	Line    int
	Column  int // 0 when Dill did not report one
	Message string
}

// EvaluatorError is a validation failure that carries Dill's per-line
// diagnostics. Error is the unchanged Dill message.
type EvaluatorError struct {
	Message     string
	Diagnostics []Diagnostic
}

func (e *EvaluatorError) Error() string { return e.Message }

var servicePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)

// ValidService reports whether name is safe to pass to Dill as a service
// selector (never an option, never empty).
func ValidService(name string) bool { return servicePattern.MatchString(name) }
