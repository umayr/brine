package orchestrator

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/containers/podman/v5/pkg/bindings/containers"
	"github.com/containers/podman/v5/pkg/domain/entities/reports"
	dockertypes "github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"

	"github.com/umayr/brine/dill/internal/config"
)

// ProbeLabel marks a probe container; its value is the stack. A probe never
// carries dill.managed, so plan, ps and pruning do not see it.
const ProbeLabel = "dill.probe"

const probePrefix = "dill-probe-"

func probeName() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b) // never fails
	return probePrefix + hex.EncodeToString(b)
}

// probeVolume returns what a probe mounts for the named volume source: the
// volume itself, after the checks StartService makes of an existing one, or ""
// for an anonymous stand-in when it does not exist yet. It creates nothing.
func probeVolume(ctx context.Context, e interface {
	declarationAPI
	EnsureVolume(context.Context, string, string) error
}, v config.VolumeMount, source, stack string) (string, error) {
	if source == "" {
		return "", nil
	}
	if v.Declaration != nil {
		// Also refuses a missing external volume and a differing managed one.
		action, err := declared(ctx, e, source, stack, *v.Declaration, false)
		if err != nil || action == createManaged {
			return "", err
		}
		return source, nil
	}
	live, err := e.inspectDeclaration(ctx, source)
	if err != nil {
		return "", fmt.Errorf("cannot inspect volume %q", source)
	}
	if live == nil {
		return "", nil
	}
	if !v.External {
		err = e.EnsureVolume(ctx, source, stack) // only checks an existing volume
	}
	return source, err
}

// ProbeError reports the service and the field the engine rejected when it was
// asked to create the service's probe. Its message carries no configured value;
// the engine's own error is only reachable through Unwrap, but for GPUs: what it
// says of those is how one learns what the host lacks.
type ProbeError struct {
	Service, Field string
	Job            bool // Service names a job
	cause          error
}

func (e *ProbeError) Error() string {
	if e.Field == gpuField {
		reason := strings.Join(strings.Fields(strings.TrimPrefix(e.cause.Error(), "Error response from daemon: ")), " ")
		return fmt.Sprintf("service %q: the engine cannot give it the GPUs it asks for: %.400s. The host needs an NVIDIA GPU, its driver and the NVIDIA Container Toolkit; nothing was stopped or removed", e.Service, reason)
	}
	reason := ""
	msg := strings.ToLower(e.cause.Error())
	for _, s := range []string{"no such file", "does not exist", "no such image", "not found", "not known"} {
		if strings.Contains(msg, s) {
			reason = " (not found by the engine)"
			break
		}
	}
	if e.Field == "ulimits" && strings.Contains(msg, "not permitted") {
		reason = " (the host does not let it raise them so far)"
	}
	if strings.HasSuffix(e.Field, "].containerPath") {
		reason = " (inside an LXC a device keeps the path it has on the host)"
	}
	kind := "service"
	if e.Job {
		kind = "job"
	}
	return fmt.Sprintf("%s %q: the engine rejected %s%s; nothing was stopped or removed", kind, e.Service, e.Field, reason)
}

func (e *ProbeError) Unwrap() error { return e.cause }

const gpuField = "gpus"

// makingDevices is in what runc says when it cannot make a device. Without all of
// root's rights, as inside an LXC, it binds the host's in place of making one, and
// looks for that at the container's path.
const makingDevices = "error creating device nodes"

// rejectedField names the service field an engine create error is about.
func rejectedField(svc *config.Service, volumes []config.VolumeMount, err error) string {
	msg := strings.ToLower(err.Error())
	has := func(value string) bool { return len(value) > 1 && strings.Contains(msg, strings.ToLower(value)) }
	if strings.Contains(msg, "no such image") || strings.Contains(msg, "image not known") {
		return "image"
	}
	// A mount is named by its path, as in the recipe; a device has no name there.
	for _, v := range volumes {
		if has(v.Source) {
			key := "volume"
			if v.Type == "bind" {
				key = "bind"
			}
			return fmt.Sprintf("mounts[%q].%s", v.Target, key)
		}
	}
	for i, d := range svc.Devices {
		if has(d.HostPath) {
			return fmt.Sprintf("devices[%d].hostPath", i)
		}
		if strings.Contains(msg, makingDevices) && has(d.ContainerPath) {
			return fmt.Sprintf("devices[%d].containerPath", i)
		}
	}
	for _, v := range volumes {
		if has(v.Target) {
			return fmt.Sprintf("mounts[%q]", v.Target)
		}
	}
	for _, f := range []struct{ word, field string }{
		{"propagation", "mounts"}, {"mount", "mounts"}, {"volume", "mounts"}, {"device", "devices"},
		{"sysctl", "sysctls"}, {"ulimit", "ulimits"}, {"rlimit", "ulimits"}, {"memory", "memLimit or memReservation"},
		{"cpu", "cpu limits"}, {"capability", "capAdd or capDrop"}, {"logging", "logging"}, {"log driver", "logging"},
		{"image", "image"},
	} {
		if strings.Contains(msg, f.word) {
			return f.field
		}
	}
	return "its container options"
}

