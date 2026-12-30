package orchestrator

import (
	"context"
	"errors"
	nettypes "go.podman.io/common/libnetwork/types"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/containers/podman/v5/pkg/bindings/containers"
	"github.com/containers/podman/v5/pkg/specgen"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/network"

	"github.com/umayr/brine/dill/internal/config"
)

// JobSpec is deliberately independent of service configuration. Image must be
// locally available; no pull or retry is performed. Values are never logged.
type JobSpec struct {
	Name    string
	Image   string
	Network string
	User    string
	Command []string
	// Entrypoint replaces the image's; nil keeps it.
	Entrypoint []string
	Env        []string

	CapDrop         []string
	NoNewPrivileges bool
	Labels          map[string]string

	// Mounts are normalized and Secrets resolved, as a service's are.
	Mounts  []config.VolumeMount
	Secrets []config.ResolvedSecret
	// Stack scopes the named volumes, which are ensured before the create.
	Stack string
	// Container is [config.Job.Container]: the job's limits, devices, hosts,
	// init and logging, set as a service's are. Nil sets none.
	Container *config.Service
	// Networks are the declared ones it joins, which the caller has had made.
	// With none it joins Network.
	Networks []config.ResolvedNetwork
	// Check says that the job runs as a deployment's check, whose result the
	// deployment tells when it is over rather than each call to the engine.
	// Nothing of it goes on the container.
	Check bool
}

// creation is the job's container as both adapters build a service's, so that
// the settings the two share are made alike.
func (s JobSpec) creation(image string) (*creation, error) {
	c := &creation{name: s.Labels[JobNameLabel], stack: s.Stack, container: s.Name, image: image,
		svc: &config.Service{}, networks: s.Networks}
	if s.Container != nil {
		c.svc = s.Container
	}
	var err error
	c.resources, err = config.NormalizeResources(c.svc)
	return c, err
}

// Job containers carry these labels instead of the dill.managed ones: they are
// records of past runs, not services, so service commands never see them.
const (
	JobStackLabel    = "dill.job-stack"
	JobNameLabel     = "dill.job-name"
	JobRevisionLabel = "dill.job-revision"
	JobStartedLabel  = "dill.job-started"
	JobTimeoutLabel  = "dill.job-timeout" // the attempt's timeout in seconds, or empty
	// JobRunLabel is the ID of the recorded run a container was made for. A job
	// that is waited for, as dill job's is, has none.
	JobRunLabel = "dill.job-run"
)

// JobState is the engine's record of a job container.
type JobState struct {
	ID     string
	Labels map[string]string
	// At most one of Created (never started), Running (including paused or
	// stopping) and Exited is true. None is set for an unrecognised state.
	Created, Running, Exited bool
	ExitCode                 int  // negative when the engine lost how it ended
	OutOfMemory              bool // the engine says that is what killed it
	StartedAt, FinishedAt    time.Time
	// ImageID is the image the container runs, as the engine writes it.
	ImageID string
	// Env is its environment, as "NAME=value", and Command its entrypoint and
	// command in one. Both hold values that must not be logged.
	Env, Command []string
}

// JobResult is unknown unless Known is true. A known zero exit is success.
type JobResult struct {
	Known    bool
	ExitCode int64
}

// JobEngine creates non-service containers. It reads them by name or ID and
// changes them only by full ID.
type JobEngine interface {
	CreateJob(context.Context, JobSpec) (string, error)
	StartJob(context.Context, string) error
	WaitJob(context.Context, string) (JobResult, error)
	RemoveJob(context.Context, string) error
	// InspectJob returns ErrNotFound when there is no such container.
	InspectJob(context.Context, string) (JobState, error)
	// ListJobs names the stack's job containers.
	ListJobs(context.Context, string) ([]string, error)
}

// JobContainer is a container a job left, with the outcome it records.
type JobContainer struct {
	Name, ID string
	Running  bool
}

