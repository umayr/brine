package moves

import (
	"cmp"
	"context"
	"errors"
	"io"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
)

// passing reports an error that says nothing about the move: the link was lost,
// a host is away or busy, or Brine could not save. The step is tried again, and
// first asks what became of the last try. A stream without its end is a lost one.
func passing(err error) bool {
	var refused *hostdeploy.Refused
	switch {
	case errors.As(err, new(*Reason)):
		return false
	case errors.As(err, &refused):
		switch refused.Refusal.GetReason() {
		case "stack_busy", "engine_unavailable", "cancelled", "interrupted", "timeout":
			return true
		}
		return false
	case errors.Is(err, hosts.ErrNotConnected), errors.Is(err, hostdeploy.ErrNotReady), errors.Is(err, hostdeploy.ErrHostBusy), errors.As(err, new(*hostdeploy.TimeoutError)),
		errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled), errors.Is(err, errStorage), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return true
	}
	switch agentapi.ReasonOf(err) {
	case agentapi.ReasonBusy, agentapi.ReasonEngineUnavailable:
		return true
	case agentapi.ReasonUnknown:
		switch status.Code(err) {
		case codes.Unavailable, codes.Canceled, codes.DeadlineExceeded, codes.Aborted:
			return true
		}
	}
	return false
}

// hostError is an error of one host, by its ID.
type hostError struct {
	host string
	error
}

func (e hostError) Unwrap() error { return e.error }

func on(host string, err error) error {
	if err == nil || errors.As(err, new(hostError)) {
		return err
	}
	return hostError{host, err}
}

// hostOf is the name of the host that err is of, or "", and the error there.
func (m Move) hostOf(err error) (string, error) {
	var of hostError
	errors.As(err, &of)
	switch of.host {
	case "":
		return "", err
	case m.From.ID:
		return m.From.Name, of.error
	case m.To.ID:
		return m.To.Name, of.error
	}
	return "", of.error
}

func (m Move) trouble(err error) string {
	name, err := m.hostOf(err)
	return trouble(cmp.Or(name, "a host"), err)
}

// trouble is a passing error of host in words.
func trouble(host string, err error) string {
	switch {
	case errors.Is(err, errStorage):
		return "Brine cannot save the record of the move"
	case errors.Is(err, hosts.ErrNotConnected), status.Code(err) == codes.Unavailable, status.Code(err) == codes.Canceled:
		return host + " is not connected"
	}
	return host + " is busy or does not answer in time"
}

// reasonOf is an error that a person has to look at, in the words that are safe
// to show.
func (m Move) reasonOf(err error) *Reason {
	name, err := m.hostOf(err)
	why := *reasonOf(err)
	why.Host = cmp.Or(why.Host, name)
	return &why
}

func reasonOf(err error) *Reason {
	var reason *Reason
	var refused *hostdeploy.Refused
	var blocked *hostdeploy.BlockedError
	held, words := hostdeploy.HeldReason(err)
	switch {
	case errors.As(err, &reason):
		return reason
	case errors.As(err, &refused):
		return &Reason{Code: refused.Refusal.GetReason(), Detail: refused.Refusal.GetDetail()}
	case errors.As(err, &blocked):
		return &Reason{Code: "request_unresolved", Detail: "a request of the stack has no final answer", Remedy: "settle it in the stack's History"}
	case held != "":
		return &Reason{Code: held, Detail: words}
	case errors.Is(err, hosts.ErrNotFound):
		return &Reason{Code: "host_gone", Detail: "it is no longer paired"}
	case errors.Is(err, hostdeploy.ErrStackGone):
		return &Reason{Code: "stack_gone", Detail: "the stack is no longer in Brine"}
	case agentapi.ReasonOf(err) != agentapi.ReasonUnknown:
		return &Reason{Code: "host_failed", Detail: status.Convert(err).Message()}
	}
	return &Reason{Code: "failed", Detail: err.Error()}
}
