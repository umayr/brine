package hostengine

import (
	"context"
	"io"
	"sync"

	"google.golang.org/grpc/status"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
)

var (
	_ engine.ContainerConsoleOpener = (*Engine)(nil)
	_ engine.ConsoleResizer         = (*consoleStream)(nil)
)

var errConsole = engine.ErrConsoleUnavailable

// OpenContainerConsole opens a shell in a container of the host, through the
// agent. The agent decides whether the container may have one and whether it
// offers consoles at all. Only its fixed refusal texts are repeated; anything
// else reads as unavailable. Closing the stream ends the call, which closes the
// attachment on the host; it does not promise that a command already started
// stops.
func (e *Engine) OpenContainerConsole(ctx context.Context, id string) (io.ReadWriteCloser, error) {
	if !engine.IsConsoleContainerID(id) {
		return nil, errConsole
	}
	client, err := e.client()
	if err != nil {
		return nil, errConsole
	}
	ctx, cancel := context.WithCancel(ctx)
	stream, err := client.Console(ctx)
	if err != nil {
		cancel()
		return nil, errConsole
	}
	if err := stream.Send(&agentapi.ConsoleRequest{Message: &agentapi.ConsoleRequest_Open{Open: &agentapi.ConsoleOpen{ContainerId: id}}}); err != nil {
		cancel()
		return nil, errConsole
	}
	// The shell is attached when the agent says so. Anything else is a refusal.
	first, err := stream.Recv()
	if err != nil {
		cancel()
		return nil, engine.ConsoleRefusalOf(status.Convert(err).Message())
	}
	if first.GetReady() == nil {
		cancel()
		return nil, errConsole
	}
	return &consoleStream{stream: stream, cancel: cancel}, nil
}

type consoleStream struct {
	stream interface {
		Send(*agentapi.ConsoleRequest) error
		Recv() (*agentapi.ConsoleResponse, error)
		CloseSend() error
	}
	cancel context.CancelFunc

	rmu     sync.Mutex
	pending []byte
	wmu     sync.Mutex
	once    sync.Once
}

func (s *consoleStream) Read(p []byte) (int, error) {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	for len(s.pending) == 0 {
		message, err := s.stream.Recv()
		if err != nil {
			if err == io.EOF {
				return 0, io.EOF
			}
			return 0, errConsole
		}
		s.pending = message.GetOutput()
	}
	n := copy(p, s.pending)
	s.pending = s.pending[n:]
	return n, nil
}

func (s *consoleStream) Write(p []byte) (int, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	written := 0
	for written < len(p) {
		chunk := p[written:min(len(p), written+agentapi.ConsoleFrameBytes)]
		if err := s.stream.Send(&agentapi.ConsoleRequest{Message: &agentapi.ConsoleRequest_Input{Input: chunk}}); err != nil {
			return written, errConsole
		}
		written += len(chunk)
	}
	return written, nil
}

// ResizeConsole sends the terminal size to the agent. Only an agent that lists
// FEATURE_CONSOLE_RESIZE accepts it; the caller checks before using it.
func (s *consoleStream) ResizeConsole(_ context.Context, columns, rows uint) error {
	if columns > agentapi.ConsoleMaxColumns || rows > agentapi.ConsoleMaxRows || !agentapi.ValidConsoleSize(uint32(columns), uint32(rows)) {
		return errConsole
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if err := s.stream.Send(&agentapi.ConsoleRequest{Message: &agentapi.ConsoleRequest_Size{Size: &agentapi.ConsoleSize{Columns: uint32(columns), Rows: uint32(rows)}}}); err != nil {
		return errConsole
	}
	return nil
}

func (s *consoleStream) Close() error {
	s.once.Do(func() {
		s.cancel()
	})
	return nil
}
