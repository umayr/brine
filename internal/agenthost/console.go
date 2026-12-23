package agenthost

import (
	"cmp"
	"context"
	"errors"
	"time"

	"google.golang.org/grpc"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
)

// consoleLimits are a Service's console limits. A zero one is the normal
// default; a test sets smaller ones before the Service serves anything.
type consoleLimits struct {
	ttl, openWait       time.Duration
	maxInput, maxOutput int
}

var errConsoleRefused = agentapi.NewError(agentapi.ReasonInvalidArgument, string(engine.ErrConsoleUnavailable))

// consoleOffered is whether this agent offers consoles at all: the operator
// allowed them on this host and the engine can open one. Access is checked by
// the link, before a call gets here.
func (s *Service) consoleOffered() (engine.ContainerConsoleOpener, bool) {
	if !s.AllowConsole || s.Engine == nil {
		return nil, false
	}
	opener, ok := s.Engine.(engine.ContainerConsoleOpener)
	return opener, ok
}

// Console relays one interactive shell. The engine package decides whether a
// container may have one, from a fresh inspect, exactly as for Brine's own
// machine. Nothing of the session is kept or logged beyond the container ID.
func (s *Service) Console(stream grpc.BidiStreamingServer[agentapi.ConsoleRequest, agentapi.ConsoleResponse]) error {
	opener, ok := s.consoleOffered()
	if !ok {
		return agentapi.NewError(agentapi.ReasonUnsupported, "this agent does not offer a console")
	}
	release, ok := s.consoles.take(1)
	if !ok {
		return agentapi.NewError(agentapi.ReasonBusy, string(engine.ErrConsoleBusy))
	}
	defer release()

	first, err := recvWithin(stream, cmp.Or(s.limits.openWait, agentapi.ConsoleOpenWait))
	if err != nil {
		return agentapi.NewError(agentapi.ReasonInvalidArgument, "the console was not opened")
	}
	id := first.GetOpen().GetContainerId()
	if first.GetOpen() == nil || !engine.IsConsoleContainerID(id) {
		return errConsoleRefused
	}
	ctx, cancel := context.WithTimeout(stream.Context(), cmp.Or(s.limits.ttl, agentapi.ConsoleTTL))
	defer cancel()
	console, err := opener.OpenContainerConsole(ctx, id)
	if err != nil {
		return agentapi.NewError(agentapi.ReasonInvalidArgument, string(engine.ConsoleRefusalOf(err.Error())))
	}
	if console == nil {
		return errConsoleRefused
	}
	defer console.Close()
	if s.Logf != nil {
		s.Logf("console opened container=%s", id)
		defer s.Logf("console closed container=%s", id)
	}
	if err := stream.Send(&agentapi.ConsoleResponse{Message: &agentapi.ConsoleResponse_Ready{Ready: &agentapi.ConsoleReady{}}}); err != nil {
		return err
	}

	output := make(chan []byte)
	ended := make(chan error, 2)
	// Output is read here, and sent by this call's own goroutine below, one
	// frame at a time: a client that reads slowly holds back the engine.
	go func() {
		remaining := cmp.Or(s.limits.maxOutput, agentapi.ConsoleMaxOutputBytes)
		var buf [agentapi.ConsoleFrameBytes]byte
		for remaining > 0 {
			n, err := console.Read(buf[:min(len(buf), remaining)])
			if n > 0 {
				remaining -= n
				select {
				case output <- append([]byte(nil), buf[:n]...):
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				break
			}
		}
		ended <- nil
	}()
	go func() {
		remaining := cmp.Or(s.limits.maxInput, agentapi.ConsoleMaxInputBytes)
		for {
			request, err := stream.Recv()
			if err != nil {
				ended <- nil
				return
			}
			if size := request.GetSize(); size != nil {
				resizer, ok := console.(engine.ConsoleResizer)
				if !ok || !agentapi.ValidConsoleSize(size.GetColumns(), size.GetRows()) || remaining < agentapi.ConsoleSizeBytes {
					ended <- errConsoleRefused
					return
				}
				remaining -= agentapi.ConsoleSizeBytes
				// A shell that has just ended cannot be resized; its output says so.
				_ = resizer.ResizeConsole(ctx, uint(size.GetColumns()), uint(size.GetRows()))
				continue
			}
			input := request.GetInput()
			if len(input) == 0 || len(input) > agentapi.ConsoleFrameBytes || len(input) > remaining {
				ended <- errConsoleRefused
				return
			}
			remaining -= len(input)
			if n, err := console.Write(input); err != nil || n != len(input) {
				ended <- nil
				return
			}
		}
	}()
	for {
		select {
		case frame := <-output:
			if err := stream.Send(&agentapi.ConsoleResponse{Message: &agentapi.ConsoleResponse_Output{Output: frame}}); err != nil {
				return err
			}
		case err := <-ended:
			// Close ends the attachment. It does not promise that a command
			// already running stops.
			_ = console.Close()
			return err
		case <-ctx.Done():
			_ = console.Close()
			return nil
		}
	}
}

// recvWithin reads the first request, or gives up. The read ends with the call.
func recvWithin(stream grpc.BidiStreamingServer[agentapi.ConsoleRequest, agentapi.ConsoleResponse], wait time.Duration) (*agentapi.ConsoleRequest, error) {
	type result struct {
		request *agentapi.ConsoleRequest
		err     error
	}
	got := make(chan result, 1)
	go func() {
		request, err := stream.Recv()
		got <- result{request, err}
	}()
	select {
	case r := <-got:
		return r.request, r.err
	case <-time.After(wait):
		return nil, errors.New("no request")
	}
}
