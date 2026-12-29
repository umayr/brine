package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/containers/podman/v5/pkg/bindings/containers"
	podmanvolumes "github.com/containers/podman/v5/pkg/bindings/volumes"
	"github.com/containers/podman/v5/pkg/domain/entities/reports"
	entitiesTypes "github.com/containers/podman/v5/pkg/domain/entities/types"
	"github.com/containers/podman/v5/pkg/specgen"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/mount"
	volumetypes "github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/pkg/stdcopy"
	specs "github.com/opencontainers/runtime-spec/specs-go"
)

// MoveEngine is what copying a stack's data takes of an engine.
type MoveEngine interface {
	OwnedEngine
	// Rootless reports an engine that runs as an ordinary user.
	Rootless(context.Context) (bool, error)
	// RunHelper runs one helper to its end and removes it. It returns nil only
	// when the helper ended with code 0 and all it wrote was given to stdout.
	// stdin may still be read after an error, until it ends by itself.
	RunHelper(ctx context.Context, spec HelperSpec, stdin io.Reader, stdout io.Writer) error
	// ListHelpers returns the helper containers there are, by name, with the
	// stack each is for.
	ListHelpers(ctx context.Context) (map[string]string, error)
	// RemoveHelper removes a helper, running or not. An absent one is no error.
	RemoveHelper(ctx context.Context, name string) error
	// CreateMoveVolume creates a volume that must not exist.
	CreateMoveVolume(ctx context.Context, name string, labels map[string]string) error
	// ListMoveVolumes names the volumes a move made.
	ListMoveVolumes(ctx context.Context, move string) ([]string, error)
}

// helperCleanup bounds removing a helper after its call has ended.
const helperCleanup = time.Minute

// ErrVolumeTaken is a volume that was to be new.
var ErrVolumeTaken = errors.New("a volume of this name exists")

func (d *DockerEngine) Rootless(ctx context.Context) (bool, error) {
	info, err := d.cli.Info(ctx)
	return slices.ContainsFunc(info.SecurityOptions, func(o string) bool { return strings.Contains(o, "rootless") }), err
}

func (p *PodmanEngine) Rootless(ctx context.Context) (bool, error) { return p.rootless(ctx) }

func (d *DockerEngine) RunHelper(ctx context.Context, s HelperSpec, stdin io.Reader, stdout io.Writer) (err error) {
	if err := d.RemoveHelper(ctx, s.Name); err != nil {
		return err
	}
	var mounts []mount.Mount
	for _, m := range s.Mounts {
		if m.Folder != "" {
			mounts = append(mounts, mount.Mount{Type: mount.TypeBind, Source: m.Folder, Target: m.Target, ReadOnly: m.ReadOnly})
			continue
		}
		// Without NoCopy a new volume would be filled from the image.
		mounts = append(mounts, mount.Mount{Type: mount.TypeVolume, Source: m.Volume, Target: m.Target, ReadOnly: m.ReadOnly,
			VolumeOptions: &mount.VolumeOptions{NoCopy: true}})
	}
	limits := container.Resources{Memory: s.Memory}
	if s.Processes > 0 {
		limits.PidsLimit = &s.Processes
	}
	defer cleanHelper(ctx, d, s.Name, &err)
	// Docker goes on making a container after its call has ended, and makes again
	// a volume it names that was deleted meanwhile. So the call is waited for.
	making, cancel := context.WithTimeout(context.WithoutCancel(ctx), helperCleanup)
	defer cancel()
	made, err := d.cli.ContainerCreate(making,
		&container.Config{Image: s.Image, Entrypoint: s.Command[:1], Cmd: s.Command[1:], User: "0:0", Env: []string{"LC_ALL=C"}, Labels: map[string]string{MoveHelperLabel: s.Stack},
			OpenStdin: stdin != nil, StdinOnce: stdin != nil, AttachStdin: stdin != nil, AttachStdout: true, AttachStderr: true,
			Healthcheck: &container.HealthConfig{Test: []string{"NONE"}}},
		&container.HostConfig{NetworkMode: "none", ReadonlyRootfs: true, CapDrop: []string{"ALL"}, CapAdd: s.CapAdd,
			SecurityOpt: []string{NoNewPrivilegesOption}, Mounts: mounts, Resources: limits,
			// The data goes through its output, which must not land in a log.
			LogConfig: container.LogConfig{Type: "none"}},
		nil, nil, s.Name)
	if err != nil {
		return err
	}
	attached, err := d.cli.ContainerAttach(ctx, made.ID, container.AttachOptions{Stream: true, Stdin: stdin != nil, Stdout: true, Stderr: true})
	if err != nil {
		return err
	}
	defer attached.Close()
	defer context.AfterFunc(ctx, attached.Close)()
	if err := d.cli.ContainerStart(ctx, made.ID, container.StartOptions{}); err != nil {
		return err
	}
	fed := make(chan error, 1)
	if stdin == nil {
		fed <- nil
	} else {
		go func() {
			err := feed(attached.Conn, stdin)
			if err == nil {
				err = attached.CloseWrite()
			}
			fed <- err
			if err != nil {
				attached.Close()
			}
		}()
	}
	var said tail
	_, copied := stdcopy.StdCopy(stdout, &said, attached.Reader)
	return endHelper(ctx, &said, copied, fed, func() (int64, error) {
		ended, errs := d.cli.ContainerWait(ctx, made.ID, container.WaitConditionNotRunning)
		select {
		case r := <-ended:
			if r.Error != nil {
				return 0, errors.New(r.Error.Message)
			}
			return r.StatusCode, nil
		case err := <-errs:
			return 0, err
		}
	})
}

