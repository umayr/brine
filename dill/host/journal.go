package host

import (
	"context"
	"errors"

	"github.com/umayr/brine/dill/internal/coordination"
)

// journalError turns a journal failure into the Error callers see.
func journalError(err error) error {
	reason := ReasonStateUnavailable
	var blocked *coordination.BlockedError
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		reason = ReasonCancelled
	case errors.Is(err, coordination.ErrRequestInvalid), errors.Is(err, coordination.ErrNotBlocking):
		reason = ReasonInvalidRequest
	case errors.Is(err, coordination.ErrRequestNotFound):
		reason = ReasonNotFound
	case errors.Is(err, coordination.ErrRequestReused):
		reason = ReasonRequestIDReused
	case errors.Is(err, coordination.ErrStackBusy):
		reason = ReasonStackBusy
	case errors.As(err, &blocked):
		return &Error{Reason: ReasonStackBlocked, BlockingRequestID: blocked.RequestID}
	}
	return &Error{Reason: reason}
}

func result(r coordination.RequestRecord, err error) (Result, error) {
	if err != nil {
		return Result{}, journalError(err)
	}
	out := Result{
		RequestID: r.ID, Stack: r.Stack, Action: Action(r.Action), EngineID: r.Engine,
		Outcome: Outcome(r.Outcome), Reason: Reason(r.Reason), Events: r.Events, Acknowledged: r.Acknowledged,
	}
	if r.Phase != coordination.PhaseFinished {
		out.Outcome = OutcomeRunning
	}
	for _, item := range r.Resources {
		out.Resources = append(out.Resources, ResourceResult{
			Resource: Resource{Kind: ResourceKind(item.Kind), Name: item.Name, Service: item.Service},
			Verb:     Verb(item.Verb), State: ResourceState(item.State), Reason: Reason(item.Reason),
			Detail: item.Detail, ContainerID: item.ContainerID, ImageID: item.ImageID,
			Stopped: item.Stopped, Restarted: item.Restarted,
		})
	}
	out.Steps = recordedSteps(r.Steps, out.Outcome == OutcomeRunning)
	return out, nil
}
