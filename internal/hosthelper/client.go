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
	// ErrRefused means the helper answered that this request did not run.
	ErrRefused = errors.New("the host helper refused")
	// ErrNotFound means the helper has no record of the run ID. That is not
	// proof that a request still on its way will not run; Cancel settles that.
	ErrNotFound = errors.New("the host helper has no record of this run")
)

// Outcome is the helper's answer about a run. The zero value, which comes with
// an error, is not a success: treat it as unknown.
type Outcome struct {
	Status   Status
	ExitCode int    // of a Failed run
	Detail   string // short, and never script output
	Running  bool   // the script is still running
	Ended    bool   // from Cancel: no process of the run is left
}

// Client talks to a helper on its socket. It never resends a request: after a
// request has been sent, anything that goes wrong is an Unknown outcome, which
// the caller can Lookup.
type Client struct{ Socket string }

// Check reports whether name is listed, allowed for this stack and operation and
// its script is safe to run. Nil means yes, ErrRefused means no. It reserves
// nothing: a later Run can still be refused, for example while another runs.
func (c Client) Check(ctx context.Context, name, stack string, op Operation) error {
	res, err := c.send(ctx, message{actionCheck, Request{Name: name, Stack: stack, Operation: op}})
	if err != nil {
		return err
	}
	switch res.Status {
	case statusAllowed:
		return nil
	case statusRefused:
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

// Cancel stops a run and reports in Ended whether its processes are gone. A
// cancelled run is Unknown either way; a finished run keeps its result.
func (c Client) Cancel(ctx context.Context, runID string) (Outcome, error) {
	return c.outcome(ctx, message{actionCancel, Request{RunID: runID}})
}

func (c Client) outcome(ctx context.Context, m message) (Outcome, error) {
	res, err := c.send(ctx, m)
	if errors.Is(err, ErrNotSent) {
		return Outcome{}, err
	}
	lost := Outcome{Status: Unknown, Detail: "the answer from the host helper was lost"}
	if err != nil {
		return lost, nil
	}
	out := Outcome{res.Status, res.ExitCode, res.Detail, res.Running, res.Ended}
	switch {
	case res.Status == statusRefused:
		return Outcome{}, fmt.Errorf("%w: %s", ErrRefused, res.Detail)
	case res.RunID != m.RunID:
		return lost, nil
	case res.Status == statusNotFound:
		return Outcome{}, ErrNotFound
	case res.Status == Unknown, res.Status == Success && res.ExitCode == 0, res.Status == Failed && res.ExitCode > 0:
		return out, nil
	}
	return lost, nil
}

// send delivers one message and reads one answer. An error other than
// ErrNotSent leaves it unknown whether the helper acted.
func (c Client) send(ctx context.Context, m message) (response, error) {
	if err := m.validate(); err != nil {
		return response{}, fmt.Errorf("%w: %v", ErrNotSent, err)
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
