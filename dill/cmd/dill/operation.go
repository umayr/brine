package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/umayr/brine/dill/internal/brokersecret"
	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
	"github.com/umayr/brine/dill/internal/preflight"
)

type operationState struct {
	broker       *brokersecret.Materialized
	recorder     *operation.Recorder
	config       *config.DillConfig
	declined     bool
	engine       *operation.Engine
	endpoint     string
	coordination *operationCoordination
	census       map[string]string
	named        *namedCapture
	listed       []string
	ctx          context.Context
	managed      *operation.ManagedExpectation
}

func (s *operationState) release() error {
	err := s.releaseEngine()
	if s.coordination != nil {
		err = errors.Join(err, s.coordination.close())
	}
	return err
}

func (s *operationState) releaseEngine() error {
	if s.engine == nil {
		return nil
	}
	engine := s.engine
	s.engine = nil
	return engine.Engine.Close()
}

func operationSupported(name string) bool {
	for _, supported := range operation.Operations {
		if name == supported {
			return true
		}
	}
	return false
}

func runOperationCapabilities(args []string) error {
	fs := flag.NewFlagSet("operation-capabilities", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	format := fs.String("format", "json", "output format: json")
	if fs.Parse(args) != nil || *format != "json" || fs.NArg() != 0 {
		return protocolExit{2}
	}
	features := []string{"explicitLocalSelector", "attended", "redactedSummary", "conservativeEffects"}
	qOperations, qEngines, qLayouts := []string{}, []string{}, []string{}
	if qualifiedNativeHost() {
		features = append(features, "optInQualifiedLocalCoordination")
		qOperations, qEngines, qLayouts = qualifiedOperations, qualifiedEngines, qualifiedLayouts
	}
	err := json.NewEncoder(os.Stdout).Encode(struct {
		Version                         string   `json:"version"`
		Operations                      []string `json:"operations"`
		Engines                         []string `json:"engines"`
		Features                        []string `json:"features"`
		QualifiedCoordinationOperations []string `json:"qualifiedCoordinationOperations,omitempty"`
		QualifiedCoordinationEngines    []string `json:"qualifiedCoordinationEngines,omitempty"`
		QualifiedCoordinationLayouts    []string `json:"qualifiedCoordinationLayouts,omitempty"`
	}{operation.Version, operation.Operations, []string{"docker", "podman"}, features, qOperations, qEngines, qLayouts})
	if err != nil {
		return protocolExit{1}
	}
	return nil
}

// operationOptionsAllowed is deliberately evaluated before config or engine
// access. Keep this check side-effect free so the support matrix is testable.
func operationOptionsAllowed(name string, opts commandOptions, noDeps bool, pull string, force bool) bool {
	if opts.EnvFile != "" {
		return false
	}
	if noDeps && name != "up" && name != "start" && name != "restart" {
		return false
	}
	if pull != "" && name != "up" {
		return false
	}
	if force && name != "teardown" {
		return false
	}
	if opts.ForceRecreate && name != "up" {
		return false
	}
	return !opts.DryRun || (name != "validate" && name != "plan" && name != "diff")
}

// emitOperationResult releases the engine before finalizing durable coordination.
// Keep terminal output after commit and local release: publishing sooner could
// report success for an outcome that was never durably recorded.
func emitOperationResult(w io.Writer, state *operationState, result *operation.Result, code int, errorCode, message string) error {
	closeErr := state.releaseEngine()
	if state.coordination != nil {
		closeErr = errors.Join(closeErr, state.coordination.closeTransport())
	}
	if closeErr != nil {
		result.Outcome = "unknown"
		code = 1
		errorCode = "ENGINE_CLOSE_FAILED"
		message = "Engine connection release failed. Inspect the target before retrying."
	}
	if errorCode != "" {
		result.Errors = append(result.Errors, operation.Error{Code: errorCode, Message: message})
	}
	state.recorder.Finish(result)
	if result.Effects == "unknown" && result.Outcome == "failed" {
		result.Outcome = "unknown"
	}
	if result.Outcome == "unknown" {
		result.Effects = "unknown"
	}
	if state.coordination != nil {
		if err := state.coordination.finish(result); err != nil {
			result.Outcome, result.Effects = "unknown", "unknown"
			result.Errors = append(result.Errors, operation.Error{Code: "COORDINATION_COMMIT_FAILED", Message: "Durable outcome unavailable. Inspect coordination state before retrying."})
			code = 1
		}
	}
	if state.release() != nil {
		// A local release failure after durable commit does not change engine effects.
		code = 1
		result.Errors = append(result.Errors, operation.Error{Code: "COORDINATION_RELEASE_FAILED", Message: "Engine outcome was recorded; local coordination cleanup failed."})
	}
	if code != 0 || result.Outcome != "succeeded" {
		result.ManagedResources = nil
	}
	if json.NewEncoder(w).Encode(result) != nil {
		return protocolExit{1}
	}
	if code != 0 {
		return protocolExit{code}
	}
	return nil
}

// runOperation is a separate, bounded CLI adapter, not a protocol extension.
// All negotiation/argument validation precedes evaluation or engine access.
func runOperation(ctx context.Context, args []string) error {
	return runOperationWithOwnership(ctx, args, nil)
}

func runOperationWithOwnership(ctx context.Context, args []string, managed *operation.ManagedExpectation) error {
	return runOperationScoped(ctx, args, managed, nil, nil, os.Stdout)
}
func runOperationScoped(ctx context.Context, args []string, managed *operation.ManagedExpectation, broker *brokersecret.Materialized, cfgInput *config.DillConfig, out io.Writer, profiles ...*coordination.BrokerProfile) error {
	restore := silenceSecretLogs()
	defer restore()
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return protocolExit{1}
	}
	result := operation.Result{Version: operation.Version, OperationID: "op_" + hex.EncodeToString(id[:]), Outcome: "invalid_input", Effects: "none", Resources: []operation.Resource{}, Errors: []operation.Error{}}
	state := &operationState{recorder: &operation.Recorder{}, managed: managed, broker: broker, config: cfgInput}
	defer state.release()
	emit := func(code int, errorCode, message string) error {
		return emitOperationResult(out, state, &result, code, errorCode, message)
	}
	profile, profileErr := scopedBrokerProfile(broker, profiles)
	if profileErr != nil {
		return emit(2, "INVALID_TARGET", "Invalid broker profile.")
	}
	bound := namedBindingIntent(args)
	if broker != nil && (!bound || cfgInput == nil || managed == nil || !managed.Valid() || len(args) == 0 || args[0] != "up") {
		return emit(2, "INVALID_ARGUMENTS", "Invalid broker operation.")
	}
	var namedInvocation preflight.Invocation
	if bound {
		var reason string
		namedInvocation, reason = preflight.ParseInvocation(args, true)
		if broker != nil {
			namedInvocation, reason = preflight.ParseBrokerInvocation(args, true)
		}
		if reason != "" {
			return emit(2, "INVALID_ARGUMENTS", "Invalid operation arguments.")
		}
		if !qualifiedNativeHost() {
			return emit(2, "UNSUPPORTED_COORDINATION", "Unsupported qualified coordination invocation.")
		}
	}
	if len(args) == 0 || !operationSupported(args[0]) {
		return emit(2, "UNSUPPORTED_OPERATION", "Unsupported operation. Use operation-capabilities discovery.")
	}
	name := args[0]
	result.Operation = name
	opts := commandOptions{ConfigFile: "compose.pkl", Timeout: 5 * time.Minute, operation: state}
	fs := flag.NewFlagSet("operation", flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	addActionFlags(fs, &opts)
	addTimeoutFlag(fs, &opts)
	fs.BoolVar(&opts.ForceRecreate, "force-recreate", false, "force recreate containers")
	fs.BoolVar(&opts.NoPrune, "no-prune", false, "retain omitted services during up")
	contract := fs.String("contract", "", "required operation contract version")
	format := fs.String("format", "json", "output format: json")
	noDeps := fs.Bool("no-deps", false, "omit dependencies")
	pull := fs.String("pull", "", "pull policy override")
	force := fs.Bool("force", false, "force image removal")
	coordOptions := coordinationOptions{profile: profile}
	coordOptions.flags(fs)
	if bound {
		fs.String("preflight-contract", "", "named preflight contract")
		fs.String("expect-preflight", "", "expected named selection")
	}
	fs.SetOutput(io.Discard)
	if fs.Parse(args[1:]) != nil {
		return emit(2, "INVALID_ARGUMENTS", "Invalid operation arguments.")
	}
	guardrailFlag := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "no-prune" {
			guardrailFlag = true
		}
	})
	if guardrailFlag && name != "up" {
		return emit(2, "INVALID_ARGUMENTS", "Unsupported options for this operation.")
	}
	if *contract != operation.Version {
		return emit(2, "UNSUPPORTED_CONTRACT", "Unsupported operation contract. Use operation-capabilities discovery.")
	}
	if *format != "json" {
		return emit(2, "UNSUPPORTED_FORMAT", "Unsupported operation format.")
	}
	if !operationOptionsAllowed(name, opts, *noDeps, *pull, *force) {
		return emit(2, "INVALID_ARGUMENTS", "Unsupported options for this operation.")
	}
	if *pull != "" && *pull != "always" && *pull != "missing" && *pull != "never" {
		return emit(2, "INVALID_ARGUMENTS", "Invalid pull policy.")
	}
	if (name == "validate" || name == "plan" || name == "diff" || name == "teardown") && fs.NArg() != 0 {
		return emit(2, "INVALID_ARGUMENTS", "Unexpected operation arguments.")
	}
	if opts.Timeout <= 0 || !opts.StackNameSet || config.ValidateSecretStackName(opts.StackName) != nil || !opts.EngineSocketSet || (opts.Engine != "docker" && opts.Engine != "podman") {
		return emit(2, "INVALID_TARGET", "Explicit local engine, socket and valid stack are required.")
	}
	endpoint, err := localEngineSocket(opts)
	if err != nil || endpoint == "" {
		return emit(2, "INVALID_TARGET", "Explicit local engine, socket and valid stack are required.")
	}
	opts.EngineSocket = endpoint
	if coordOptions.requested() {
		if err := coordOptions.validate(name, opts); err != nil {
			return emit(2, "UNSUPPORTED_COORDINATION", "Unsupported qualified coordination invocation.")
		}
		state.coordination = &operationCoordination{options: coordOptions, collectNamed: bound, broker: broker}
	}
	result.Target = &operation.Target{Engine: opts.Engine, EndpointDigest: operation.Digest(endpoint)}
	if broker != nil {
		result.Target.EndpointDigest = broker.Scope().EndpointDigest
	}
	result.Stack = opts.StackName
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	state.ctx = ctx
	if ctx.Err() != nil {
		result.Outcome = "cancelled"
		return emit(1, "CANCELLED", "Operation cancelled or deadline exceeded.")
	}
	if broker == nil {
		opts.secretFiles = &secretFileState{}
	}
	cfg, err := loadConfig(ctx, opts)
	if err == nil && broker == nil {
		switch name {
		case "up", "start", "restart", "plan", "diff":
			ctx, err = resolveSecretFiles(ctx, opts, cfg)
		default:
			ctx = opts.filelessContext(ctx, cfg)
		}
	}
	// No identifying metadata from this path is returned on failure.
	if errors.Is(err, config.ErrSecretUnavailable) || secretFilesUnavailable(err) {
		result.Target = nil
		result.Stack = ""
		result.Outcome = "failed"
		return emit(1, "SECRET_UNAVAILABLE", "Secret configuration or source unavailable.")
	}
	if err == nil {
		if validationErr := config.ValidateRuntime(cfg); validationErr != nil {
			err = &config.InvalidError{Err: validationErr}
		}
	}
	if err == nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	if err == nil {
		if _, selectionErr := selectServices(cfg.Services, fs.Args(), false); selectionErr != nil {
			err = selectionErr
		}
	}
	if err == nil {
		state.config = cfg
		opts.Quiet = true
		handlerArgs := append([]string{}, fs.Args()...)
		if *noDeps {
			handlerArgs = append([]string{"--no-deps"}, handlerArgs...)
		}
		if *pull != "" {
			handlerArgs = append([]string{"--pull", *pull}, handlerArgs...)
		}
		if *force {
			handlerArgs = append([]string{"--force"}, handlerArgs...)
		}
		if state.coordination != nil {
			err = state.coordination.prepare(ctx, opts, cfg, name, *pull)
		}
		if err == nil && bound {
			err = bindNamedOperation(ctx, opts, cfg, namedInvocation)
		}
		if err == nil && !bound && name != "validate" && name != "plan" && name != "diff" {
			err = preflightOperationOwnership(ctx, opts, cfg)
		}
		if err == nil && (name == "down" || name == "rm" || name == "teardown") {
			err = recordOperationRemovalIntent(ctx, opts, cfg, name, fs.Args())
		}
		if err == nil {
			switch name {
			case "validate":
				err = runValidate(ctx, opts, nil)
			case "plan":
				err = runPlan(ctx, opts, nil)
			case "diff":
				err = runDiff(ctx, opts, nil)
			case "up":
				err = runUp(ctx, opts, handlerArgs)
			case "down":
				err = runDown(ctx, opts, handlerArgs)
			case "stop":
				err = runStop(ctx, opts, handlerArgs)
			case "start":
				err = runStart(ctx, opts, handlerArgs)
			case "restart":
				err = runRestart(ctx, opts, handlerArgs)
			case "rm":
				err = runRm(ctx, opts, handlerArgs)
			case "teardown":
				err = runTeardown(ctx, opts, handlerArgs)
			}
		}
	}
	switch {
	case err == nil && state.declined:
		result.Outcome = "cancelled"
		return emit(0, "", "")
	case err == nil:
		if state.managed != nil {
			rows, receiptErr := managedReceipt(ctx, state)
			if receiptErr != nil {
				result.Outcome = "unknown"
				return emit(1, "MANAGED_EVIDENCE_UNAVAILABLE", "Exact resource evidence unavailable. Inspect the target before retrying.")
			}
			result.ManagedResources = &rows
		}
		result.Outcome = "succeeded"
		return emit(0, "", "")
	// A file changed between the check above and the handler.
	case secretFilesUnavailable(err):
		result.Target = nil
		result.Stack = ""
		result.Outcome = "failed"
		return emit(1, "SECRET_UNAVAILABLE", "Secret configuration or source unavailable.")
	case errors.Is(err, errPlanHasChanges):
		result.Outcome = "changes"
		if name == "diff" {
			return emit(0, "", "")
		}
		return emit(1, "", "")
	// A known secret refusal must clear identifying metadata even when the
	// context is cancelled concurrently. Keep legacy classification unchanged.
	case bound && errors.Is(err, config.ErrSecretUnavailable):
		result.Target = nil
		result.Stack = ""
		result.Outcome = "failed"
		return emit(1, "SECRET_UNAVAILABLE", "Secret configuration or source unavailable.")
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil:
		result.Outcome = "cancelled"
		return emit(1, "CANCELLED", "Operation cancelled or deadline exceeded.")
	case coordinationInspection(err):
		result.Outcome = "failed"
		return emit(1, "COORDINATION_INSPECTION_REQUIRED", "Unresolved coordination state. Inspect and explicitly acknowledge it before retrying.")
	case errors.Is(err, errNamedMismatch):
		result.Outcome = "failed"
		return emit(1, "PREFLIGHT_MISMATCH", "Reviewed resource selection changed. Review again before retrying.")
	case bound && errors.Is(err, errNamedCaptureUnavailable):
		result.Outcome = "failed"
		return emit(1, "PREFLIGHT_UNAVAILABLE", "Complete preflight evidence unavailable.")
	case failureKind(err) == "invalid_input":
		result.Outcome = "invalid_input"
		return emit(2, "INVALID_INPUT", "Invalid operation input.")
	default:
		result.Outcome = "failed"
		return emit(1, "OPERATION_FAILED", "Operation failed. Inspect the target before retrying if effects are uncertain.")
	}
}

