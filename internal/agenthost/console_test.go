package agenthost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
)

const consoleID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// fakeConsole is a shell: what Brine sends is kept, and output is whatever the
// test writes to it.
type fakeConsole struct {
	out    *io.PipeReader
	feed   *io.PipeWriter
	mu     sync.Mutex
	input  bytes.Buffer
	sizes  []string
	closed chan struct{}
	once   sync.Once
}

func (c *fakeConsole) ResizeConsole(_ context.Context, columns, rows uint) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sizes = append(c.sizes, fmt.Sprintf("%dx%d", columns, rows))
	return nil
}
func (c *fakeConsole) resized() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.sizes...)
}

func newFakeConsole() *fakeConsole {
	r, w := io.Pipe()
	return &fakeConsole{out: r, feed: w, closed: make(chan struct{})}
}

func (c *fakeConsole) Read(p []byte) (int, error) { return c.out.Read(p) }
func (c *fakeConsole) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.input.Write(p)
}
func (c *fakeConsole) Close() error {
	c.once.Do(func() { close(c.closed); _ = c.out.Close(); _ = c.feed.Close() })
	return nil
}
func (c *fakeConsole) sent() string { c.mu.Lock(); defer c.mu.Unlock(); return c.input.String() }

// consoleEngine adds a console to the service's engine.
type consoleEngine struct {
	Engine
	mu      sync.Mutex
	opened  []string
	console io.ReadWriteCloser
	err     error
}

func (e *consoleEngine) OpenContainerConsole(_ context.Context, id string) (io.ReadWriteCloser, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.opened = append(e.opened, id)
	if refusal := engine.ConsoleRefusal(""); errors.As(e.err, &refusal) {
		return nil, refusal
	}
	if e.err != nil {
		return nil, errors.New(planted)
	}
	return e.console, nil
}

func (e *consoleEngine) calls() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.opened...)
}

func withConsole(eng *consoleEngine, logs *[]string) func(*Service) {
	var mu sync.Mutex
	return func(s *Service) {
		eng.Engine = s.Engine
		s.Engine = eng
		s.AllowConsole = true
		s.Logf = func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			*logs = append(*logs, strings.TrimSpace(formatLog(format, args...)))
		}
	}
}

func formatLog(format string, args ...any) string { return fmt.Sprintf(format, args...) }

