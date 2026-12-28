package agentapi

import (
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const errorDomain = "brine.agent"

// PullDiskFullText is the start of the error an agent puts in a pull's progress
// when the engine's disk is too full to pull: what follows says how full.
// PullDiskUnknownStatus is its step when the free space could not be read.
const (
	PullDiskFullText      = "the engine's disk is too full: "
	PullDiskUnknownStatus = "disk not checked"
)

// PullLoginText is the error an agent puts in a pull's progress when the
// engine's answer is definitely a missing or wrong login.
const PullLoginText = "the engine reported that the registry needs a login"

// PullNotSentText is the start of that error when host.LoginGuard blocked a
// saved login and nothing was pulled. What host.LoginBlock reads follows.
const PullNotSentText = "the login was not sent: "

// Reason is the fixed code an agent gives for a failed call.
type Reason string

const (
	// ReasonUnknown means there is no recognised reason: the connection broke,
	// or this build does not know the code. For a call that changes something,
	// the result is unknown too.
	ReasonUnknown Reason = ""

	ReasonInvalidArgument   Reason = "INVALID_ARGUMENT"
	ReasonAccessDenied      Reason = "ACCESS_DENIED"
	ReasonNotFound          Reason = "NOT_FOUND"
	ReasonBusy              Reason = "BUSY"
	ReasonLimitExceeded     Reason = "LIMIT_EXCEEDED"
	ReasonUnsupported       Reason = "UNSUPPORTED"
	ReasonEngineUnavailable Reason = "ENGINE_UNAVAILABLE"
	// ReasonInternal means the agent failed. It does not say whether a change
	// took effect.
	ReasonInternal Reason = "INTERNAL"
)

var reasonCodes = map[Reason]codes.Code{
	ReasonInvalidArgument:   codes.InvalidArgument,
	ReasonAccessDenied:      codes.PermissionDenied,
	ReasonNotFound:          codes.NotFound,
	ReasonBusy:              codes.Aborted,
	ReasonLimitExceeded:     codes.ResourceExhausted,
	ReasonUnsupported:       codes.Unimplemented,
	ReasonEngineUnavailable: codes.Unavailable,
	ReasonInternal:          codes.Internal,
}

// NewError returns a gRPC error carrying reason. The message is sent to Brine
// and logged there, so it must not contain secrets or container output.
func NewError(reason Reason, message string) error {
	code, ok := reasonCodes[reason]
	if !ok {
		return status.Error(codes.Internal, message)
	}
	st, err := status.New(code, message).WithDetails(&errdetails.ErrorInfo{Domain: errorDomain, Reason: string(reason)})
	if err != nil {
		return status.Error(code, message)
	}
	return st.Err()
}

// ReasonOf returns the agent's reason for err, or ReasonUnknown.
func ReasonOf(err error) Reason {
	for _, detail := range status.Convert(err).Details() {
		info, ok := detail.(*errdetails.ErrorInfo)
		if !ok || info.GetDomain() != errorDomain {
			continue
		}
		if reason := Reason(info.GetReason()); reasonCodes[reason] != codes.OK {
			return reason
		}
	}
	return ReasonUnknown
}
