package dill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/secretbindings"
	"github.com/umayr/dill/host"
)

// Runner shells out to the dill binary for stack lifecycle operations.
// Stack configuration and parsing remain dill's responsibility.
type Runner struct {
	Binary           string // path to dill binary, e.g. "dill" or "/usr/local/bin/dill"
	PklBinary        string // explicit operator-configured Pkl binary, if any
	Engine           string
	Socket           string
	ResolveStack     func(string) (string, error)
	CheckSource      func(string) error
	Variables        *configvars.Store        // non-secret legacy evaluation variables
	ObserveLifecycle LifecycleObserverFactory // optional startup-only durable event journal

	// BeforeLegacyAction is configured at startup to prohibit downgrade of known secret deployments.
	BeforeLegacyAction   func(context.Context, string) error
	BeforeLegacyValidate func(context.Context, string) error
	// PrepareSecrets writes managed secret files before an operation that can
	// start containers. Configured at startup.
	PrepareSecrets func(context.Context, string) error
	// ExplainSecrets names the secret files an operation could not use, or
	// returns "". Configured at startup.
	ExplainSecrets func(context.Context, string) string
	// SecretsDir, when set, is where Dill reads secret files.
	SecretsDir string
	// InProcess, when set, makes Validate, ValidateContent and Fmt use Dill's
	// host package inside Brine instead of the dill program. The source and
	// secret-record checks still come first. Set at startup.
	InProcess *host.ValidateOptions
	// Source retention additionally requires affirmative, current protection-state classification.
	CheckSourceProtection func(string) error

	Coordinator secretbindings.Coordinator
	quarantine  *secretbindings.Quarantine

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// LockStack coordinates Brine workspace and lifecycle operations for one stack.
func (r *Runner) LockStack(name string) func() {
	return r.Coordinator.Lock(secretbindings.DeploymentID(name))
}

// LockStackContext waits for the same coordinator lock as LockStack.
func (r *Runner) LockStackContext(ctx context.Context, name string) (func(), error) {
	return r.Coordinator.LockContext(ctx, secretbindings.DeploymentID(name))
}

// lockPath serialises lifecycle operations on the same stack so that a
// GitOps sync cannot run concurrently with a deploy triggered from the UI.
func (r *Runner) lockPath(path string) func() {
	r.mu.Lock()
	if r.locks == nil {
		r.locks = make(map[string]*sync.Mutex)
	}
	m := r.locks[path]
	if m == nil {
		m = &sync.Mutex{}
		r.locks[path] = m
	}
	r.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// New returns a Runner using the given binary path.
func New(binary string) *Runner {
	return &Runner{Binary: binary}
}

// PSContainer represents a container reported by `dill ps --format json`.
type PSContainer struct {
	Name   string   `json:"name"`
	ID     string   `json:"id"`
	State  string   `json:"state"`
	Status string   `json:"status"`
	Image  string   `json:"image"`
	Ports  []string `json:"ports"`
}

// FieldDiff is a single field-level difference within a plan change.
type FieldDiff struct {
	Field  string `json:"field"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// PlanChange is a single service change from `dill plan --format json`.
type PlanChange struct {
	Service string      `json:"service"`
	Kind    string      `json:"kind"` // create | recreate | restart | remove | noop
	Diffs   []FieldDiff `json:"diffs"`
}

// PlanSummary is the per-action count breakdown in a plan result.
type PlanSummary struct {
	Create   int `json:"create"`
	Recreate int `json:"recreate"`
	Restart  int `json:"restart"` // omitted by Dill when zero
	Remove   int `json:"remove"`
	Noop     int `json:"noop"`
}

// ResourceAction is a volume or network step from `dill plan`. Action is Dill's
// wording, such as "create managed" or "reuse external".
type ResourceAction struct {
	Name   string `json:"name"`
	Action string `json:"action"`
}

// Verb is the first word of the action: create, reuse or remove.
func (a ResourceAction) Verb() string {
	verb, _, _ := strings.Cut(a.Action, " ")
	return verb
}

// HookStep is a job Dill runs around the listed services' changes.
type HookStep struct {
	Phase    string   `json:"phase"`
	Job      string   `json:"job"`
	Services []string `json:"services"`
	Manual   bool     `json:"manual"` // omitted by Dill unless the job is manual
}

// ErrSecretUnavailable denies legacy execution of stacks whose secret history
// is present, unknown or unreadable. Strict-secret execution is retired.
var ErrSecretUnavailable = errors.New("strict secret functionality is disabled")

// PlanResult is the structured output of `dill plan --format json`.
type PlanResult struct {
	Volumes  []ResourceAction `json:"volumes"` // omitted by Dill when empty, as are networks and hooks
	Networks []ResourceAction `json:"networks"`
	Hooks    []HookStep       `json:"hooks"`
	Changes  []PlanChange     `json:"changes"`
	Summary  PlanSummary      `json:"summary"`
}

// ChangeCount returns the number of services, volumes and networks that would
// actually change. Noop services and reused resources are excluded so the UI does
// not report "2 changes" for an unchanged stack. Any other resource action
// counts, so an unrecognised one never reads as unchanged. Hooks only run with
// service changes and are not counted.
func (p *PlanResult) ChangeCount() int {
	if p == nil {
		return 0
	}
	n := p.Summary.Create + p.Summary.Recreate + p.Summary.Restart + p.Summary.Remove
	for _, resources := range [][]ResourceAction{p.Volumes, p.Networks} {
		for _, a := range resources {
			if a.Verb() != "reuse" {
				n++
			}
		}
	}
	return n
}

// executable resolves bare binary names only against the fixed subprocess PATH,
// not the ambient Brine process PATH used by exec.LookPath.
func (r *Runner) executable() string {
	if strings.ContainsRune(r.Binary, filepath.Separator) {
		return r.Binary
	}
	for _, dir := range []string{"/usr/local/bin", "/usr/bin", "/bin"} {
		path := filepath.Join(dir, r.Binary)
		if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0111 != 0 {
			return path
		}
	}
	return filepath.Join("/usr/local/bin", r.Binary)
}

// command gives each invocation a private, empty home rather than exposing the
// server operator's credentials or Pkl configuration. The caller must clean it
// up after the subprocess exits, including on start failure or cancellation.
func (r *Runner) command(ctx context.Context, args ...string) (*exec.Cmd, func(), error) {
	home, err := os.MkdirTemp("", "brine-dill-home-")
	if err != nil {
		return nil, nil, fmt.Errorf("create private Dill runtime home: %w", err)
	}
	absoluteHome, err := filepath.Abs(home)
	if err != nil {
		_ = os.RemoveAll(home)
		return nil, nil, fmt.Errorf("resolve private Dill runtime home: %w", err)
	}
	home = absoluteHome
	cleanup := func() { _ = os.RemoveAll(home) }
	cmd := exec.CommandContext(ctx, r.executable(), args...)
	configureProcessCancellation(cmd)
	cmd.WaitDelay = time.Second
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C", "LC_ALL=C", "HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, "config"), "XDG_CACHE_HOME=" + filepath.Join(home, "cache")}
	if r.PklBinary != "" {
		cmd.Env = append(cmd.Env, "DILL_PKL_PATH="+r.PklBinary)
	}
	if r.SecretsDir != "" {
		cmd.Env = append(cmd.Env, "DILL_SECRETS_DIR="+r.SecretsDir)
	}
	// Only stack-scoped invocations receive variables.
	if configPath := configArg(args); r.Variables != nil && configPath != "" {
		if r.ResolveStack == nil {
			cleanup()
			return nil, nil, errors.New("variable stack identity unavailable")
		}
		stack, err := r.ResolveStack(configPath)
		if err != nil {
			cleanup()
			return nil, nil, errors.New("variable stack identity unavailable")
		}
		values, err := r.Variables.Effective(stack)
		if err != nil {
			cleanup()
			return nil, nil, errors.New("configuration variables unavailable")
		}
		for key, value := range values {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	return cmd, cleanup, nil
}

// run executes the dill binary with the given arguments, streaming combined
// stdout+stderr to w. Returns an error if the process exits non-zero.
func (r *Runner) run(ctx context.Context, w io.Writer, args ...string) error {
	cmd, cleanup, err := r.command(ctx, args...)
	if err != nil {
		return err
	}
	defer cleanup()
	cmd.Stdout = w
	cmd.Stderr = w
	if err := r.runTracked(ctx, cmd); err != nil {
		return fmt.Errorf("dill %v: %w", args, err)
	}
	return nil
}

// capture keeps machine-readable stdout separate from bounded diagnostics.
func (r *Runner) capture(ctx context.Context, args ...string) (string, error) {
	out := captureBuffer{limit: 4 << 20}
	diagnostics := captureBuffer{limit: 64 << 10}
	cmd, cleanup, err := r.command(ctx, args...)
	if err != nil {
		return "", err
	}
	defer cleanup()
	cmd.Stdout = &out
	cmd.Stderr = &diagnostics
	err = r.runTracked(ctx, cmd)
	if err != nil && diagnostics.buf.Len() > 0 {
		err = fmt.Errorf("%w: %s", err, strings.TrimSpace(diagnostics.buf.String()))
	}
	if out.overflow || diagnostics.overflow {
		return "", errors.Join(errCaptureLimit, err)
	}
	return out.buf.String(), err
}

// lifecycleArgs binds Dill to Brine's trusted deployment identity and engine.
func (r *Runner) lifecycleArgs(path string, args ...string) ([]string, error) {
	if r.ResolveStack == nil || (r.Engine != "docker" && r.Engine != "podman") || !filepath.IsAbs(r.Socket) || filepath.Clean(r.Socket) != r.Socket {
		return nil, errors.New("lifecycle requires an explicit local engine endpoint")
	}
	name, err := r.ResolveStack(path)
	if err != nil || name == "" {
		return nil, errors.New("deployment identity unavailable")
	}
	return append([]string{"-f", path, "-p", name, "--engine", r.Engine, "--engine-socket", r.Socket}, args...), nil
}

// configArg returns the stack file of a stack-scoped invocation: the legacy
// leading -f, or the -f flag of an operation invocation.
func configArg(args []string) string {
	if len(args) >= 2 && args[0] == "-f" {
		return args[1]
	}
	if len(args) > 2 && args[0] == "operation" {
		for i := 2; i+1 < len(args); i++ {
			if args[i] == "-f" {
				return args[i+1]
			}
		}
	}
	return ""
}

// runLifecycle runs the legacy text command. Only Deploy still uses it: Dill's
// operation adapter refuses `up` for stacks with jobs, dependency policies,
// declared volumes or privileged services, which Brine deploys today.
func (r *Runner) runLifecycle(ctx context.Context, w io.Writer, path string, args ...string) error {
	argv, err := r.lifecycleArgs(path, args...)
	if err != nil {
		return err
	}
	if err = markLifecycleStarted(ctx); err != nil {
		return err
	}
	if err = r.run(ctx, w, argv...); err != nil {
		if errors.Is(err, ErrProcessUnknown) {
			return err
		}
		return errors.New("Dill lifecycle failed; an endpoint-pinning compatible Dill may be required")
	}
	return nil
}

// operationArgs binds an operation to Brine's trusted deployment identity and
// the explicit local engine endpoint. Flags precede service selections.
func (r *Runner) operationArgs(path, op string, flags, services []string) ([]string, string, error) {
	argv, err := r.lifecycleArgs(path)
	if err != nil {
		return nil, "", err
	}
	head := []string{"operation", op, "--contract", OperationVersion, "--format", "json"}
	return append(append(append(head, argv...), flags...), services...), argv[3], nil
}

const secretUnavailableCode = "SECRET_UNAVAILABLE"

// runOperation runs one dill.operation/1 invocation. Dill's stdout is parsed on
// its own; it is never merged with stderr, which is bounded and not forwarded.
// Only a valid result with outcome succeeded, no errors and a zero exit is
// success. Anything else, including missing, malformed, truncated or
// mismatched output, is an *OperationError and never success.
func (r *Runner) runOperation(ctx context.Context, w io.Writer, path, op string, flags []string, services ...string) error {
	argv, name, err := r.operationArgs(path, op, flags, services)
	if err != nil {
		return err
	}
	if err = markLifecycleStarted(ctx); err != nil {
		return err
	}
	out := captureBuffer{limit: operationMaxOutputBytes + 1}
	diagnostics := captureBuffer{limit: 64 << 10}
	cmd, cleanup, err := r.command(ctx, argv...)
	if err != nil {
		return err
	}
	defer cleanup()
	cmd.Stdout = &out
	cmd.Stderr = &diagnostics
	runErr := r.runTracked(ctx, cmd)
	unknown := &OperationError{Evidence: OperationEvidence{Operation: op, Outcome: OutcomeUnknown, Effects: EffectsUnknown}, unknown: true}
	fail := func(oe *OperationError) error {
		recordOperation(ctx, oe.Evidence)
		return oe
	}
	if errors.Is(runErr, ErrProcessUnknown) {
		unknown.Detail = "the Dill process could not be confirmed stopped"
		return fail(unknown)
	}
	if out.overflow {
		unknown.Detail = "the result exceeded its size limit"
		return fail(unknown)
	}
	result, decodeErr := DecodeOperationResult(out.buf.Bytes())
	if decodeErr != nil {
		unknown.Detail = "the terminal output was missing or malformed; a Dill that supports dill.operation/1 may be required"
		return fail(unknown)
	}
	// The result must answer exactly this request. The one exception is a
	// secret refusal, from which Dill removes the stack and target.
	secretRefusal := result.Outcome == OutcomeFailed && result.Stack == "" && result.Target == nil &&
		len(result.Errors) == 1 && result.Errors[0].Code == secretUnavailableCode && runErr != nil
	if result.Operation != op || (!secretRefusal && (result.Stack != name || result.Target == nil ||
		result.Target.Engine != r.Engine || result.Target.EndpointDigest != operationEndpointDigest(r.Socket))) {
		unknown.Detail = "the result did not match the request"
		return fail(unknown)
	}
	ev := OperationEvidence{Reported: true, OperationID: result.OperationID, Operation: op, Outcome: result.Outcome, Effects: result.Effects}
	codes := make([]string, 0, len(result.Errors))
	for _, e := range result.Errors {
		codes = append(codes, e.Code)
	}
	writeOperationSummary(w, result)
	clean := runErr == nil && len(result.Errors) == 0
	if result.Outcome == OutcomeSucceeded && clean && (result.Effects == EffectsComplete || result.Effects == EffectsNone) {
		recordOperation(ctx, ev)
		return nil
	}
	oe := &OperationError{Evidence: ev, Codes: codes}
	defer func() {
		// Dill's operation reports carry no file names, so ask for them.
		if oe.Detail == "" && slices.Contains(codes, secretUnavailableCode) && r.ExplainSecrets != nil {
			oe.Detail = r.ExplainSecrets(ctx, path)
		}
	}()
	switch {
	case result.Outcome == OutcomeSucceeded:
		// Exit status, fixed errors or effects other than none/complete contradict
		// the success. The reported axes stay as reported; the attempt is unknown.
		oe.Detail = "Dill's exit status, errors or effects contradict the reported success; inspect the target"
		oe.unknown, oe.Evidence.Contradicted = true, true
	case runErr == nil && !(result.Outcome == OutcomeCancelled && result.Effects == EffectsNone):
		// Only a declined confirmation legitimately exits 0 without success.
		oe.Detail = "Dill exited 0 for a result that was not a success; inspect the target"
		oe.unknown, oe.Evidence.Contradicted = true, true
	case result.Outcome == OutcomeCancelled && result.Effects == EffectsNone:
		oe.Detail = "nothing was started"
	case result.Outcome == OutcomeUnknown || result.Effects == EffectsUnknown:
		oe.unknown = true
	}
	return fail(oe)
}

// writeOperationSummary tells the operator what Dill reported. The operation
// adapter has no progress stream, so this is the whole machine-reported result.
func writeOperationSummary(w io.Writer, res *OperationResult) {
	if w == nil {
		return
	}
	fmt.Fprintf(w, "Dill operation %s %s: outcome %s, effects %s\n", res.OperationID, res.Operation, res.Outcome, res.Effects)
	for _, e := range res.Errors {
		fmt.Fprintf(w, "  %s: %s\n", e.Code, e.Message)
	}
	shown := 0
	for _, x := range res.Resources {
		if x.Effect == EffectsNone {
			continue
		}
		if shown++; shown > 32 {
			fmt.Fprintf(w, "  ... more resources in Dill's result\n")
			break
		}
		fmt.Fprintf(w, "  %s %s: %s\n", x.Kind, x.Action, x.Effect)
	}
	if res.ResourcesTruncated {
		fmt.Fprintf(w, "  resource list truncated by Dill\n")
	}
}

// checkSource rejects unsafe recipe paths before source-consuming commands.
func (r *Runner) checkSource(path string) error {
	if r.CheckSource != nil {
		return r.CheckSource(path)
	}
	return nil
}

// runLabelCleanup forces Dill's label-only fallback with a nonexistent config
// inside its private runtime home, never the workspace or process cwd.
func (r *Runner) runLabelCleanup(ctx context.Context, w io.Writer, path string, action ...string) error {
	argv, err := r.lifecycleArgs(path, action...)
	if err != nil {
		return err
	}
	cmd, cleanup, err := r.command(ctx)
	if err != nil {
		return err
	}
	defer cleanup()
	home := ""
	for _, e := range cmd.Env {
		if strings.HasPrefix(e, "HOME=") {
			home = strings.TrimPrefix(e, "HOME=")
			break
		}
	}
	if !filepath.IsAbs(home) {
		return errors.New("private cleanup context unavailable")
	}
	argv[1] = filepath.Join(home, "unavailable-config.pkl")
	cmd.Args = append([]string{cmd.Path}, argv...)
	cmd.Stdout = w
	cmd.Stderr = w
	if err = markLifecycleStarted(ctx); err != nil {
		return err
	}
	if err = r.runTracked(ctx, cmd); err != nil {
		if errors.Is(err, ErrProcessUnknown) {
			return err
		}
		if ctx.Err() != nil {
			return fmt.Errorf("Dill label cleanup interrupted: %w", ctx.Err())
		}
		return errors.New("Dill lifecycle failed; an endpoint-pinning compatible Dill may be required")
	}
	return nil
}

// checkOrdinaryAction is shared admission for ordinary plan/deploy/start/restart/teardown.
// Callers retain their operation-specific locking order.
// In particular, this is not authorization for broker or remote execution.
func (r *Runner) checkOrdinaryAction(ctx context.Context, pklPath string) error {
	if err := r.checkSource(pklPath); err != nil {
		return err
	}
	if r.BeforeLegacyAction != nil {
		return r.BeforeLegacyAction(ctx, pklPath)
	}
	return nil
}

// prepareSecrets runs after ordinary admission and before anything is launched.
func (r *Runner) prepareSecrets(ctx context.Context, pklPath string) error {
	if r.PrepareSecrets == nil {
		return nil
	}
	return r.PrepareSecrets(ctx, pklPath)
}

// Up deploys a stack by running `dill -f <pklPath> up`, streaming output to w.
// It stays on the legacy command: see runLifecycle.
func (r *Runner) Up(ctx context.Context, pklPath string, w io.Writer) (resultErr error) {
	ctx, finish, beginErr := r.observeLifecycle(ctx, pklPath, "deploy")
	if beginErr != nil {
		return beginErr
	}
	defer func() { finish(resultErr) }()
	defer r.lockPath(pklPath)()
	if err := r.checkOrdinaryAction(ctx, pklPath); err != nil {
		return err
	}
	if err := r.prepareSecrets(ctx, pklPath); err != nil {
		return err
	}
	return r.runLifecycle(ctx, w, pklPath, "up")
}

// Down stops and removes all containers in the stack.
func (r *Runner) Down(ctx context.Context, pklPath string, w io.Writer) (resultErr error) {
	ctx, finish, beginErr := r.observeLifecycle(ctx, pklPath, "down")
	if beginErr != nil {
		return beginErr
	}
	defer func() { finish(resultErr) }()
	defer r.lockPath(pklPath)()
	return r.runLabelCleanup(ctx, w, pklPath, "down")
}

// DownPreview writes what Down would remove for this stack and changes nothing.
// Like Down it works from labels alone, with no source or secret files.
func (r *Runner) DownPreview(ctx context.Context, pklPath string, w io.Writer) error {
	defer r.lockPath(pklPath)()
	return r.runLabelCleanup(ctx, w, pklPath, "down", "--dry-run")
}

// Stop stops running containers without removing them. Optional services
// narrow the operation to those service names; Dill resolves any dependencies.
func (r *Runner) Stop(ctx context.Context, pklPath string, w io.Writer, services ...string) (resultErr error) {
	if err := checkServices(services); err != nil {
		return err
	}
	ctx, finish, beginErr := r.observeLifecycle(ctx, pklPath, "stop")
	if beginErr != nil {
		return beginErr
	}
	defer func() { finish(resultErr) }()
	if len(services) > 0 {
		// Dill's label-only cleanup cannot map service names to containers; a
		// service-scoped stop needs the evaluated configuration.
		defer r.lockPath(pklPath)()
		if err := r.checkOrdinaryAction(ctx, pklPath); err != nil {
			return err
		}
		return r.runOperation(ctx, w, pklPath, "stop", nil, services...)
	}
	defer r.lockPath(pklPath)()
	return r.runLabelCleanup(ctx, w, pklPath, "stop")
}

// Start starts previously stopped containers, optionally only the named services.
func (r *Runner) Start(ctx context.Context, pklPath string, w io.Writer, services ...string) (resultErr error) {
	if err := checkServices(services); err != nil {
		return err
	}
	ctx, finish, beginErr := r.observeLifecycle(ctx, pklPath, "start")
	if beginErr != nil {
		return beginErr
	}
	defer func() { finish(resultErr) }()
	defer r.lockPath(pklPath)()
	if err := r.checkOrdinaryAction(ctx, pklPath); err != nil {
		return err
	}
	if err := r.prepareSecrets(ctx, pklPath); err != nil {
		return err
	}
	return r.runOperation(ctx, w, pklPath, "start", nil, services...)
}

// Restart stops then starts all containers, optionally only the named services.
func (r *Runner) Restart(ctx context.Context, pklPath string, w io.Writer, services ...string) (resultErr error) {
	if err := checkServices(services); err != nil {
		return err
	}
	ctx, finish, beginErr := r.observeLifecycle(ctx, pklPath, "restart")
	if beginErr != nil {
		return beginErr
	}
	defer func() { finish(resultErr) }()
	defer r.lockPath(pklPath)()
	if err := r.checkOrdinaryAction(ctx, pklPath); err != nil {
		return err
	}
	if err := r.prepareSecrets(ctx, pklPath); err != nil {
		return err
	}
	return r.runOperation(ctx, w, pklPath, "restart", nil, services...)
}

// Teardown runs the non-force Dill removal after the caller has explicitly
// confirmed the stack. Dill retains existing named volumes and networks.
func (r *Runner) Teardown(ctx context.Context, pklPath string, w io.Writer) (resultErr error) {
	ctx, finish, beginErr := r.observeLifecycle(ctx, pklPath, "teardown")
	if beginErr != nil {
		return beginErr
	}
	defer func() { finish(resultErr) }()
	defer r.lockPath(pklPath)()
	if err := r.checkOrdinaryAction(ctx, pklPath); err != nil {
		return errors.New("teardown requires readable, unprotected stack state; no operation started")
	}
	return r.runOperation(ctx, w, pklPath, "teardown", []string{"--yes"})
}

// PS lists containers in the stack using `dill ps --format json`.
// Returns an empty slice if the stack is not deployed.
func (r *Runner) PS(ctx context.Context, pklPath string) ([]PSContainer, error) {
	if err := r.checkSource(pklPath); err != nil {
		return nil, err
	}
	args, err := r.lifecycleArgs(pklPath, "ps", "--format", "json")
	if err != nil {
		return nil, err
	}
	out, err := r.capture(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("dill ps: %w", err)
	}
	var containers []PSContainer
	if err := json.Unmarshal([]byte(out), &containers); err != nil {
		return nil, fmt.Errorf("dill ps: invalid JSON: %w", err)
	}
	return containers, nil
}

// Plan returns a structured diff of what `dill up` would change.
// Exit 0 = no changes, exit 1 = has changes (not an error), exit 2 = error.
func (r *Runner) Plan(ctx context.Context, pklPath string) (plan *PlanResult, resultErr error) {
	ctx, finish, beginErr := r.observeLifecycle(ctx, pklPath, "plan")
	if beginErr != nil {
		return nil, beginErr
	}
	defer func() { finish(resultErr) }()
	if err := r.checkOrdinaryAction(ctx, pklPath); err != nil {
		return nil, err
	}
	if err := r.prepareSecrets(ctx, pklPath); err != nil {
		return nil, err
	}
	args, err := r.lifecycleArgs(pklPath, "plan", "--format", "json")
	if err != nil {
		return nil, err
	}
	if err = markLifecycleStarted(ctx); err != nil {
		return nil, err
	}
	out, err := r.capture(ctx, args...)
	if errors.Is(err, errCaptureLimit) {
		return nil, err
	}
	if err != nil && !isExitCode(err, 1) {
		if out != "" {
			return nil, fmt.Errorf("%s: %w", strings.TrimSpace(out), err)
		}
		return nil, fmt.Errorf("dill plan: %w", err)
	}
	var result PlanResult
	if jsonErr := json.Unmarshal([]byte(out), &result); jsonErr != nil {
		return nil, errors.Join(fmt.Errorf("dill plan: invalid JSON: %w", jsonErr), err)
	}
	// Dill always writes a changes array for a plan. Anything else, such as its
	// {error,kind} failure object on exit 1, must not read as "no changes".
	if result.Changes == nil {
		out = strings.TrimSpace(out)
		return nil, errors.Join(fmt.Errorf("dill plan: no plan result: %s", out), err)
	}
	return &result, nil
}

// Validate checks the .pkl file for errors using `dill validate --format json`,
// or Dill's host package when InProcess is set.
// Returns nil if the config is valid, or an error with the dill-reported message.
// Dill exits 1 for an invalid file even with --format json, so validity is read
// from the JSON on stdout, not from the exit code.
func (r *Runner) Validate(ctx context.Context, pklPath string) error {
	if err := r.checkSource(pklPath); err != nil {
		return err
	}
	if r.BeforeLegacyValidate != nil {
		if err := r.BeforeLegacyValidate(ctx, pklPath); err != nil {
			return err
		}
	}
	if r.InProcess != nil {
		return r.validateInProcess(ctx, pklPath, nil)
	}
	args, err := r.lifecycleArgs(pklPath, "validate", "--format", "json")
	if err != nil {
		return err
	}
	out, err := r.capture(ctx, args...)
	if answer, ok := validationAnswer(out, err); ok {
		return answer
	}
	if err != nil {
		// Preserve bounded stdout and stderr diagnostics on execution failure.
		if msg := strings.TrimSpace(out); msg != "" {
			return fmt.Errorf("%s: %w", msg, err)
		}
		return err
	}
	return parseValidateJSON(out)
}

// ValidateContent validates in-memory content using `dill validate --stdin`,
// or Dill's host package when InProcess is set.
// pklPath is used for directory context (PKL import resolution).
func (r *Runner) ValidateContent(ctx context.Context, pklPath, content string) error {
	if err := r.checkSource(pklPath); err != nil {
		return err
	}
	if r.BeforeLegacyValidate != nil {
		if err := r.BeforeLegacyValidate(ctx, pklPath); err != nil {
			return err
		}
	}
	if r.InProcess != nil {
		return r.validateInProcess(ctx, pklPath, &content)
	}
	stdout, stderr := captureBuffer{limit: 4 << 20}, captureBuffer{limit: 64 << 10}
	args, err := r.lifecycleArgs(pklPath, "validate", "--stdin", "--format", "json")
	if err != nil {
		return err
	}
	cmd, cleanup, err := r.command(ctx, args...)
	if err != nil {
		return err
	}
	defer cleanup()
	cmd.Stdin = strings.NewReader(content)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = r.runTracked(ctx, cmd)
	if stdout.overflow || stderr.overflow {
		return errors.Join(errCaptureLimit, err)
	}
	if answer, ok := validationAnswer(stdout.String(), err); ok {
		return answer
	}
	if err != nil {
		if errors.Is(err, ErrProcessUnknown) {
			return err
		}
		// Unexpected non-zero exit (e.g. binary not found). Fall back to raw output.
		out := stdout.String()
		if errOut := stderr.String(); errOut != "" {
			out = errOut
		}
		if msg := strings.TrimSpace(out); msg != "" {
			return fmt.Errorf("%s", msg)
		}
		return err
	}
	return parseValidateJSON(stdout.String())
}

// Fmt formats content using `dill fmt --stdin`, or Dill's host package when
// InProcess is set, returning the formatted output.
// The pklPath is used for context (directory resolution of PKL imports).
func (r *Runner) Fmt(ctx context.Context, pklPath, content string) (string, error) {
	if err := r.checkSource(pklPath); err != nil {
		return "", err
	}
	if r.InProcess != nil {
		return r.formatInProcess(ctx, content)
	}
	stdout, stderr := captureBuffer{limit: 4 << 20}, captureBuffer{limit: 64 << 10}
	cmd, cleanup, err := r.command(ctx, "-f", pklPath, "fmt", "--stdin")
	if err != nil {
		return "", err
	}
	defer cleanup()
	cmd.Stdin = strings.NewReader(content)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = r.runTracked(ctx, cmd)
	if stdout.overflow || stderr.overflow {
		return "", errors.Join(errCaptureLimit, err)
	}
	if err != nil {
		if errors.Is(err, ErrProcessUnknown) {
			return "", err
		}
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", fmt.Errorf("%s", msg)
		}
		if msg := strings.TrimSpace(stdout.String()); msg != "" {
			return "", fmt.Errorf("%s", msg)
		}
		return "", err
	}
	return stdout.String(), nil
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

const (
	maxDiagnostics       = 32
	maxDiagnosticMessage = 300
	maxDiagnosticFile    = 512
	maxDiagnosticLine    = 10_000_000
)

// decodeDiagnostics validates Dill's optional diagnostics array. It returns nil
// when the array is absent, empty or has any malformed entry: a wrong location
// is worse than none.
func decodeDiagnostics(raw json.RawMessage) []Diagnostic {
	if len(raw) == 0 {
		return nil
	}
	var entries []struct {
		File    *string `json:"file"`
		Line    *int    `json:"line"`
		Column  *int    `json:"column"`
		Message *string `json:"message"`
	}
	if err := json.Unmarshal(raw, &entries); err != nil || len(entries) == 0 || len(entries) > maxDiagnostics {
		return nil
	}
	out := make([]Diagnostic, 0, len(entries))
	for _, e := range entries {
		if e.File == nil || e.Line == nil || e.Message == nil || !validDiagnosticFile(*e.File) ||
			*e.Line < 1 || *e.Line > maxDiagnosticLine || len(*e.Message) == 0 || len(*e.Message) > maxDiagnosticMessage ||
			!utf8.ValidString(*e.Message) || strings.ContainsAny(*e.Message, "\r\n\x00") {
			return nil
		}
		d := Diagnostic{File: *e.File, Line: *e.Line, Message: *e.Message}
		if e.Column != nil {
			if *e.Column < 1 || *e.Column > maxDiagnosticLine {
				return nil
			}
			d.Column = *e.Column
		}
		out = append(out, d)
	}
	return out
}

func validDiagnosticFile(f string) bool {
	if f == "" || len(f) > maxDiagnosticFile || !utf8.ValidString(f) || strings.HasPrefix(f, "/") || strings.ContainsAny(f, "\\\x00") {
		return false
	}
	for _, r := range f {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	for _, part := range strings.Split(f, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return len(f) < 2 || f[1] != ':'
}

// parseValidateJSON parses the JSON output of `dill validate --format json`.
// Returns nil if valid, or an error with the dill-reported message if invalid.
// An evaluator failure with well-formed diagnostics is an *EvaluatorError.
func parseValidateJSON(out string) error {
	var resp struct {
		Valid       bool            `json:"valid"`
		Error       string          `json:"error"`
		Kind        string          `json:"kind"`
		Diagnostics json.RawMessage `json:"diagnostics"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &resp); err != nil {
		return fmt.Errorf("dill validate: invalid JSON: %w", err)
	}
	if !resp.Valid {
		msg := resp.Error
		if msg == "" {
			msg = "invalid configuration"
		}
		if resp.Kind == "evaluator_failure" {
			if diags := decodeDiagnostics(resp.Diagnostics); diags != nil {
				return &EvaluatorError{Message: msg, Diagnostics: diags}
			}
		}
		return fmt.Errorf("%s", msg)
	}
	return nil
}

// validationAnswer reads Dill's verdict from `dill validate --format json`.
// Dill prints it on stdout and exits 0 for a valid file, 1 for an invalid one
// and 2 for invalid input. It reports false when the program failed in another
// way, or when stdout holds no verdict, so that the caller keeps the output as
// a failure to run.
func validationAnswer(out string, err error) (error, bool) {
	if err != nil && (errors.Is(err, ErrProcessUnknown) || (!isExitCode(err, 1) && !isExitCode(err, 2))) {
		return nil, false
	}
	var verdict struct {
		Valid *bool `json:"valid"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(out)), &verdict) != nil || verdict.Valid == nil {
		return nil, false
	}
	// A failed exit that claims a valid file is not believed.
	if err != nil && *verdict.Valid {
		return nil, false
	}
	return parseValidateJSON(out), true
}

// isExitCode reports whether err is an exit with the given code.
func isExitCode(err error, code int) bool {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode() == code
	}
	return false
}

var servicePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)

// ValidService reports whether name is safe to pass to Dill as a service
// selector (never an option, never empty).
func ValidService(name string) bool { return servicePattern.MatchString(name) }

func checkServices(services []string) error {
	for _, s := range services {
		if !ValidService(s) {
			return errors.New("invalid service name; no operation started")
		}
	}
	return nil
}