// Census all declared and stack-listed container identities before any lifecycle
// writes. Reuse the invocation-owned engine for this census and every handler;
// individual handlers still revalidate immutable mutation targets independently.
func preflightOperationOwnership(ctx context.Context, opts commandOptions, cfg *config.DillConfig) error {
	engine, err := newEngine(ctx, cfg.Engine, opts)
	if err != nil {
		return err
	}
	stack := resolveStackNameWithOptions(cfg, opts)
	expected := map[string]string{}
	for service, svc := range cfg.Services {
		expected[svc.EffectiveContainerName(stack, service)] = service
	}
	listed, err := engine.ListStack(ctx, stack)
	if err != nil {
		return err
	}
	for _, name := range listed {
		if _, exists := expected[name]; !exists {
			expected[name] = ""
		}
	}
	names := make([]string, 0, len(expected))
	for name := range expected {
		names = append(names, name)
	}
	sort.Strings(names)
	captured := map[string]string{}
	for _, name := range names {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		id, err := orchestrator.OwnedID(ctx, engine, name, stack, expected[name])
		if err != nil {
			return err
		}
		captured[name] = id
	}
	opts.operation.census = captured
	opts.operation.listed = append([]string{}, listed...)
	return nil
}

// Publish only opaque preflight candidates. Existing handlers still decide
// whether each candidate is applicable and repeat their own ownership checks.
func recordOperationRemovalIntent(ctx context.Context, opts commandOptions, cfg *config.DillConfig, name string, services []string) error {
	state := opts.operation
	names := append([]string{}, state.listed...)
	if len(services) > 0 {
		names = nil
		for _, service := range services {
			names = append(names, cfg.Services[service].EffectiveContainerName(opts.StackName, service))
		}
	}
	sort.Strings(names)
	action := "stopRemove"
	if name == "rm" {
		action = "removeStoppedCandidate"
	}
	for _, container := range names {
		if id := state.census[container]; id != "" {
			state.recorder.Intent("container", id, action)
		}
	}
	if name != "teardown" {
		return nil
	}
	images := map[string]bool{}
	for _, svc := range cfg.Services {
		images[svc.Image] = true
	}
	imageNames := make([]string, 0, len(images))
	for image := range images {
		imageNames = append(imageNames, image)
	}
	sort.Strings(imageNames)
	for _, image := range imageNames {
		id, err := state.engine.LocalImageID(ctx, image)
		if err != nil {
			return err
		}
		if id != "" {
			state.recorder.Intent("image", id, "removeCandidate")
		}
	}
	volumes, err := state.engine.ListStackVolumes(ctx, opts.StackName)
	if err != nil {
		return err
	}
	sort.Strings(volumes)
	for _, volume := range volumes {
		state.recorder.Intent("volume", volume, "retain")
	}
	state.recorder.Intent("network", opts.StackName, "retain")
	return nil
}

func (o commandOptions) output() io.Writer {
	if o.operation != nil {
		return io.Discard
	}
	return os.Stdout
}

func (s *operationState) planned(p *plan.Plan, stack string) {
	for _, change := range p.Changes {
		action := "noop"
		switch change.Kind {
		case plan.KindCreate:
			action = "create"
		case plan.KindRecreate:
			action = "recreate"
		case plan.KindRemove:
			action = "remove"
		}
		s.recorder.Planned(strings.Join([]string{stack, change.Service}, "/"), action)
	}
}
