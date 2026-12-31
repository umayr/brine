package engine

import (
	"context"
	"io"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
)

// ContainerConsoleOpener is an optional interactive shell in a running
// container. Admission reduces exposure; it is not an attestation that a
// container is a sandbox. Cancellation closes the attachment, but does not
// guarantee process termination.
type ContainerConsoleOpener interface {
	OpenContainerConsole(context.Context, string) (io.ReadWriteCloser, error)
}

// ConsoleResizer is optional on the stream OpenContainerConsole returns: it
// sets the size of the shell's terminal, in character cells.
type ConsoleResizer interface {
	ResizeConsole(ctx context.Context, columns, rows uint) error
}

// ConsoleRefusal is why there is no console. The texts are fixed and short, so
// that they can be shown, and passed between a host and Brine, as they are.
type ConsoleRefusal string

func (r ConsoleRefusal) Error() string { return string(r) }

const (
	ErrConsoleUnavailable   ConsoleRefusal = "The console is unavailable: the container or its shell could not be reached."
	ErrConsoleNotRunning    ConsoleRefusal = "No console: the container is not running."
	ErrConsolePrivileged    ConsoleRefusal = "No console: the container is privileged."
	ErrConsoleHostNamespace ConsoleRefusal = "No console: the container shares a host namespace (network, PID, IPC, UTS or user)."
	ErrConsoleEngineSocket  ConsoleRefusal = "No console: the container mounts the engine socket."
	ErrConsoleNoShell       ConsoleRefusal = "No console: the image has neither /bin/bash nor /bin/sh."
	ErrConsoleBusy          ConsoleRefusal = "A console is already open. Only one can be open at a time, for all hosts."
)

// ConsoleRefusalOf is the refusal with this text. Any other text, such as an
// engine's own error, reads as ErrConsoleUnavailable.
func ConsoleRefusalOf(text string) ConsoleRefusal {
	for _, r := range []ConsoleRefusal{ErrConsoleNotRunning, ErrConsolePrivileged, ErrConsoleHostNamespace, ErrConsoleEngineSocket, ErrConsoleNoShell, ErrConsoleBusy} {
		if text == string(r) {
			return r
		}
	}
	return ErrConsoleUnavailable
}

func consoleSocket(host string) bool {
	u, err := url.Parse(host)
	return err == nil && u.Scheme == "unix" && u.Host == "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && u.RawPath == "" && strings.HasPrefix(u.Path, "/") && u.Path != "/" && path.Clean(u.Path) == u.Path && host == "unix://"+u.Path
}