// finishProbe removes the probe, with its anonymous volumes, whatever create
// reported: an uncertain create can leave a container behind.
func finishProbe(ctx context.Context, name string, svc *config.Service, volumes []config.VolumeMount, probe string, createErr error, remove func(context.Context, string) error) error {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), failedStartCleanupTimeout)
	defer cancel()
	removeErr := remove(cleanupCtx, probe)
	if removeErr != nil {
		removeErr = fmt.Errorf("probe container %q may be retained: %w", probe, removeErr)
	}
	if createErr != nil {
		if ctx.Err() != nil {
			return errors.Join(ctx.Err(), removeErr)
		}
		if !errors.As(createErr, new(*StorageError)) {
			createErr = &ProbeError{Service: name, Field: rejectedField(svc, volumes, createErr), cause: createErr}
		}
	}
	return errors.Join(createErr, removeErr)
}

// ProbeService creates, without starting, a throwaway container with svc's
// mounts, devices, image and options and no network, reads the storage markers
// its mounts expect, then removes it. Devices, GPUs and ulimits, which an engine
// refuses only at a start, are tried with a second one, in which nothing runs.
func (d *DockerEngine) ProbeService(ctx context.Context, name string, svc *config.Service, stack string, o StartOptions) error {
	_, err := d.create(ctx, &creation{name: name, stack: stack, svc: svc, options: o, probe: probeName()})
	return err
}

// ProbeService is DockerEngine.ProbeService for Podman.
func (p *PodmanEngine) ProbeService(ctx context.Context, name string, svc *config.Service, stack string, o StartOptions) error {
	_, err := p.create(ctx, &creation{name: name, stack: stack, svc: svc, options: o, probe: probeName()})
	return err
}

func (d *DockerEngine) removeProbe(ctx context.Context, id string) error {
	err := d.cli.ContainerRemove(ctx, id, dockertypes.RemoveOptions{Force: true, RemoveVolumes: true})
	if cerrdefs.IsNotFound(err) {
		return nil
	}
	return err
}

func (p *PodmanEngine) removeProbe(ctx context.Context, id string) error {
	yes := true
	result, err := containers.Remove(p.operationContext(ctx), id, &containers.RemoveOptions{Force: &yes, Volumes: &yes})
	if podmanNotFound(err) {
		return nil
	}
	return errors.Join(err, errors.Join(reports.RmReportsErrs(result)...))
}

// isProbe rejects anything that only borrows the label.
func isProbe(names []string, labels map[string]string) bool {
	return labels["dill.managed"] == "" && len(names) > 0 && strings.HasPrefix(strings.TrimPrefix(names[0], "/"), probePrefix)
}

// RemoveProbes removes probes an interrupted run of the stack left behind.
func (d *DockerEngine) RemoveProbes(ctx context.Context, stack string) error {
	list, err := d.cli.ContainerList(ctx, dockertypes.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("label", ProbeLabel+"="+stack))})
	if err != nil {
		return fmt.Errorf("list leftover probes: %w", err)
	}
	for _, c := range list {
		if isProbe(c.Names, c.Labels) {
			if err := d.removeProbe(ctx, c.ID); err != nil {
				return fmt.Errorf("remove leftover probe %s: %w", c.ID, err)
			}
		}
	}
	return nil
}

// RemoveProbes is DockerEngine.RemoveProbes for Podman.
func (p *PodmanEngine) RemoveProbes(ctx context.Context, stack string) error {
	all := true
	list, err := containers.List(p.operationContext(ctx), &containers.ListOptions{All: &all, Filters: map[string][]string{"label": {ProbeLabel + "=" + stack}}})
	if err != nil {
		return fmt.Errorf("list leftover probes: %w", err)
	}
	for _, c := range list {
		if isProbe(c.Names, c.Labels) {
			if err := p.removeProbe(ctx, c.ID); err != nil {
				return fmt.Errorf("remove leftover probe %s: %w", c.ID, err)
			}
		}
	}
	return nil
}
