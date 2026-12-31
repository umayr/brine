package dill

import (
	"context"
	"errors"
	"regexp"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/secretbindings"
	"github.com/umayr/brine/internal/store"
)

// Runner holds what Brine checks before it touches a stack on this machine:
// the stack lock, the source checks, and validation and
// formatting with Dill's host package inside Brine. It runs no dill program;
// stacks deploy through Brine's own agent.
type Runner struct {
	Engine string
	Socket string
	// ResolveStack says which stack a recipe's path is of.
	ResolveStack func(path string) (id store.StackID, name string, err error)
	CheckSource  func(string) error
	Variables    *configvars.Store // non-secret evaluation variables
	// InProcess is how Validate, ValidateContent and Fmt open Dill's host
	// package. Without it they answer that validation is unavailable.
	InProcess *host.ValidateOptions

	// deploys.New sets Held and Repository: what answers them is made with this
	// runner.

	// Held, when set, says why nothing may evaluate the stack's source with its
	// variables, or nil.
	Held func(stack store.StackID) error
	// Repository is the Git repository of a stack that has a folder of its own in
	// one, and nil for any other.
	Repository func(ctx context.Context, stack store.StackID) (*Repository, error)

	Coordinator secretbindings.Coordinator

	live turns
	// used is what [Copy.Uses] answered last for each stack.
	used usesCache
}

// ErrStackUnresolved refuses a recipe that cannot be matched to one stack or read.
var ErrStackUnresolved = errors.New("Brine cannot match this recipe to one readable stack")

// errNoHostPackage answers when Dill's host package could not be opened.
var errNoHostPackage = errors.New("Dill's host package is unavailable, so the file cannot be checked; see Brine's log")

// New returns a Runner.
func New() *Runner { return &Runner{} }

// LockStack coordinates Brine workspace and lifecycle operations for one stack.
func (r *Runner) LockStack(id store.StackID) func() {
	return r.Coordinator.Lock(secretbindings.DeploymentID(string(id)))
}

// LockStackContext waits for the same coordinator lock as LockStack.
func (r *Runner) LockStackContext(ctx context.Context, id store.StackID) (func(), error) {
	return r.Coordinator.LockContext(ctx, secretbindings.DeploymentID(string(id)))
}

// RunStackContext is LockStackContext for an operation that leaves the stack's
// source as it is, such as a deploy: the stack can be read meanwhile.
func (r *Runner) RunStackContext(ctx context.Context, id store.StackID) (func(), error) {
	return r.Coordinator.RunContext(ctx, secretbindings.DeploymentID(string(id)))
}

// ReadStackContext waits until nothing can be changing the stack's source, so
// that it is not read half written. Hold it for the reading only.
func (r *Runner) ReadStackContext(ctx context.Context, id store.StackID) (func(), error) {
	return r.Coordinator.ReadContext(ctx, secretbindings.DeploymentID(string(id)))
}

// checkSource rejects unsafe recipe paths before source-consuming commands.
func (r *Runner) checkSource(path string) error {
	if r.CheckSource != nil {
		return r.CheckSource(path)
	}
	return nil
}

// Validate checks the .pkl file with Dill's host package. It returns nil, an
// *EvaluatorError, or an error with Dill's message. It works on a private copy
// of the file's folder, as [Runner.Copy] does; a caller that holds the stack's
// lock takes the copy itself and releases the lock before checking it.
func (r *Runner) Validate(ctx context.Context, pklPath string) error {
	return r.validate(ctx, pklPath, nil)
}

// ValidateContent checks content in place of the file at pklPath, which gives
// the folder its imports resolve in.
func (r *Runner) ValidateContent(ctx context.Context, pklPath, content string) error {
	return r.validate(ctx, pklPath, &content)
}

func (r *Runner) validate(ctx context.Context, pklPath string, content *string) error {
	c, err := r.Copy(ctx, pklPath)
	if err != nil {
		return err
	}
	defer c.Close()
	return c.Validate(ctx, content)
}

// Backable is what a recipe has that a backup can be made of: its jobs, and the
// services with a snapshot block. SnapshotsStop says that saving one of those
// stops it.
type Backable struct {
	Jobs, Snapshots []string
	SnapshotsStop   bool
}

// Backable evaluates the .pkl file and returns what of it can be backed up. An
// error means that this is not known, which is not the same as there being
// nothing.
func (r *Runner) Backable(ctx context.Context, pklPath string) (Backable, error) {
	c, err := r.Copy(ctx, pklPath)
	if err != nil {
		return Backable{}, err
	}
	defer c.Close()
	result, err := c.evaluate(ctx, nil)
	if err != nil {
		return Backable{}, err
	}
	jobs, err := answer(result, c.folder)
	if err != nil {
		return Backable{}, err
	}
	return Backable{Jobs: jobs, Snapshots: result.Snapshots, SnapshotsStop: result.SnapshotsStop}, nil
}

// Jobs evaluates the .pkl file and returns the names of its jobs. An error means
// they are not known, which is not the same as there being none.
func (r *Runner) Jobs(ctx context.Context, pklPath string) ([]string, error) {
	found, err := r.Backable(ctx, pklPath)
	return found.Jobs, err
}

// ConfinedSecrets are the secret files the services of the .pkl file need, as
// far as it says with stand-ins for its variables. So it may be asked of source that is held.
func (r *Runner) ConfinedSecrets(ctx context.Context, pklPath string) ([]host.SecretGrant, error) {
	c, err := r.copy(ctx, pklPath)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	for name, value := range c.variables {
		c.variables[name] = configvars.StandIn(name, value)
	}
	c.memory = host.DraftMemoryLimit
	result, err := c.evaluate(ctx, nil)
	if err != nil {
		return nil, err
	}
	if _, err := answer(result, c.folder); err != nil {
		return nil, err
	}
	if result.SecretsConflict {
		return nil, errors.New("a secret is granted with different ownership or mode")
	}
	return result.Secrets, nil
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
