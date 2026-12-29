package hostengine

import (
	"context"
	"errors"

	cerrdefs "github.com/containerd/errdefs"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/umayr/brine/internal/agentapi"
)

// hostError says why a call failed in fixed words: the agent's own message is
// for logs. errors.Is works with the errdefs classes the local engine's errors
// have, with ErrResultUnknown, and with what caused it.
type hostError struct {
	text   string
	causes []error
}

func (e *hostError) Error() string   { return e.text }
func (e *hostError) Unwrap() []error { return e.causes }

var reasons = map[agentapi.Reason]struct {
	text  string
	class error
}{
	agentapi.ReasonInvalidArgument:   {"the host cannot take that request", cerrdefs.ErrInvalidArgument},
	agentapi.ReasonAccessDenied:      {"this host does not allow that", cerrdefs.ErrPermissionDenied},
	agentapi.ReasonNotFound:          {"not found on this host", cerrdefs.ErrNotFound},
	agentapi.ReasonBusy:              {"the host is busy with it", cerrdefs.ErrConflict},
	agentapi.ReasonLimitExceeded:     {"the answer is too large", cerrdefs.ErrResourceExhausted},
	agentapi.ReasonUnsupported:       {"the host does not do that", cerrdefs.ErrNotImplemented},
	agentapi.ReasonEngineUnavailable: {"the host's container engine is not answering", cerrdefs.ErrUnavailable},
}

// refused is a call turned down here, before the host was asked to do anything.
func refused(reason agentapi.Reason) error {
	return &hostError{text: reasons[reason].text, causes: []error{reasons[reason].class}}
}

// notSent is a call that never reached the host, such as to one that is not
// connected.
func notSent(err error) error {
	return &hostError{text: err.Error(), causes: []error{err, cerrdefs.ErrUnavailable}}
}

// failed is the error of a call that reached for the host. A reason the agent
// gives means nothing was changed, except INTERNAL, which does not say.
func failed(ctx context.Context, err error, change bool) error {
	out := &hostError{causes: []error{err}}
	if reason, ok := reasons[agentapi.ReasonOf(err)]; ok {
		out.text = reason.text
		out.causes = append(out.causes, reason.class)
	} else {
		out.text = "the host did not answer"
		if agentapi.ReasonOf(err) == agentapi.ReasonInternal {
			out.text = "the agent could not complete this"
		} else {
			out.causes = append(out.causes, cerrdefs.ErrUnavailable)
		}
		if change {
			out.text += "; the result is unknown, so check before trying again"
			out.causes = append(out.causes, ErrResultUnknown)
		}
	}
	if ctx.Err() != nil {
		out.causes = append(out.causes, ctx.Err())
	}
	return out
}

func readError(ctx context.Context, err error) error   { return failed(ctx, err, false) }
func changeError(ctx context.Context, err error) error { return failed(ctx, err, true) }

// TimedOut is whether a call ended because its deadline passed, whichever side
// noticed first: this process's context or the agent link's gRPC status.
func TimedOut(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || status.Code(err) == codes.DeadlineExceeded
}

// ReadFailed is a read's error, marked as a timeout when the read's own
// deadline has passed. The agent gets the same deadline and can notice it
// first, which must not make a slow engine look down.
func ReadFailed(ctx context.Context, err error) error {
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) && !TimedOut(err) {
		return errors.Join(ctx.Err(), err)
	}
	return err
}