// IsConsoleContainerID accepts only Docker's full, immutable container ID form.
func IsConsoleContainerID(id string) bool {
	if len(id) != 64 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// consoleAdmitted is nil when the inspected container may have a console.
// socket is the engine's socket as this process reaches it.
func consoleAdmitted(id string, c container.InspectResponse, socket string) error {
	if !IsConsoleContainerID(id) || c.ContainerJSONBase == nil || c.ID != id || c.State == nil || c.HostConfig == nil || c.Mounts == nil {
		return ErrConsoleUnavailable
	}
	if !c.State.Running || c.State.Paused || c.State.Restarting {
		return ErrConsoleNotRunning
	}
	h := c.HostConfig
	if h.Privileged {
		return ErrConsolePrivileged
	}
	if slices.Contains([]string{string(h.NetworkMode), string(h.PidMode), string(h.IpcMode), string(h.UTSMode), string(h.UsernsMode)}, "host") {
		return ErrConsoleHostNamespace
	}
	for _, m := range c.Mounts {
		if mountsEngineSocket(m, socket) {
			return ErrConsoleEngineSocket
		}
	}
	return nil
}

var userRuntimeDir = regexp.MustCompile(`^(/var)?/run/user(/[0-9]+(/podman)?)?$`)

// mountsEngineSocket is whether a mount gives the container an engine's
// socket: the socket itself, or a folder that holds one.
func mountsEngineSocket(m container.MountPoint, socket string) bool {
	source, target := path.Clean(m.Source), path.Clean(m.Destination)
	for _, p := range []string{source, target} {
		if base := path.Base(p); base == "docker.sock" || base == "podman.sock" || p == socket {
			return true
		}
	}
	if source == "/" || userRuntimeDir.MatchString(source) {
		return true
	}
	for _, s := range []string{socket, "/var/run/docker.sock", "/run/docker.sock", "/var/run/podman/podman.sock", "/run/podman/podman.sock"} {
		if strings.HasPrefix(s, source+"/") {
			return true
		}
	}
	return false
}

// ConsoleCandidate controls visibility only; the engine checks a fresh inspect
// before it starts or attaches a shell.
func ConsoleCandidate(c *ContainerInfo) bool {
	return c != nil && c.State == "running" && IsConsoleContainerID(c.ID)
}

// consoleShell is the shell to run: bash where the image has it, else sh.
func (d *DockerEngine) consoleShell(ctx context.Context, id string) (string, error) {
	for _, shell := range []string{"/bin/bash", "/bin/sh"} {
		_, err := d.cli.ContainerStatPath(ctx, id, shell)
		if err == nil {
			return shell, nil
		}
		if !cerrdefs.IsNotFound(err) {
			return "", ErrConsoleUnavailable
		}
	}
	return "", ErrConsoleNoShell
}

func (d *DockerEngine) OpenContainerConsole(ctx context.Context, id string) (io.ReadWriteCloser, error) {
	if d == nil || d.cli == nil || !consoleSocket(d.cli.DaemonHost()) || !IsConsoleContainerID(id) {
		return nil, ErrConsoleUnavailable
	}
	// The engine has no atomic inspect-and-exec operation; configuration may race.
	admit := func() error {
		c, err := d.cli.ContainerInspect(ctx, id)
		if err != nil {
			return ErrConsoleUnavailable
		}
		return consoleAdmitted(id, c, strings.TrimPrefix(d.cli.DaemonHost(), "unix://"))
	}
	if err := admit(); err != nil {
		return nil, err
	}
	shell, err := d.consoleShell(ctx, id)
	if err != nil {
		return nil, err
	}
	exec, err := d.cli.ContainerExecCreate(ctx, id, container.ExecOptions{AttachStdin: true, AttachStdout: true, AttachStderr: true, Tty: true, Cmd: []string{shell, "-i"}})
	if err != nil || !IsConsoleContainerID(exec.ID) {
		return nil, ErrConsoleUnavailable
	}
	if err := admit(); err != nil {
		return nil, err
	}
	attachment, err := d.cli.ContainerExecAttach(ctx, exec.ID, container.ExecAttachOptions{Tty: true, ConsoleSize: &[2]uint{24, 80}})
	if err != nil {
		return nil, ErrConsoleUnavailable
	}
	s := newConsoleStream(ctx, attachment)
	s.resize = func(ctx context.Context, columns, rows uint) error {
		return d.cli.ContainerExecResize(ctx, exec.ID, container.ResizeOptions{Width: columns, Height: rows})
	}
	return s, nil
}

func newConsoleStream(ctx context.Context, attachment types.HijackedResponse) *consoleStream {
	s := &consoleStream{response: attachment, done: make(chan struct{})}
	go func() {
		select {
		case <-ctx.Done():
			s.Close()
		case <-s.done:
		}
	}()
	return s
}

type consoleStream struct {
	response types.HijackedResponse
	done     chan struct{}
	once     sync.Once
	resize   func(ctx context.Context, columns, rows uint) error
}

func (s *consoleStream) ResizeConsole(ctx context.Context, columns, rows uint) error {
	select {
	case <-s.done:
		return ErrConsoleUnavailable
	default:
	}
	if s.resize == nil || columns == 0 || rows == 0 {
		return ErrConsoleUnavailable
	}
	return s.resize(ctx, columns, rows)
}

func (s *consoleStream) Read(p []byte) (int, error)  { return s.response.Reader.Read(p) }
func (s *consoleStream) Write(p []byte) (int, error) { return s.response.Conn.Write(p) }
func (s *consoleStream) Close() error {
	s.once.Do(func() { close(s.done); s.response.Close() })
	return nil
}

func (g *LifecycleGuard) OpenContainerConsole(ctx context.Context, id string) (io.ReadWriteCloser, error) {
	if g == nil || g.Engine == nil || !IsConsoleContainerID(id) || ctx.Err() != nil {
		return nil, ErrConsoleUnavailable
	}
	// Do not unwrap read-only or other wrappers to discover capabilities.
	opener, ok := g.Engine.(ContainerConsoleOpener)
	if !ok {
		return nil, ErrConsoleUnavailable
	}
	stream, err := opener.OpenContainerConsole(ctx, id)
	if err != nil {
		return nil, ConsoleRefusalOf(err.Error())
	}
	if stream == nil {
		return nil, ErrConsoleUnavailable
	}
	return stream, nil
}