func openConsole(t *testing.T, c agentapi.HostServiceClient, ctx context.Context, id string) agentapi.HostService_ConsoleClient {
	t.Helper()
	stream, err := c.Console(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// An agent that refuses before reading, such as one without consoles, may
	// end the stream before this request is sent. gRPC then answers the send
	// with io.EOF and keeps the agent's reason for Recv, which callers read.
	if err := stream.Send(&agentapi.ConsoleRequest{Message: &agentapi.ConsoleRequest_Open{Open: &agentapi.ConsoleOpen{ContainerId: id}}}); err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	return stream
}

func input(stream agentapi.HostService_ConsoleClient, b []byte) error {
	return stream.Send(&agentapi.ConsoleRequest{Message: &agentapi.ConsoleRequest_Input{Input: b}})
}

func ready(t *testing.T, stream agentapi.HostService_ConsoleClient) {
	t.Helper()
	m, err := stream.Recv()
	if err != nil || m.GetReady() == nil {
		t.Fatalf("not ready: %v %v", m, err)
	}
}

func endOf(stream agentapi.HostService_ConsoleClient) error {
	for {
		if _, err := stream.Recv(); err != nil {
			return err
		}
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 200 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out: " + what)
}

func TestConsoleIsOfferedOnlyWhereAllowed(t *testing.T) {
	has := func(c agentapi.HostServiceClient) bool {
		d, err := c.Describe(t.Context(), &agentapi.DescribeRequest{})
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range d.Features {
			if f == agentapi.Feature_FEATURE_CONSOLE {
				return true
			}
		}
		return false
	}
	var logs []string
	c, _, _ := connect(t, withConsole(&consoleEngine{console: newFakeConsole()}, &logs))
	if !has(c) {
		t.Error("an allowed Docker agent with deploy access does not offer a console")
	}
	c, _, _ = connect(t, withConsole(&consoleEngine{console: newFakeConsole()}, &logs), func(s *Service) { s.AllowConsole = false })
	if has(c) {
		t.Error("a console is offered without the operator's permission")
	}
	c, _, _ = connect(t, withConsole(&consoleEngine{console: newFakeConsole()}, &logs), func(s *Service) { s.Kind = agentapi.EngineKind_ENGINE_KIND_PODMAN })
	if !has(c) {
		t.Error("an allowed Podman agent does not offer a console")
	}
	c, _, _ = connect(t, withConsole(&consoleEngine{console: newFakeConsole()}, &logs), func(s *Service) {
		s.Access = func() agentapi.Access { return agentapi.Access_ACCESS_READ_ONLY }
	})
	if has(c) {
		t.Error("a console is offered to a read-only agent")
	}
}

func size(stream agentapi.HostService_ConsoleClient, columns, rows uint32) error {
	return stream.Send(&agentapi.ConsoleRequest{Message: &agentapi.ConsoleRequest_Size{Size: &agentapi.ConsoleSize{Columns: columns, Rows: rows}}})
}

// fixedConsole is a shell that cannot be resized.
type fixedConsole struct{ io.ReadWriteCloser }

func TestConsoleResizes(t *testing.T) {
	var logs []string
	shell := newFakeConsole()
	c, _, _ := connect(t, withConsole(&consoleEngine{console: shell}, &logs))
	d, err := c.Describe(t.Context(), &agentapi.DescribeRequest{})
	if err != nil || !slices.Contains(d.Features, agentapi.Feature_FEATURE_CONSOLE_RESIZE) {
		t.Fatalf("an agent that offers a console does not offer resizing it: %v %v", d.GetFeatures(), err)
	}
	stream := openConsole(t, c, t.Context(), consoleID)
	ready(t, stream)
	if err := size(stream, 120, 40); err != nil {
		t.Fatal(err)
	}
	if err := input(stream, []byte("ls\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the size and the input reach the shell", func() bool {
		return slices.Equal(shell.resized(), []string{"120x40"}) && shell.sent() == "ls\n"
	})

	for name, bad := range map[string][2]uint32{"no columns": {0, 40}, "no rows": {120, 0}, "too wide": {agentapi.ConsoleMaxColumns + 1, 40}, "too tall": {120, agentapi.ConsoleMaxRows + 1}} {
		shell := newFakeConsole()
		c, _, _ := connect(t, withConsole(&consoleEngine{console: shell}, &logs))
		stream := openConsole(t, c, t.Context(), consoleID)
		ready(t, stream)
		_ = size(stream, bad[0], bad[1])
		wantReason(t, endOf(stream), agentapi.ReasonInvalidArgument)
		if got := shell.resized(); len(got) != 0 {
			t.Fatalf("%s: the shell was resized to %v", name, got)
		}
	}

	// A console the engine cannot resize ends rather than ignoring the request.
	c, _, _ = connect(t, withConsole(&consoleEngine{console: fixedConsole{newFakeConsole()}}, &logs))
	stream = openConsole(t, c, t.Context(), consoleID)
	ready(t, stream)
	_ = size(stream, 120, 40)
	wantReason(t, endOf(stream), agentapi.ReasonInvalidArgument)
}

func TestConsoleRefusals(t *testing.T) {
	var logs []string
	eng := &consoleEngine{console: newFakeConsole()}
	off, _, _ := connect(t, withConsole(eng, &logs), func(s *Service) { s.AllowConsole = false })
	wantReason(t, endOf(openConsole(t, off, t.Context(), consoleID)), agentapi.ReasonUnsupported)
	// The real engine, against a daemon that has no such container.
	c, _, _ := connect(t, func(s *Service) { s.AllowConsole = true })
	wantReason(t, endOf(openConsole(t, c, t.Context(), consoleID)), agentapi.ReasonInvalidArgument)

	c, _, _ = connect(t, withConsole(eng, &logs))
	for name, id := range map[string]string{"short": consoleID[:12], "name": "web", "upper case": strings.ToUpper(consoleID), "empty": ""} {
		wantReason(t, endOf(openConsole(t, c, t.Context(), id)), agentapi.ReasonInvalidArgument)
		if len(eng.calls()) != 0 {
			t.Fatalf("%s: the engine was asked: %v", name, eng.calls())
		}
	}
	// The first request must open, not send input.
	stream, err := c.Console(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_ = input(stream, []byte("ls\n"))
	wantReason(t, endOf(stream), agentapi.ReasonInvalidArgument)
	// An ineligible container, or an engine that fails, says the same fixed thing.
	eng.err = errors.New("detail")
	err = endOf(openConsole(t, c, t.Context(), consoleID))
	wantReason(t, err, agentapi.ReasonInvalidArgument)
	if strings.Contains(err.Error(), planted) || strings.Contains(err.Error(), "detail") {
		t.Errorf("the refusal carries engine text: %v", err)
	}
	// A fixed refusal says why.
	eng.err = engine.ErrConsoleNoShell
	err = endOf(openConsole(t, c, t.Context(), consoleID))
	if !strings.Contains(err.Error(), string(engine.ErrConsoleNoShell)) {
		t.Errorf("the refusal does not say why: %v", err)
	}
	// Nothing opens within the wait.
	saved := consoleOpenWait
	consoleOpenWait = 50 * time.Millisecond
	t.Cleanup(func() { consoleOpenWait = saved })
	silent, err := c.Console(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	wantReason(t, endOf(silent), agentapi.ReasonInvalidArgument)
}

func TestConsoleRelaysInputAndOutputInSmallFrames(t *testing.T) {
	var logs []string
	shell := newFakeConsole()
	eng := &consoleEngine{console: shell}
	c, _, _ := connect(t, withConsole(eng, &logs))
	stream := openConsole(t, c, t.Context(), consoleID)
	ready(t, stream)
	if err := input(stream, []byte("echo SECRET-TYPED-TEXT\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "input reaches the shell", func() bool { return shell.sent() == "echo SECRET-TYPED-TEXT\n" })
	big := bytes.Repeat([]byte("x"), 10000)
	go func() { _, _ = shell.feed.Write(big); _ = shell.feed.Close() }()
	var got int
	for {
		m, err := stream.Recv()
		if err != nil {
			if err != io.EOF {
				t.Fatal(err)
			}
			break
		}
		if n := len(m.GetOutput()); n > agentapi.ConsoleFrameBytes {
			t.Fatalf("a frame of %d bytes", n)
		} else {
			got += n
		}
	}
	if got != len(big) {
		t.Fatalf("output %d of %d bytes", got, len(big))
	}
	select {
	case <-shell.closed:
	case <-time.After(2 * time.Second):
		t.Fatal("the attachment was not closed when the shell ended")
	}
	for _, l := range logs {
		if strings.Contains(l, "SECRET-TYPED-TEXT") || strings.Contains(l, "xxxx") {
			t.Fatalf("a log line carries the session: %q", l)
		}
	}
	if len(logs) != 2 || !strings.Contains(logs[0], consoleID) {
		t.Fatalf("logs %q", logs)
	}
}

func TestConsoleLimits(t *testing.T) {
	var logs []string
	t.Run("an oversized frame ends it", func(t *testing.T) {
		shell := newFakeConsole()
		c, _, _ := connect(t, withConsole(&consoleEngine{console: shell}, &logs))
		stream := openConsole(t, c, t.Context(), consoleID)
		ready(t, stream)
		_ = input(stream, make([]byte, agentapi.ConsoleFrameBytes+1))
		wantReason(t, endOf(stream), agentapi.ReasonInvalidArgument)
		<-shell.closed
	})
	t.Run("an empty frame and a second open end it", func(t *testing.T) {
		for _, bad := range []*agentapi.ConsoleRequest{
			{Message: &agentapi.ConsoleRequest_Input{Input: nil}},
			{Message: &agentapi.ConsoleRequest_Open{Open: &agentapi.ConsoleOpen{ContainerId: consoleID}}},
		} {
			shell := newFakeConsole()
			c, _, _ := connect(t, withConsole(&consoleEngine{console: shell}, &logs))
			stream := openConsole(t, c, t.Context(), consoleID)
			ready(t, stream)
			_ = stream.Send(bad)
			wantReason(t, endOf(stream), agentapi.ReasonInvalidArgument)
			<-shell.closed
		}
	})
	t.Run("total input is capped", func(t *testing.T) {
		saved, limit := consoleMaxInput, 16*agentapi.ConsoleFrameBytes
		consoleMaxInput = limit
		t.Cleanup(func() { consoleMaxInput = saved })
		shell := newFakeConsole()
		c, _, _ := connect(t, withConsole(&consoleEngine{console: shell}, &logs))
		stream := openConsole(t, c, t.Context(), consoleID)
		ready(t, stream)
		frame := make([]byte, agentapi.ConsoleFrameBytes)
		for range limit/agentapi.ConsoleFrameBytes + 1 {
			if input(stream, frame) != nil {
				break
			}
		}
		wantReason(t, endOf(stream), agentapi.ReasonInvalidArgument)
		<-shell.closed
		if n := len(shell.sent()); n > limit {
			t.Fatalf("%d bytes reached the shell", n)
		}
	})
	t.Run("total output is capped", func(t *testing.T) {
		saved, limit := consoleMaxOutput, 1<<20
		consoleMaxOutput = limit
		t.Cleanup(func() { consoleMaxOutput = saved })
		shell := newFakeConsole()
		c, _, _ := connect(t, withConsole(&consoleEngine{console: shell}, &logs))
		stream := openConsole(t, c, t.Context(), consoleID)
		ready(t, stream)
		go func() {
			chunk := make([]byte, 64<<10)
			for {
				if _, err := shell.feed.Write(chunk); err != nil {
					return
				}
			}
		}()
		var got int
		for {
			m, err := stream.Recv()
			if err != nil {
				break
			}
			got += len(m.GetOutput())
		}
		if got != limit {
			t.Fatalf("output %d, want %d", got, limit)
		}
		<-shell.closed
	})
	t.Run("the time is bounded", func(t *testing.T) {
		saved := consoleTTL
		consoleTTL = 150 * time.Millisecond
		t.Cleanup(func() { consoleTTL = saved })
		shell := newFakeConsole()
		c, _, _ := connect(t, withConsole(&consoleEngine{console: shell}, &logs))
		stream := openConsole(t, c, t.Context(), consoleID)
		ready(t, stream)
		if err := endOf(stream); err != io.EOF {
			t.Fatalf("an idle console ended with %v", err)
		}
		<-shell.closed
	})
}

func TestOnlyOneConsoleAtATimeAndCancelClosesIt(t *testing.T) {
	var logs []string
	shell := newFakeConsole()
	c, _, _ := connect(t, withConsole(&consoleEngine{console: shell}, &logs))
	ctx, cancel := context.WithCancel(t.Context())
	first := openConsole(t, c, ctx, consoleID)
	ready(t, first)
	wantReason(t, endOf(openConsole(t, c, t.Context(), consoleID)), agentapi.ReasonBusy)
	cancel() // Brine's session ends
	select {
	case <-shell.closed:
	case <-time.After(2 * time.Second):
		t.Fatal("the attachment stayed open after Brine's call ended")
	}
	// The place is free again: the next call is not told the host is busy.
	waitFor(t, "the place is free", func() bool {
		stream, err := c.Console(t.Context())
		if err != nil {
			return false
		}
		_ = stream.Send(&agentapi.ConsoleRequest{Message: &agentapi.ConsoleRequest_Open{Open: &agentapi.ConsoleOpen{ContainerId: consoleID}}})
		_, err = stream.Recv()
		return err == nil || !strings.Contains(err.Error(), "already open")
	})
}
