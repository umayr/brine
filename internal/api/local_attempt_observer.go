package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/localattempts"
	"github.com/umayr/brine/internal/store"
)

var errLocalAttemptUnavailable = errors.New("local attempt recording unavailable")

// observeLocalAttempt attaches metadata only. The runner records it at its
// launch boundary after protected admission. checkedTag must come from a
// successful server-side planstate comparison, never directly from a request.
func (h *stackHandler) observeLocalAttempt(ctx context.Context, r *http.Request, stack *store.Stack, action, checkedTag string) (context.Context, *localAttemptObserver, error) {
	actor := ""
	if r != nil {
		actor = auth.Identity(r)
	}
	if h.localAttempts != nil && r == nil {
		return ctx, nil, errLocalAttemptUnavailable
	}
	return h.observeLocal(ctx, actor, stack, action, checkedTag)
}

// observeLocal is the shared recorder for every local launch path: the HTTP API
// and webhook-started actions. It must run under stack admission.
func (h *stackHandler) observeLocal(ctx context.Context, actor string, stack *store.Stack, action, checkedTag string) (context.Context, *localAttemptObserver, error) {
	attempts := h.localAttempts
	if attempts == nil {
		return ctx, nil, nil
	}
	if stack == nil || stack.Name == "" || h.agent == nil || h.agent.Dill() == nil {
		return ctx, nil, errLocalAttemptUnavailable
	}
	runner := h.agent.Dill()
	if actor == "" ||
		(runner.Engine != "docker" && runner.Engine != "podman") || h.runtimeEngine != runner.Engine ||
		!filepath.IsAbs(runner.Socket) || filepath.Clean(runner.Socket) != runner.Socket {
		return ctx, nil, errLocalAttemptUnavailable
	}
	switch action {
	case "up":
		action = "deploy"
	case "deploy", "start", "stop", "restart", "down", "teardown":
	default:
		return ctx, nil, errLocalAttemptUnavailable
	}
	source := "workspace"
	if stack.Git != nil {
		source = "git"
	}
	revision := h.deployRevision(ctx, stack, action)
	// Length-delimited JSON prevents ambiguous concatenations; the stack scope
	// prevents correlation of the same endpoint across different stacks.
	encoded, err := json.Marshal([]string{"brine/local-attempt-target/v1", stack.Name, runner.Engine, runner.Socket})
	if err != nil {
		return ctx, nil, errLocalAttemptUnavailable
	}
	digest := sha256.Sum256(encoded)
	observer := &localAttemptObserver{
		ctx:   ctx,
		store: attempts,
		input: localattempts.Input{
			Stack: stack.Name, Actor: actor, Source: source, Action: action,
			TargetDigest: hex.EncodeToString(digest[:]), InputsTag: checkedTag, SourceRevision: revision,
			RegisteredAt: stack.CreatedAt, SourceUpdatedAt: stack.UpdatedAt,
		},
	}
	return dill.WithLifecycleObserver(ctx, observer), observer, nil
}

// deployRevision names the retained source revision only for a workspace
// deploy, looked up before launch while the caller holds stack admission. It is
// never derived later from the result or from the running containers.
func (h *stackHandler) deployRevision(ctx context.Context, stack *store.Stack, action string) string {
	if action != "deploy" || stack == nil || stack.Git != nil || h.sourceRevision == nil {
		return ""
	}
	return h.sourceRevision(ctx, stack)
}

// ObserveLocalAttempt records a non-HTTP local launch (a webhook action) in the
// same ledger and with the same source-revision lookup as the browser and API.
// Call it under stack admission before launching. A nil ledger records nothing;
// an error means no launch may start.
func (s *Startup) ObserveLocalAttempt(ctx context.Context, actor string, stack *store.Stack, action string) (context.Context, error) {
	ctx, _, err := s.sh.observeLocal(ctx, actor, stack, action, "")
	return ctx, err
}

// Started records reaching the launch boundary, not admission by Dill.
type localAttemptObserver struct {
	mu        sync.Mutex
	ctx       context.Context
	store     *localattempts.Store
	input     localattempts.Input
	attempted bool
	id        string
	startErr  error
	finished  bool
	finishErr error
	evidence  *dill.OperationEvidence
}

// Operation keeps Dill's reported outcome and effects for Finished.
func (o *localAttemptObserver) Operation(ev dill.OperationEvidence) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.evidence = &ev
}

func (o *localAttemptObserver) Started() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.attempted {
		o.attempted = true
		id, err := o.store.Begin(o.input, time.Now())
		if errors.Is(err, localattempts.ErrCapacity) {
			o.startErr = localattempts.ErrCapacity
		} else if err != nil || id == "" {
			o.startErr = errLocalAttemptUnavailable
		} else {
			o.id = id
		}
	}
	return o.startErr
}

func (o *localAttemptObserver) Finished(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.id == "" || o.finished {
		return
	}
	o.finished = true
	state, op := localAttemptState(o.ctx, err, o.evidence)
	o.finishErr = o.store.FinishOperation(o.id, state, time.Now(), op)
}

// localAttemptState prefers Dill's reported outcome and effects. Without a
// result, the old rule applies: an interrupted or unconfirmed run is unknown.
// Unknown outcome or effects, or a success contradicted by the process result,
// are unknown. A reported failure with effects none or partial returned an error.
func localAttemptState(ctx context.Context, err error, ev *dill.OperationEvidence) (localattempts.State, *localattempts.Operation) {
	if ev != nil {
		op := &localattempts.Operation{ID: ev.OperationID, Outcome: ev.Outcome, Effects: ev.Effects}
		if !ev.Reported {
			op.ID, op.Outcome, op.Effects = "", dill.OutcomeUnknown, dill.EffectsUnknown
		}
		switch {
		case !ev.Reported || ev.Contradicted || ev.Outcome == dill.OutcomeUnknown || ev.Effects == dill.EffectsUnknown:
			return localattempts.Unknown, op
		case ev.Outcome == dill.OutcomeSucceeded && err == nil && (ev.Effects == dill.EffectsComplete || ev.Effects == dill.EffectsNone):
			return localattempts.ReturnedOK, op
		case ev.Outcome == dill.OutcomeSucceeded:
			return localattempts.Unknown, op
		}
		return localattempts.ReturnedError, op
	}
	state := localattempts.ReturnedOK
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, dill.ErrProcessUnknown) {
		state = localattempts.Unknown
	} else if err != nil {
		state = localattempts.ReturnedError
	}
	return state, nil
}

func (o *localAttemptObserver) writeWarning(w io.Writer) {
	if o == nil || w == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.finishErr != nil {
		_, _ = io.WriteString(w, "\nWarning: local attempt result could not be recorded.\n")
	}
}