func (p *PodmanEngine) RunHelper(ctx context.Context, s HelperSpec, stdin io.Reader, stdout io.Writer) (err error) {
	if err := p.RemoveHelper(ctx, s.Name); err != nil {
		return err
	}
	spec := specgen.NewSpecGenerator(s.Image, false)
	yes, input := true, stdin != nil
	spec.Name, spec.Labels, spec.User = s.Name, map[string]string{MoveHelperLabel: s.Stack}, "0:0"
	spec.Entrypoint, spec.Command = s.Command[:1], s.Command[1:]
	spec.Env = map[string]string{"LC_ALL": "C"}
	spec.Stdin = &input
	spec.NetNS = specgen.Namespace{NSMode: specgen.NoNetwork}
	// containers.conf may default to a remapped namespace, where owners differ.
	spec.UserNS = specgen.Namespace{NSMode: specgen.Host}
	spec.ReadOnlyFilesystem, spec.NoNewPrivileges = &yes, &yes
	spec.CapDrop, spec.CapAdd = []string{"ALL"}, s.CapAdd
	spec.LogConfiguration = &specgen.LogConfig{Driver: "none"}
	if s.Memory > 0 && s.Processes > 0 {
		spec.ResourceLimits = &specs.LinuxResources{Memory: &specs.LinuxMemory{Limit: &s.Memory}, Pids: &specs.LinuxPids{Limit: s.Processes}}
	}
	for _, m := range s.Mounts {
		var options []string
		if m.ReadOnly {
			options = append(options, "ro")
		}
		if m.Folder != "" {
			spec.Mounts = append(spec.Mounts, specs.Mount{Type: "bind", Source: m.Folder, Destination: m.Target, Options: append(options, "rbind")})
			continue
		}
		spec.Volumes = append(spec.Volumes, &specgen.NamedVolume{Name: m.Volume, Dest: m.Target, Options: append(options, "nocopy")})
	}
	defer cleanHelper(ctx, p, s.Name, &err)
	op := p.operationContext(ctx)
	if _, err := containers.CreateWithSpec(op, spec, nil); err != nil {
		return err
	}
	// Podman's attach does not heed the end of its context once it streams, but
	// it ends with the container.
	defer context.AfterFunc(ctx, func() {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), helperCleanup)
		defer cancel()
		_ = p.RemoveHelper(c, s.Name)
	})()
	var said tail
	ready, attached := make(chan bool, 1), make(chan error, 1)
	fed := make(chan error, 1)
	var in io.Reader
	if stdin == nil {
		fed <- nil
	} else {
		r, w := io.Pipe()
		defer r.Close()
		in = r
		go func() {
			err := feed(w, stdin)
			fed <- err
			if err != nil {
				// The archive ends too early, so tar cannot succeed.
				c, cancel := context.WithTimeout(context.WithoutCancel(ctx), helperCleanup)
				defer cancel()
				_ = p.RemoveHelper(c, s.Name)
			}
			w.CloseWithError(err)
		}()
	}
	go func() {
		// Data can hold any byte, so no key detaches. The bindings panic on a
		// writer that is not a pointer.
		attached <- containers.Attach(op, s.Name, in, &struct{ io.Writer }{stdout}, &said, ready, new(containers.AttachOptions).WithDetachKeys(""))
	}()
	select {
	case <-ready:
	case err := <-attached:
		return errors.Join(errors.New("attach to the helper container"), err)
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	if err := containers.Start(op, s.Name, nil); err != nil {
		return err
	}
	return endHelper(ctx, &said, <-attached, fed, func() (int64, error) {
		code, err := containers.Wait(op, s.Name, nil)
		return int64(code), err
	})
}

// inputError is a failure to read what the helper is given, as opposed to one
// to give it: a helper that has ended takes no more.
type inputError struct{ error }

func (e inputError) Unwrap() error { return e.error }

type inputReader struct{ io.Reader }

func (r inputReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err != nil && err != io.EOF {
		err = inputError{err}
	}
	return n, err
}

func feed(w io.Writer, stdin io.Reader) error {
	_, err := io.CopyBuffer(struct{ io.Writer }{w}, inputReader{stdin}, make([]byte, 256<<10))
	return err
}

