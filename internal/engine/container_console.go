package engine

import (
	"context"
	"errors"
	"io"
	"net/url"
	"path"
	"strings"
	"sync"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
)

// ContainerConsoleOpener is an optional, narrowly admitted interactive console.
// Admission reduces exposure; it is not an attestation that a container is a sandbox.
// Cancellation closes the attachment, but does not guarantee process termination.
type ContainerConsoleOpener interface {
	OpenContainerConsole(context.Context, string) (io.ReadWriteCloser, error)
}

// ConsoleResizer is optional on the stream OpenContainerConsole returns: it
// sets the size of the shell's terminal, in character cells.
type ConsoleResizer interface {
	ResizeConsole(ctx context.Context, columns, rows uint) error
}

var errConsoleUnavailable = errors.New("container console unavailable")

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

func consoleAdmitted(id string, c container.InspectResponse) bool {
	if !IsConsoleContainerID(id) || c.ContainerJSONBase == nil || c.ID != id || c.Config == nil || c.State == nil || c.HostConfig == nil || c.Mounts == nil {
		return false
	}
	if !c.State.Running || c.State.Paused || c.State.Restarting || !consoleLabelsAllow(c.Config.Labels) {
		return false
	}
	h := c.HostConfig
	if h.Privileged || len(h.Binds) != 0 || len(h.Mounts) != 0 || len(c.Mounts) != 0 || len(h.VolumesFrom) != 0 || len(h.CapAdd) != 0 || len(h.Devices) != 0 || len(h.DeviceRequests) != 0 || len(h.DeviceCgroupRules) != 0 || len(h.SecurityOpt) != 0 {
		return false
	}
	if h.UTSMode != "" || (h.CgroupnsMode != "" && h.CgroupnsMode != "private") {
		return false
	}
	if h.PidMode != "" && h.PidMode != "private" {
		return false
	}
	if h.IpcMode != "" && h.IpcMode != "private" {
		return false
	}
	if h.UsernsMode != "" && h.UsernsMode != "private" {
		return false
	}
	switch h.NetworkMode {
	case "", "default", "bridge", "none":
	default:
		return false
	}
	return true
}

// ConsoleCandidate controls visibility only; the engine rechecks all safety
// predicates on fresh inspect data before launching or attaching.
func ConsoleCandidate(c *ContainerInfo) bool {
	return c != nil && c.Stack == "" && c.State == "running" && IsConsoleContainerID(c.ID) && consoleLabelsAllow(c.Labels)
}

func consoleLabelsAllow(labels map[string]string) bool {
	if labels["io.brine.console"] != "allowed" {
		return false
	}
	for k := range labels {
		if strings.HasPrefix(k, "dill.") {
			return false
		}
	}
	return true
}

func (d *DockerEngine) OpenContainerConsole(ctx context.Context, id string) (io.ReadWriteCloser, error) {
	if d == nil || d.cli == nil || !consoleSocket(d.cli.DaemonHost()) || !IsConsoleContainerID(id) {
		return nil, errConsoleUnavailable
	}
	// Docker has no atomic inspect-and-exec operation; configuration may race.
	inspect := func() bool { c, err := d.cli.ContainerInspect(ctx, id); return err == nil && consoleAdmitted(id, c) }
	if !inspect() {
		return nil, errConsoleUnavailable
	}
	exec, err := d.cli.ContainerExecCreate(ctx, id, container.ExecOptions{AttachStdin: true, AttachStdout: true, AttachStderr: true, Tty: true, Cmd: []string{"/bin/sh", "-i"}})
	if err != nil || !IsConsoleContainerID(exec.ID) || !inspect() {
		return nil, errConsoleUnavailable
	}
	attachment, err := d.cli.ContainerExecAttach(ctx, exec.ID, container.ExecAttachOptions{Tty: true, ConsoleSize: &[2]uint{24, 80}})
	if err != nil {
		return nil, errConsoleUnavailable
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
		return errConsoleUnavailable
	default:
	}
	if s.resize == nil || columns == 0 || rows == 0 {
		return errConsoleUnavailable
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
		return nil, errConsoleUnavailable
	}
	// Do not unwrap read-only or other wrappers to discover capabilities.
	opener, ok := g.Engine.(ContainerConsoleOpener)
	if !ok {
		return nil, errConsoleUnavailable
	}
	stream, err := opener.OpenContainerConsole(ctx, id)
	if err != nil || stream == nil {
		return nil, errConsoleUnavailable
	}
	return stream, nil
}
