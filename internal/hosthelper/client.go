package hosthelper

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
)

var (
	// ErrNotSent means the helper was never asked, so nothing ran because of
	// this call.
	ErrNotSent = errors.New("the host helper was not asked")
	// ErrRefused means the helper did nothing for this call and recorded
	// nothing. From Lookup or Cancel it says nothing about the run.
	ErrRefused = errors.New("the host helper refused")
	// ErrMalformed, which comes with ErrNotSent, means a value that the helper
	// does not take, such as a name with a slash: it could never be allowed.
	ErrMalformed = errors.New("the host helper does not take these values")
	// ErrNotFound means the helper has no record of the run ID. That is not
	// proof that a request still on its way will not run; Cancel settles that.
	ErrNotFound = errors.New("the host helper has no record of this run")
)

// Outcome is the helper's answer about a run. The zero value comes with an
// error and has no state: treat it as unknown.
type Outcome struct {
	State    State
	ExitCode int    // of a Failed run
	Detail   string // short, and never script output
	lost     bool   // the helper's answer never arrived, or made no sense
}

// Client talks to a helper on its socket. It never resends a request: after a
// request has been sent, anything that goes wrong is an Unknown outcome, which
// the caller can Lookup.
type Client struct{ Socket string }

// Allowed reports whether name is listed, allowed for this stack and operation
// and its script is safe to run. Nil means yes, ErrRefused means no. It reserves
// nothing: a later Run can still be NotStarted, for example while another runs.
func (c Client) Allowed(ctx context.Context, name, stack string, op Operation) error {
	res, err := c.send(ctx, message{actionCheck, Request{Name: name, Stack: stack, Operation: op}})
	if err != nil {
		return err
	}
	switch res.State {
	case stateAllowed:
		return nil
	case stateRefused:
		return fmt.Errorf("%w: %s", ErrRefused, res.Detail)
	}
	return errors.New("the host helper did not answer the check")
}

// Run runs a listed script and waits for its result. Ending ctx stops the wait,
// not the script.
func (c Client) Run(ctx context.Context, req Request) (Outcome, error) {
	return c.outcome(ctx, message{actionRun, req})
}

// Lookup asks for the result of an earlier run.
func (c Client) Lookup(ctx context.Context, runID string) (Outcome, error) {
	return c.outcome(ctx, message{actionLookup, Request{RunID: runID}})
}

// Cancel stops a run. It answers Stopped when its processes are gone, Unknown
// or Running when that is not certain, and NotStarted when it never started. A
// finished run keeps its result, and asking again is safe. An error means that
// the cancel may not be recorded.
func (c Client) Cancel(ctx context.Context, runID string) (Outcome, error) {
	out, err := c.outcome(ctx, message{actionCancel, Request{RunID: runID}})
	if err == nil && out.lost {
		err = errors.New(out.Detail)
	}
	return out, err
}

func (c Client) outcome(ctx context.Context, m message) (Outcome, error) {
	res, err := c.send(ctx, m)
	if errors.Is(err, ErrNotSent) {
		return Outcome{}, err
	}
	lost := Outcome{State: Unknown, Detail: "the answer from the host helper was lost", lost: true}
	if err != nil {
		return lost, nil
	}
	if res.State == stateRefused {
		return Outcome{}, fmt.Errorf("%w: %s", ErrRefused, res.Detail)
	}
	if res.RunID != m.RunID {
		return lost, nil
	}
	out := Outcome{State: res.State, ExitCode: res.ExitCode, Detail: res.Detail}
	switch res.State {
	case stateNotFound:
		return Outcome{}, ErrNotFound
	case stateError:
		return Outcome{}, fmt.Errorf("the host helper: %s", res.Detail)
	case Succeeded, Stopped, Unknown, Running, NotStarted:
		if res.ExitCode == 0 {
			return out, nil
		}
	case Failed:
		if res.ExitCode > 0 {
			return out, nil
		}
	}
	return lost, nil
}

// send delivers one message and reads one answer. An error other than
// ErrNotSent leaves it unknown whether the helper acted.
func (c Client) send(ctx context.Context, m message) (response, error) {
	if err := m.validate(); err != nil {
		return response{}, fmt.Errorf("%w: %w: %v", ErrNotSent, ErrMalformed, err)
	}
	data, err := json.Marshal(m)
	if err != nil {
		return response{}, fmt.Errorf("%w: %v", ErrNotSent, err)
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", c.Socket)
	if err != nil {
		return response{}, fmt.Errorf("%w: %v", ErrNotSent, err)
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	if _, err := conn.Write(append(data, '\n')); err != nil {
		return response{}, err
	}
	line, err := bufio.NewReaderSize(conn, maxMessage).ReadSlice('\n')
	if err != nil {
		return response{}, err
	}
	var res response
	return res, json.Unmarshal(line, &res)
}
