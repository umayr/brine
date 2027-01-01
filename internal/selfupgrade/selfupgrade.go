// Package selfupgrade replaces a Brine agent's own container with one of a later
// release.
//
// Three programs take part: the old agent, a helper it starts from the new
// image, and the new agent the helper makes. Any of them can stop at any
// moment, and so can the machine. They share only the engine's containers and
// the journal in the agent's folder. The old container is O, named N and then
// N-old, the new one W, named N.
//
//	journal   containers                  what happens next
//	none      O runs as N                 nothing
//	open      O runs as N, no W           the helper renames O and stops it
//	open      O stopped or runs as N-old  the helper stops O and makes W
//	open      O stopped, W not running    the helper starts W
//	open      O stopped, W runs           the helper waits for W to be accepted
//	accepted  O stopped, W                the helper removes O and the journal
//	failed    O stopped, maybe W          the helper removes W, renames and starts O
//	done      O runs as N                 O reports why, until the next upgrade
//
// W is accepted once Brine has asked it about itself and it has answered with
// its engine.
//
// An agent connects to Brine only if it is the one that should: O while the
// journal is none, failed or done, W while it is open or accepted. So there are
// never two. There is never none, because the helper restarts with the engine,
// every agent start starts it again or makes it anew, and O is removed only
// after W was accepted.
//
// An O that runs waits for the helper to stop it. A helper that has not begun
// within a minute, or has left O running for ten, is removed by O, which then
// takes the upgrade back itself, as it does when it starts and finds it failed.
// Once the helper has stopped O, O can do nothing until it is started: the
// helper, which the engine restarts, is what goes on. Were it unable to run from
// then on, a person would have to start O.
//
// Once O is gone and with it the journal, the helper removes releases of the
// image's repository that are earlier than O's, and that no container uses: the
// new image and O's stay, as the way back. It is no part of the upgrade, so what
// fails is only logged.
//
// The old agent writes the journal and the helper's command line, and a later
// release reads them: add to them, never change them.
package selfupgrade

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/distribution/reference"
	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/ownerfile"
)

// Command is the brine command the helper runs, with --state-dir and
// --engine-socket.
const Command = "upgrade-helper"

const (
	// label marks the container an upgrade made, with the journal's ID.
	label        = "brine.upgrade"
	journalFile  = "upgrade.json"
	acceptedFile = "upgrade-accepted"

	accepted = "accepted"
	failed   = "failed"
)

// How long each wait is. Tests shorten them.
var (
	// acceptWait is how long the new agent has to be accepted by Brine.
	acceptWait = 2 * time.Minute
	// helperWait is how long the helper has to begin.
	helperWait = time.Minute
	// stuckWait is how long a helper that has begun may leave the old agent
	// running: longer than its stop timeout and acceptWait together.
	stuckWait = 10 * time.Minute
	poll      = time.Second
	retry     = 5 * time.Second
)

// Engine is what an upgrade needs of the engine. *client.Client is one, for
// Docker and for Podman's compatible API.
type Engine interface {
	ContainerInspect(context.Context, string) (container.InspectResponse, error)
	ContainerList(context.Context, container.ListOptions) ([]container.Summary, error)
	ContainerCreate(context.Context, *container.Config, *container.HostConfig, *network.NetworkingConfig, *ocispec.Platform, string) (container.CreateResponse, error)
	ContainerStart(context.Context, string, container.StartOptions) error
	ContainerStop(context.Context, string, container.StopOptions) error
	ContainerRename(context.Context, string, string) error
	ContainerRemove(context.Context, string, container.RemoveOptions) error
	ImageInspect(context.Context, string, ...client.ImageInspectOption) (image.InspectResponse, error)
	ImagePull(context.Context, string, image.PullOptions) (io.ReadCloser, error)
	ImageList(context.Context, image.ListOptions) ([]image.Summary, error)
	ImageRemove(context.Context, string, image.RemoveOptions) ([]image.DeleteResponse, error)
	DiskUsage(context.Context, types.DiskUsageOptions) (types.DiskUsage, error)
}

type journal struct {
	ID string `json:"id"`
	// Name is the agent container's, Old its ID and Helper the helper's name.
	Name   string `json:"name"`
	Old    string `json:"old"`
	Helper string `json:"helper"`
	// Image is what the helper and the new agent run.
	Image   string `json:"image"`
	Version string `json:"version"`
	// Verdict is empty while it is open.
	Verdict string               `json:"verdict,omitempty"`
	Failure agentapi.UpgradeCode `json:"failure,omitempty"`
	// Detail is the engine's own words for a failure. The helper's log goes with
	// it, so the old agent says them in its own, and they stay on this host.
	Detail string `json:"detail,omitempty"`
	// Started says the helper has begun, and Done that nothing is left to do:
	// the journal is kept only to report a failure.
	Started bool `json:"started,omitempty"`
	Done    bool `json:"done,omitempty"`
}