// StackJobs lists the containers the stack's jobs left, by name.
func StackJobs(ctx context.Context, engine Engine, stack string) ([]JobContainer, error) {
	names, err := engine.ListJobs(ctx, stack)
	if err != nil {
		return nil, &ResourceError{Operation: "list job containers", Resource: stack, Err: err}
	}
	var out []JobContainer
	for _, name := range names {
		state, err := engine.InspectJob(ctx, name)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err == nil && state.Labels[JobStackLabel] != stack {
			err = ErrOwnershipConflict
		}
		if err != nil {
			return nil, &ResourceError{Operation: "inspect job container", Resource: name, Err: err}
		}
		out = append(out, JobContainer{Name: name, ID: state.ID, Running: state.Running})
	}
	slices.SortFunc(out, func(a, b JobContainer) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// Leaving is how the container is removed, stopped first if stop. A job that
// ran again since has another container of the name, and this one is gone.
func (j JobContainer) Leaving(engine Engine, stop bool) LeavingContainer {
	out := LeavingContainer{Name: j.Name, ID: j.ID,
		Check: func(ctx context.Context) (bool, error) {
			state, err := engine.InspectJob(ctx, j.Name)
			if errors.Is(err, ErrNotFound) {
				return false, nil
			}
			if err == nil && state.ID == j.ID && state.Running && !stop {
				err = ErrRunning
			}
			return state.ID == j.ID, err
		},
		Remove: func(ctx context.Context) error { return engine.RemoveJob(ctx, j.ID) }}
	if stop {
		out.Stop = func(ctx context.Context) error { return engine.StopService(ctx, j.ID) }
	}
	return out
}

var errJob = errors.New("one-shot job operation failed")

// jobError is errJob, which says nothing of the engine's text, of a change that
// failed with err. It keeps one thing of err: that the engine did not answer.
func jobError(err error) error {
	if Answered(err) {
		return errJob
	}
	return unanswered{}
}

type unanswered struct{}

func (unanswered) Error() string   { return errJob.Error() }
func (unanswered) Unwrap() []error { return []error{errJob, io.ErrUnexpectedEOF} }

var jobID = regexp.MustCompile(`^[a-f0-9]{64}$`)

func validJobID(id string) bool { return jobID.MatchString(id) }

func (d *DockerEngine) CreateJob(ctx context.Context, s JobSpec) (string, error) {
	var securityOpt []string
	if s.NoNewPrivileges {
		securityOpt = []string{NoNewPrivilegesOption}
	}
	if len(s.Secrets) > 0 {
		if err := d.SecretFilesSupported(ctx); err != nil {
			return "", err
		}
	}
	mounts, tmpfs, err := d.volumeMounts(ctx, s.Labels[JobNameLabel], s.Mounts, s.Stack, "")
	if err != nil {
		return "", err
	}
	mounts = append(mounts, secretBinds(s.Secrets)...)
	helper, err := throughHelper(ctx, d, s.Image, s.Entrypoint, s.Command, s.Secrets)
	if err != nil {
		return "", err
	}
	if helper != nil {
		s.Entrypoint, s.Command = helper.entrypoint, helper.command
		mounts = append(mounts, secretBinds([]config.ResolvedSecret{helper.mount})...)
	}
	c, err := s.creation(s.Image)
	if err != nil {
		return "", err
	}
	host := dockerHost(c)
	host.RestartPolicy = container.RestartPolicy{Name: container.RestartPolicyDisabled}
	host.CapDrop, host.SecurityOpt = s.CapDrop, securityOpt
	host.Mounts, host.Binds, host.Tmpfs = mounts, relabelledBinds(s.Mounts), tmpfs
	host.NetworkMode = container.NetworkMode(s.Network)
	var endpoints *network.NetworkingConfig
	if len(s.Networks) > 0 {
		host.NetworkMode, endpoints = dockerNetworks(c)
	}
	r, e := d.cli.ContainerCreate(ctx, &container.Config{Image: s.Image, User: s.User, Entrypoint: s.Entrypoint, Cmd: s.Command, Env: s.Env, Labels: s.Labels}, host, endpoints, nil, s.Name)
	if e != nil || !validJobID(r.ID) {
		return "", errJob
	}
	return r.ID, nil
}

func (d *DockerEngine) StartJob(ctx context.Context, id string) error {
	if !validJobID(id) {
		return errJob
	}
	if err := d.cli.ContainerStart(ctx, id, container.StartOptions{}); err != nil {
		return jobError(err)
	}
	return nil
}
func (d *DockerEngine) WaitJob(ctx context.Context, id string) (JobResult, error) {
	if !validJobID(id) {
		return JobResult{}, errJob
	}
	result, errs := d.cli.ContainerWait(ctx, id, container.WaitConditionNotRunning)
	select {
	case r, ok := <-result:
		if !ok || r.Error != nil {
			return JobResult{}, errJob
		}
		return JobResult{true, r.StatusCode}, nil
	case <-errs:
		return JobResult{}, errJob
	case <-ctx.Done():
		return JobResult{}, errJob
	}
}
func (d *DockerEngine) RemoveJob(ctx context.Context, id string) error {
	if !validJobID(id) {
		return errJob
	}
	// RemoveVolumes takes only the anonymous volumes made for this container,
	// never a named one the job mounts.
	if d.cli.ContainerRemove(ctx, id, container.RemoveOptions{RemoveVolumes: true}) != nil {
		return errJob
	}
	return nil
}

func (d *DockerEngine) InspectJob(ctx context.Context, name string) (JobState, error) {
	info, err := d.cli.ContainerInspect(ctx, name)
	if cerrdefs.IsNotFound(err) {
		return JobState{}, ErrNotFound
	}
	if err != nil || info.ContainerJSONBase == nil || info.State == nil || info.Config == nil || !validJobID(info.ID) {
		return JobState{}, errJob
	}
	state := JobState{ID: info.ID, Labels: info.Config.Labels, ExitCode: info.State.ExitCode, OutOfMemory: info.State.OOMKilled, ImageID: info.Image,
		Env: info.Config.Env, Command: slices.Concat([]string(info.Config.Entrypoint), []string(info.Config.Cmd))}
	switch info.State.Status {
	case "created":
		state.Created = true
	case "running", "paused", "restarting":
		state.Running = true
	case "exited":
		state.Exited = true
	}
	// Unparsable or unset times stay zero.
	state.StartedAt, _ = time.Parse(time.RFC3339Nano, info.State.StartedAt)
	state.FinishedAt, _ = time.Parse(time.RFC3339Nano, info.State.FinishedAt)
	return state, nil
}
func (d *DockerEngine) ListJobs(ctx context.Context, stack string) ([]string, error) {
	list, err := d.cli.ContainerList(ctx, container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("label", JobStackLabel+"="+stack))})
	if err != nil {
		return nil, errJob
	}
	var names []string
	for _, c := range list {
		if len(c.Names) > 0 {
			names = append(names, strings.TrimPrefix(c.Names[0], "/"))
		}
	}
	return names, nil
}

