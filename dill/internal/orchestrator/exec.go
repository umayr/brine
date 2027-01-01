package orchestrator

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/containers/podman/v5/pkg/api/handlers"
	"github.com/containers/podman/v5/pkg/bindings"
	"github.com/containers/podman/v5/pkg/bindings/containers"
	"github.com/containers/podman/v5/pkg/errorhandling"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/pkg/stdcopy"
)

// MaxTailBytes is how much of the end of a command's output a [Tail] keeps.
const MaxTailBytes = 64 << 10

// Tail keeps the end of what is written to it. Its zero value is empty, and it
// is safe for concurrent use.
type Tail struct {
	mu   sync.Mutex
	data []byte
	cut  bool
}

func (t *Tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, p...)
	if over := len(t.data) - MaxTailBytes; over > 0 {
		t.data, t.cut = t.data[:copy(t.data, t.data[over:])], true
	}
	return len(p), nil
}

// End is what is kept, and whether anything before it was dropped.
func (t *Tail) End() ([]byte, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.data), t.cut
}

// ExecResult is how a command that ran in a container ended.
type ExecResult struct {
	ExitCode int
	// Output is the end of stdout and stderr together, and Cut says that there
	// was more before it.
	Output []byte
	Cut    bool
}

// UnendedError is of an [Engine.Exec] whose command was started, or may have
// been, and whose end the engine did not tell: it may still be running. It says
// what its cause says.
type UnendedError struct{ Err error }

func (e *UnendedError) Error() string { return e.Err.Error() }
func (e *UnendedError) Unwrap() error { return e.Err }

// unended is why a call for a command that was started did not tell its end,
// and nil if it did.
func unended(ctx context.Context, err error) error {
	if err = ended(ctx, err); err != nil {
		return &UnendedError{err}
	}
	return nil
}

// execPoll is how often a command whose output has ended is looked at.
const execPoll = 100 * time.Millisecond

// execEnd is the result of a command whose output has ended, once the engine
// says that it no longer runs: one that closed its output may go on.
func execEnd(ctx context.Context, out *Tail, inspect func() (running bool, code int, err error)) (ExecResult, error) {
	for {
		running, code, err := inspect()
		if err != nil {
			return ExecResult{}, err
		}
		if !running {
			result := ExecResult{ExitCode: code}
			result.Output, result.Cut = out.End()
			return result, nil
		}
		select {
		case <-ctx.Done():
			return ExecResult{}, ctx.Err()
		case <-time.After(execPoll):
		}
	}
}

// ended is err, or why ctx is over when that is what ended the call.
func ended(ctx context.Context, err error) error {
	if c := ctx.Err(); c != nil {
		return c
	}
	return err
}

// Exec is [Engine.Exec].
func (d *DockerEngine) Exec(ctx context.Context, id string, command []string, user string) (ExecResult, error) {
	made, err := d.cli.ContainerExecCreate(ctx, id, container.ExecOptions{User: user, Cmd: command, AttachStdout: true, AttachStderr: true})
	if err != nil {
		return ExecResult{}, ended(ctx, err)
	}
	// Attaching starts the command.
	stream, err := d.cli.ContainerExecAttach(ctx, made.ID, container.ExecAttachOptions{})
	if err != nil {
		return ExecResult{}, unended(ctx, err)
	}
	defer stream.Close()
	// Reading does not watch ctx.
	defer context.AfterFunc(ctx, stream.Close)()
	out := &Tail{}
	if _, err := stdcopy.StdCopy(out, out, stream.Reader); err != nil || ctx.Err() != nil {
		return ExecResult{}, unended(ctx, err)
	}
	result, err := execEnd(ctx, out, func() (bool, int, error) {
		now, err := d.cli.ContainerExecInspect(ctx, made.ID)
		return now.Running, now.ExitCode, err
	})
	return result, unended(ctx, err)
}

// Exec is [Engine.Exec].
func (p *PodmanEngine) Exec(ctx context.Context, id string, command []string, user string) (ExecResult, error) {
	// Attaching rewrites the transport of the connection it is made on, and does
	// not watch ctx: so it gets a connection of its own, which is closed with it.
	conn, err := bindings.NewConnection(ctx, p.socket)
	if err != nil {
		return ExecResult{}, ended(ctx, err)
	}
	hangUp, err := closingDials(conn)
	if err != nil {
		return ExecResult{}, err
	}
	defer hangUp()
	defer context.AfterFunc(ctx, hangUp)()
	session, err := containers.ExecCreate(conn, id, &handlers.ExecCreateConfig{ExecOptions: container.ExecOptions{User: user, Cmd: command, AttachStdout: true, AttachStderr: true}})
	if err != nil {
		return ExecResult{}, ended(ctx, err)
	}
	out := &Tail{}
	var w io.Writer = out
	options := new(containers.ExecStartAndAttachOptions).WithOutputStream(w).WithErrorStream(w).WithAttachOutput(true).WithAttachError(true)
	if err := containers.ExecStartAndAttach(conn, session, options); err != nil || ctx.Err() != nil {
		// An error the engine answers the start with started nothing.
		var refused *errorhandling.ErrorModel
		if errors.As(err, &refused) && ctx.Err() == nil {
			return ExecResult{}, err
		}
		return ExecResult{}, unended(ctx, err)
	}
	result, err := execEnd(ctx, out, func() (bool, int, error) {
		now, err := containers.ExecInspect(conn, session, nil)
		if err != nil {
			return false, 0, err
		}
		return now.Running, now.ExitCode, nil
	})
	return result, unended(ctx, err)
}

// closingDials has every connection that the bindings connection makes from now
// on closed by the function it returns.
func closingDials(conn context.Context) (func(), error) {
	client, err := bindings.GetClient(conn)
	if err != nil {
		return nil, err
	}
	transport, ok := client.Client.Transport.(*http.Transport)
	if !ok {
		return nil, errJob
	}
	var (
		mu     sync.Mutex
		open   []net.Conn
		closed bool
	)
	dial := transport.DialContext
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		if closed {
			c.Close()
			return nil, net.ErrClosed
		}
		open = append(open, c)
		return c, nil
	}
	// A connection kept from before would be used without a dial.
	transport.CloseIdleConnections()
	return func() {
		mu.Lock()
		defer mu.Unlock()
		closed = true
		for _, c := range open {
			c.Close()
		}
	}, nil
}