// readJournal is nil without one.
func readJournal(dir string) (*journal, error) {
	data, err := os.ReadFile(filepath.Join(dir, journalFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	j := &journal{}
	if err := json.Unmarshal(data, j); err != nil || j.ID == "" || j.Name == "" || j.Old == "" || j.Helper == "" {
		return nil, errors.New("the upgrade journal is damaged")
	}
	return j, nil
}

func writeJournal(dir string, j *journal) error {
	data, err := json.Marshal(j)
	if err != nil {
		return err
	}
	return ownerfile.Replace(filepath.Join(dir, journalFile), data)
}

func removeJournal(dir string) error {
	for _, name := range []string{journalFile, acceptedFile} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func newID() string {
	raw := make([]byte, 8)
	_, _ = rand.Read(raw) // never fails
	return hex.EncodeToString(raw)
}

// lookup inspects a container, and says whether there is one.
func lookup(ctx context.Context, e Engine, id string) (container.InspectResponse, bool, error) {
	c, err := e.ContainerInspect(ctx, id)
	if cerrdefs.IsNotFound(err) {
		return container.InspectResponse{}, false, nil
	}
	if err == nil && (c.ContainerJSONBase == nil || c.Config == nil || c.HostConfig == nil || c.State == nil) {
		err = errors.New("the engine did not describe the container")
	}
	return c, err == nil, err
}

// made is the container the upgrade of this ID made, if there is one.
func made(ctx context.Context, e Engine, id string) (container.InspectResponse, bool, error) {
	list, err := e.ContainerList(ctx, container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("label", label+"="+id))})
	if err != nil || len(list) == 0 {
		return container.InspectResponse{}, false, err
	}
	return lookup(ctx, e, list[0].ID)
}

func running(c container.InspectResponse) bool { return c.State.Running || c.State.Restarting }

func named(c container.InspectResponse, name string) bool {
	return strings.TrimPrefix(c.Name, "/") == name
}

func remove(ctx context.Context, e Engine, id string) error {
	err := e.ContainerRemove(ctx, id, container.RemoveOptions{Force: true})
	if cerrdefs.IsNotFound(err) {
		return nil
	}
	return err
}

// repository is the name of the image ref without its tag or digest.
func repository(ref string) (string, bool) {
	if strings.HasPrefix(ref, "sha256:") {
		return "", false
	}
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return "", false
	}
	return reference.FamiliarName(named), true
}

// managed are the labels of containers that something else keeps: it would
// undo the upgrade, or lose track of its container.
var managed = []string{
	"com.docker.compose.project", "io.podman.compose.project", "PODMAN_SYSTEMD_UNIT",
	"com.docker.swarm.service.id", "io.kubernetes.pod.name", "dill.stack",
}

// refusal says why the agent container c cannot be replaced, or is unspecified.
// Each of folders holds what must survive it.
func refusal(c container.InspectResponse, folders []string) agentapi.UpgradeCode {
	for _, name := range managed {
		if _, ok := c.Config.Labels[name]; ok {
			return agentapi.UpgradeCode_UPGRADE_CODE_MANAGED
		}
	}
	// One removed when it stops could not be gone back to.
	if c.HostConfig.AutoRemove || c.HostConfig.NetworkMode.IsContainer() {
		return agentapi.UpgradeCode_UPGRADE_CODE_MANAGED
	}
	for _, folder := range folders {
		if !slices.ContainsFunc(c.Mounts, func(m container.MountPoint) bool {
			inside, err := filepath.Rel(m.Destination, folder)
			return (m.Type == mount.TypeBind || m.Type == mount.TypeVolume) && err == nil && filepath.IsLocal(inside)
		}) {
			return agentapi.UpgradeCode_UPGRADE_CODE_UNSUPPORTED
		}
	}
	if _, ok := repository(c.Config.Image); !ok {
		return agentapi.UpgradeCode_UPGRADE_CODE_UNSUPPORTED
	}
	return agentapi.UpgradeCode_UPGRADE_CODE_UNSPECIFIED
}

// binds are c's binds, with the volumes it got without naming them, so that
// the next container has the same ones.
func binds(c container.InspectResponse) []string {
	out := slices.Clone(c.HostConfig.Binds)
	given := map[string]bool{}
	for _, bind := range out {
		if parts := strings.Split(bind, ":"); len(parts) > 1 {
			given[parts[1]] = true
		}
	}
	for _, m := range c.HostConfig.Mounts {
		given[m.Target] = true
	}
	for _, m := range c.Mounts {
		if m.Type == mount.TypeVolume && m.Name != "" && !given[m.Destination] {
			out = append(out, m.Name+":"+m.Destination)
		}
	}
	return out
}