func (p *PodmanEngine) InspectJob(ctx context.Context, name string) (JobState, error) {
	data, err := containers.Inspect(p.operationContext(ctx), name, nil)
	if podmanNotFound(err) {
		return JobState{}, ErrNotFound
	}
	if err != nil || data == nil || data.State == nil || data.Config == nil || !validJobID(data.ID) {
		return JobState{}, errJob
	}
	state := JobState{ID: data.ID, Labels: data.Config.Labels, ExitCode: int(data.State.ExitCode), OutOfMemory: data.State.OOMKilled, StartedAt: data.State.StartedAt, FinishedAt: data.State.FinishedAt, ImageID: data.Image,
		Env: data.Config.Env, Command: slices.Concat(data.Config.Entrypoint, data.Config.Cmd)}
	switch data.State.Status {
	case "created", "configured", "initialized":
		state.Created = true
	case "running", "paused", "stopping":
		state.Running = true
	case "exited", "stopped":
		state.Exited = true
		// After the host restarts, Podman calls a container that was running
		// exited, with the code 0 and no time of its end: how it ended is lost.
		// It notes the start only once the container runs, so one that ends at
		// once can end a little before it.
		if state.StartedAt.Sub(state.FinishedAt) > time.Minute {
			state.ExitCode = -1
		}
	}
	return state, nil
}
func (p *PodmanEngine) ListJobs(ctx context.Context, stack string) ([]string, error) {
	all := true
	list, err := containers.List(p.operationContext(ctx), &containers.ListOptions{All: &all, Filters: map[string][]string{"label": {JobStackLabel + "=" + stack}}})
	if err != nil {
		return nil, errJob
	}
	var names []string
	for _, c := range list {
		if len(c.Names) > 0 {
			names = append(names, strings.TrimPrefix(c.Names[0], "/"))
		}
	}
	return names, nil
}