// endHelper says how a helper ended, once its output has.
func endHelper(ctx context.Context, said *tail, copied error, fed <-chan error, wait func() (int64, error)) error {
	var input inputError
	// What went wrong first is the reason: the helper's end may be its result.
	failed := func(err error) error {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		select {
		case fed := <-fed:
			if errors.As(fed, &input) {
				return input.error
			}
		default:
		}
		return err
	}
	if copied != nil {
		return failed(copied)
	}
	code, err := wait()
	if err != nil {
		return failed(err)
	}
	if code != 0 {
		return failed(&HelperError{ExitCode: code, Text: strings.TrimSpace(string(said.data))})
	}
	select {
	case err := <-fed:
		if errors.As(err, &input) {
			return input.error
		}
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// cleanHelper removes a helper whatever became of its call. One that may be
// left is an error: it could go on writing.
func cleanHelper(ctx context.Context, e MoveEngine, name string, err *error) {
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), helperCleanup)
	defer cancel()
	if removed := e.RemoveHelper(c, name); removed != nil {
		*err = errors.Join(*err, fmt.Errorf("helper container %s could not be removed: %w", name, removed))
	}
}

// Docker refuses to remove what it is removing already, for a call that has
// ended. That removal is waited for: until then the helper holds its volume.
func (d *DockerEngine) RemoveHelper(ctx context.Context, name string) error {
	err := d.removeProbe(ctx, name)
	if !cerrdefs.IsConflict(err) {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, helperCleanup)
	defer cancel()
	gone, errs := d.cli.ContainerWait(ctx, name, container.WaitConditionRemoved)
	select {
	case <-gone:
		return nil
	case waited := <-errs:
		if cerrdefs.IsNotFound(waited) {
			return nil
		}
		return errors.Join(err, waited)
	}
}

func (p *PodmanEngine) RemoveHelper(ctx context.Context, name string) error {
	yes, now := true, uint(0)
	result, err := containers.Remove(p.operationContext(ctx), name, &containers.RemoveOptions{Force: &yes, Volumes: &yes, Timeout: &now})
	if podmanNotFound(err) {
		return nil
	}
	return errors.Join(err, errors.Join(reports.RmReportsErrs(result)...))
}

func (d *DockerEngine) ListHelpers(ctx context.Context) (map[string]string, error) {
	list, err := d.cli.ContainerList(ctx, container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("label", MoveHelperLabel))})
	names := map[string]string{}
	for _, c := range list {
		if len(c.Names) > 0 {
			names[strings.TrimPrefix(c.Names[0], "/")] = c.Labels[MoveHelperLabel]
		}
	}
	return names, err
}

func (p *PodmanEngine) ListHelpers(ctx context.Context) (map[string]string, error) {
	list, err := containers.List(p.operationContext(ctx), new(containers.ListOptions).WithAll(true).WithFilters(map[string][]string{"label": {MoveHelperLabel}}))
	names := map[string]string{}
	for _, c := range list {
		if len(c.Names) > 0 {
			names[c.Names[0]] = c.Labels[MoveHelperLabel]
		}
	}
	return names, err
}

func (d *DockerEngine) CreateMoveVolume(ctx context.Context, name string, labels map[string]string) error {
	made, err := d.cli.VolumeInspect(ctx, name)
	if err == nil {
		return ErrVolumeTaken
	}
	if !cerrdefs.IsNotFound(err) {
		return err
	}
	made, err = d.cli.VolumeCreate(ctx, volumetypes.CreateOptions{Name: name, Driver: "local", Labels: labels})
	// Docker answers a create of a name that is taken with what has it.
	if err == nil && !sameLabels(made.Labels, labels) {
		return ErrVolumeTaken
	}
	return err
}

func (p *PodmanEngine) CreateMoveVolume(ctx context.Context, name string, labels map[string]string) error {
	_, err := podmanvolumes.Create(p.operationContext(ctx), entitiesTypes.VolumeCreateOptions{Name: name, Driver: "local", Labels: labels}, nil)
	return err
}

func (d *DockerEngine) ListMoveVolumes(ctx context.Context, move string) ([]string, error) {
	list, err := d.cli.VolumeList(ctx, volumetypes.ListOptions{Filters: filters.NewArgs(filters.Arg("label", MoveLabel+"="+move))})
	if err != nil {
		return nil, err
	}
	var names []string
	for _, v := range list.Volumes {
		if v.Labels[MoveMarkLabel] == "" {
			names = append(names, v.Name)
		}
	}
	return names, nil
}

func (p *PodmanEngine) ListMoveVolumes(ctx context.Context, move string) ([]string, error) {
	list, err := p.listVolumes(ctx, new(podmanvolumes.ListOptions).WithFilters(map[string][]string{"label": {MoveLabel + "=" + move}}))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, v := range list {
		if v.Labels[MoveMarkLabel] == "" {
			names = append(names, v.Name)
		}
	}
	return names, nil
}