// replacement is what creates a container like c that runs ref. What c took
// from its own image, old, is left for the new image to say.
func replacement(c container.InspectResponse, old image.InspectResponse, ref, id string) (*container.Config, *container.HostConfig, *network.NetworkingConfig) {
	config, host := *c.Config, *c.HostConfig
	config.Image = ref
	config.Env = slices.Clone(config.Env)
	config.Labels = maps.Clone(config.Labels)
	if config.Labels == nil {
		config.Labels = map[string]string{}
	}
	if was := old.Config; was != nil {
		config.Env = slices.DeleteFunc(config.Env, func(v string) bool { return slices.Contains(was.Env, v) })
		maps.DeleteFunc(config.Labels, func(k, v string) bool { old, ok := was.Labels[k]; return ok && old == v })
		if slices.Equal(config.Cmd, was.Cmd) {
			config.Cmd = nil
		}
		if slices.Equal(config.Entrypoint, was.Entrypoint) {
			config.Entrypoint = nil
		}
		if config.WorkingDir == was.WorkingDir {
			config.WorkingDir = ""
		}
		if config.User == was.User {
			config.User = ""
		}
		if reflect.DeepEqual(config.Healthcheck, was.Healthcheck) {
			config.Healthcheck = nil
		}
	}
	config.Labels[label] = id
	// Podman reports what a container shares with the machine as if it had been
	// asked for, and then refuses to be asked for it.
	if host.IpcMode.IsHost() {
		host.ShmSize = 0
	}
	// The engine names a host after its container unless told otherwise.
	if host.UTSMode.IsHost() || len(c.ID) >= 12 && config.Hostname == c.ID[:12] {
		config.Env = slices.DeleteFunc(config.Env, func(v string) bool { return v == "HOSTNAME="+config.Hostname })
		config.Hostname = ""
	}
	host.Binds = binds(c)

	var networks *network.NetworkingConfig
	mode := host.NetworkMode
	if c.NetworkSettings != nil && !mode.IsHost() && !mode.IsNone() {
		networks = &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{}}
		for name, endpoint := range c.NetworkSettings.Networks {
			// Only a network made by someone takes aliases and addresses.
			if name == "bridge" || name == "podman" || name == "default" || endpoint == nil {
				continue
			}
			networks.EndpointsConfig[name] = &network.EndpointSettings{
				Aliases:    slices.DeleteFunc(slices.Clone(endpoint.Aliases), func(a string) bool { return strings.HasPrefix(c.ID, a) }),
				IPAMConfig: endpoint.IPAMConfig, DriverOpts: endpoint.DriverOpts,
			}
		}
		if len(networks.EndpointsConfig) == 0 {
			networks = nil
		}
	}
	return &config, &host, networks
}

// createHelper makes and starts the helper of j, with the agent container's
// mounts and rights and no network: it only talks to the engine's socket.
func createHelper(ctx context.Context, e Engine, agent container.InspectResponse, j *journal, dir, socket string) error {
	config := &container.Config{
		Image: j.Image, User: agent.Config.User, Entrypoint: []string{"brine"},
		Cmd:         []string{Command, "--state-dir", dir, "--engine-socket", socket},
		Healthcheck: &container.HealthConfig{Test: []string{"NONE"}},
	}
	was := agent.HostConfig
	host := &container.HostConfig{
		Binds: binds(agent), Mounts: was.Mounts, Privileged: was.Privileged, SecurityOpt: was.SecurityOpt,
		UsernsMode: was.UsernsMode, GroupAdd: was.GroupAdd, NetworkMode: "none",
		// Podman starts only these again after a reboot.
		RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyAlways},
	}
	if _, err := e.ContainerCreate(ctx, config, host, nil, nil, j.Helper); err != nil {
		return fmt.Errorf("create the helper: %w", err)
	}
	if err := e.ContainerStart(ctx, j.Helper, container.StartOptions{}); err != nil {
		return fmt.Errorf("start the helper: %w", err)
	}
	return nil
}

// pull downloads ref.
func pull(ctx context.Context, e Engine, ref string) error {
	stream, err := e.ImagePull(ctx, ref, image.PullOptions{})
	if err != nil {
		return err
	}
	defer stream.Close()
	lines := json.NewDecoder(stream)
	for {
		var line struct {
			Error string `json:"error"`
		}
		switch err := lines.Decode(&line); {
		case errors.Is(err, io.EOF):
			_, err := e.ImageInspect(ctx, ref)
			return err
		case err != nil:
			return err
		case line.Error != "":
			return errors.New(line.Error)
		}
	}
}

// sleep waits, and reports whether ctx is still open.
func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}