func (p *PodmanEngine) CreateJob(ctx context.Context, s JobSpec) (string, error) {
	image, err := p.LocalImageID(ctx, s.Image, "")
	if err != nil || image == "" {
		return "", errors.New("job image not available locally")
	}
	c, err := s.creation(image)
	if err != nil {
		return "", err
	}
	if err := ValidateCapabilities("podman", map[string]*config.Service{c.name: c.svc}); err != nil {
		return "", ForJob(err, c.name)
	}
	spec := podmanSpec(c)
	spec.User = s.User
	spec.CapDrop = s.CapDrop
	spec.Labels = s.Labels
	if s.NoNewPrivileges {
		yes := true
		spec.NoNewPrivileges = &yes
	}
	switch {
	case len(s.Networks) > 0:
		if err := podmanNetworks(c, spec); err != nil {
			return "", err
		}
	case s.Network != "":
		spec.NetNS = specgen.Namespace{NSMode: specgen.Bridge}
		spec.Networks = map[string]nettypes.PerNetworkOptions{s.Network: {}}
	}
	spec.Env = map[string]string{}
	for _, v := range s.Env {
		for i := 0; i < len(v); i++ {
			if v[i] == '=' {
				spec.Env[v[:i]] = v[i+1:]
				break
			}
		}
	}
	if len(s.Secrets) > 0 {
		if err := p.SecretFilesSupported(ctx); err != nil {
			return "", err
		}
		// As for a service: containers.conf may default to a remapped
		// namespace, where the secret files cannot be read.
		spec.UserNS = specgen.Namespace{NSMode: specgen.Host}
	}
	if err := p.addMounts(ctx, spec, s.Labels[JobNameLabel], s.Mounts, s.Stack, ""); err != nil {
		return "", err
	}
	addSecretBinds(spec, s.Secrets)
	spec.Command, spec.Entrypoint = s.Command, s.Entrypoint
	helper, err := throughHelper(ctx, p, image, s.Entrypoint, s.Command, s.Secrets)
	if err != nil {
		return "", err
	}
	if helper != nil {
		spec.Command, spec.Entrypoint = helper.command, helper.entrypoint
		addSecretBinds(spec, []config.ResolvedSecret{helper.mount})
	}
	r, e := containers.CreateWithSpec(p.operationContext(ctx), spec, nil)
	if e != nil || !validJobID(r.ID) {
		return "", errJob
	}
	return r.ID, nil
}
func (p *PodmanEngine) StartJob(ctx context.Context, id string) error {
	if !validJobID(id) {
		return errJob
	}
	if err := containers.Start(p.operationContext(ctx), id, nil); err != nil {
		return jobError(err)
	}
	return nil
}
func (p *PodmanEngine) WaitJob(ctx context.Context, id string) (JobResult, error) {
	if !validJobID(id) {
		return JobResult{}, errJob
	}
	code, e := containers.Wait(p.operationContext(ctx), id, nil)
	if e != nil {
		return JobResult{}, errJob
	}
	return JobResult{true, int64(code)}, nil
}
func (p *PodmanEngine) RemoveJob(ctx context.Context, id string) error {
	if !validJobID(id) {
		return errJob
	}
	// Volumes takes the container's anonymous volumes, never a named one the
	// job mounts.
	withVolumes := true
	reports, e := containers.Remove(p.removalContext(ctx), id, &containers.RemoveOptions{Volumes: &withVolumes})
	if e != nil || len(reports) != 1 || reports[0] == nil || reports[0].Err != nil {
		return errJob
	}
	return nil
}
