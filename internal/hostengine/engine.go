// Package hostengine is engine.Engine for a paired host, answered by its Brine
// agent.
//
// It has no console: that stays local. A pull may carry registry credentials
// for that one pull; they are sent in the request and kept nowhere.
package hostengine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
)

// Clients gives a client for a host's current connection, as hosts.Directory
// does.
type Clients interface {
	Client(id string) (agentapi.HostServiceClient, error)
}

// Engine is one host's container engine. It asks for a new client on every
// call, so it keeps working after the agent reconnects.
type Engine struct {
	clients Clients
	host    string
}

var (
	_ engine.Engine                   = (*Engine)(nil)
	_ engine.ContainerMetricsReader   = (*Engine)(nil)
	_ engine.RegistryCredentialPuller = (*Engine)(nil)
	_ engine.ResourceInventoryReader  = (*Engine)(nil)
	_ engine.RestartCountReader       = (*Engine)(nil)
)

// New returns the engine of the paired host with this ID.
func New(clients Clients, host string) *Engine { return &Engine{clients: clients, host: host} }

// Close does nothing: the connection belongs to the agent.
func (e *Engine) Close() error { return nil }

func (e *Engine) client() (agentapi.HostServiceClient, error) {
	client, err := e.clients.Client(e.host)
	if err != nil {
		return nil, notSent(err)
	}
	return client, nil
}

func (e *Engine) ListContainers(ctx context.Context) ([]engine.ContainerInfo, error) {
	client, err := e.client()
	if err != nil {
		return nil, err
	}
	response, err := client.ListContainers(ctx, &agentapi.ListContainersRequest{})
	if err != nil {
		return nil, readError(ctx, err)
	}
	out := make([]engine.ContainerInfo, 0, len(response.GetContainers()))
	for _, c := range response.GetContainers() {
		out = append(out, containerInfo(c))
	}
	return out, nil
}

func containerInfo(c *agentapi.Container) engine.ContainerInfo {
	info := engine.ContainerInfo{
		ID: c.GetId(), Name: c.GetName(), Image: c.GetImage(), State: c.GetState(), Status: c.GetStatus(),
		Ports: c.GetPorts(), Labels: c.GetLabels(), Stack: c.GetStack(),
		HealthStatus: c.HealthStatus, HealthConfigured: c.HealthConfigured, RestartCount: c.RestartCount,
		Created: at(c.GetCreatedAt()), Self: c.GetSelf(), HoldsStorage: c.GetHoldsStorage(), ImageID: c.GetImageId(), ImageMounts: c.GetImageMounts(),
		Killed: c.GetKilled(),
	}
	// An older agent reports a container between restarts as running.
	engine.SettleState(&info)
	// The local engine reports empty lists here, never nil ones.
	if info.Ports == nil {
		info.Ports = []string{}
	}
	if info.Labels == nil {
		info.Labels = map[string]string{}
	}
	return info
}

// at is the zero time for a time the host did not report.
func at(t *timestamppb.Timestamp) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.AsTime()
}

func (e *Engine) InspectContainer(ctx context.Context, ref string) (*engine.ContainerInfo, error) {
	id, err := e.containerID(ctx, ref)
	if err != nil {
		return nil, err
	}
	client, err := e.client()
	if err != nil {
		return nil, err
	}
	response, err := client.InspectContainer(ctx, &agentapi.InspectContainerRequest{Id: id})
	if err != nil {
		return nil, readError(ctx, err)
	}
	info := containerInfo(response.GetContainer())
	info.ImageID = response.GetImageId()
	if networks := response.GetNetworks(); networks != nil {
		info.Networks = make([]engine.NetworkAttachment, 0, len(networks.GetItems()))
		for _, n := range networks.GetItems() {
			info.Networks = append(info.Networks, engine.NetworkAttachment{Name: n.GetName(), IPv4: n.GetIpv4(), IPv6: n.GetIpv6()})
		}
	}
	if mounts := response.GetMounts(); mounts != nil {
		info.Mounts = make([]engine.MountAttachment, 0, len(mounts.GetItems()))
		for _, m := range mounts.GetItems() {
			info.Mounts = append(info.Mounts, engine.MountAttachment{Destination: m.GetDestination(), Type: m.GetType(), Volume: m.GetVolume(), Writable: m.GetWritable()})
		}
	}
	return &info, nil
}

var (
	fullContainerID = regexp.MustCompile(`^[0-9a-f]{64}$`)
	fullImageID     = regexp.MustCompile(`^(sha256:)?[0-9a-f]{64}$`)
	shortImageID    = regexp.MustCompile(`^(sha256:)?[0-9a-f]{12,63}$`)
)

// containerID turns a name or the start of an ID, which the local engine takes
// as they are, into the full ID the agent asks for.
func (e *Engine) containerID(ctx context.Context, ref string) (string, error) {
	if fullContainerID.MatchString(ref) {
		return ref, nil
	}
	containers, err := e.ListContainers(ctx)
	if err != nil {
		return "", err
	}
	var matches []string
	for _, c := range containers {
		if c.Name == ref {
			return c.ID, nil
		}
		if ref != "" && strings.HasPrefix(c.ID, ref) {
			matches = append(matches, c.ID)
		}
	}
	if len(matches) != 1 {
		return "", refused(agentapi.ReasonNotFound)
	}
	return matches[0], nil
}

func (e *Engine) StartContainer(ctx context.Context, id string) error {
	defer engine.Changing()()
	return e.change(ctx, id, agentapi.ContainerChange_CONTAINER_CHANGE_START)
}

func (e *Engine) StopContainer(ctx context.Context, id string) error {
	defer engine.Changing()()
	return e.change(ctx, id, agentapi.ContainerChange_CONTAINER_CHANGE_STOP)
}

func (e *Engine) RestartContainer(ctx context.Context, id string) error {
	defer engine.Changing()()
	return e.change(ctx, id, agentapi.ContainerChange_CONTAINER_CHANGE_RESTART)
}

func (e *Engine) change(ctx context.Context, ref string, change agentapi.ContainerChange) error {
	id, err := e.containerID(ctx, ref)
	if err != nil {
		return err
	}
	client, err := e.client()
	if err != nil {
		return err
	}
	if _, err := client.ChangeContainerState(ctx, &agentapi.ChangeContainerStateRequest{ContainerId: id, Change: change}); err != nil {
		return changeError(ctx, err)
	}
	return nil
}

// ContainerLogs differs from the local engine in one way: the agent sends at
// most 10000 lines, so asking for all of them (tail 0) is refused.
func (e *Engine) ContainerLogs(ctx context.Context, ref string, follow bool, tail int) (io.ReadCloser, error) {
	if tail <= 0 {
		return nil, refused(agentapi.ReasonInvalidArgument)
	}
	return e.logs(ctx, ref, &agentapi.StreamContainerLogsRequest{Follow: follow}, tail)
}

// ReadTimedLogs implements engine.TimedLogReader. An agent without
// FEATURE_LOG_TIMES ignores what it asks for, so the caller asks only one that
// lists it.
func (e *Engine) ReadTimedLogs(ctx context.Context, ref string, o engine.LogOptions) (io.ReadCloser, error) {
	if o.Tail < 0 || o.Tail == 0 && o.Since.IsZero() {
		return nil, refused(agentapi.ReasonInvalidArgument)
	}
	request := &agentapi.StreamContainerLogsRequest{Follow: o.Follow, Timestamps: true}
	if !o.Since.IsZero() {
		request.Since = timestamppb.New(o.Since)
	}
	if !o.Until.IsZero() {
		request.Until = timestamppb.New(o.Until)
	}
	return e.logs(ctx, ref, request, o.Tail)
}

func (e *Engine) logs(ctx context.Context, ref string, request *agentapi.StreamContainerLogsRequest, tail int) (io.ReadCloser, error) {
	if int64(tail) > 1<<31 {
		return nil, refused(agentapi.ReasonInvalidArgument)
	}
	id, err := e.containerID(ctx, ref)
	if err != nil {
		return nil, err
	}
	client, err := e.client()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	request.ContainerId, request.Tail = id, uint32(tail)
	stream, err := client.StreamContainerLogs(ctx, request)
	if err == nil {
		err = opened(stream)
	}
	if err != nil {
		defer cancel()
		return nil, readError(ctx, err)
	}
	return &reader{cancel: cancel, next: func() ([]byte, error) {
		message, err := stream.Recv()
		if err != nil && err != io.EOF {
			return nil, readError(ctx, err)
		}
		return message.GetData(), err
	}}, nil
}

func (e *Engine) PullImage(ctx context.Context, ref string) (io.ReadCloser, error) {
	return e.pull(ctx, &agentapi.PullImageRequest{Reference: ref})
}

// CheckImageAccess asks the host what the registry answers without a login. An
// agent that cannot be asked, an older one among them, is unknown.
func (e *Engine) CheckImageAccess(ctx context.Context, ref string) engine.ImageAccess {
	client, err := e.client()
	if err != nil {
		return engine.ImageAccessUnknown
	}
	response, err := client.CheckImageAccess(ctx, &agentapi.CheckImageAccessRequest{Reference: ref})
	if err != nil {
		return engine.ImageAccessUnknown
	}
	switch response.GetAccess() {
	case agentapi.ImageAccess_IMAGE_ACCESS_OPEN:
		return engine.ImageAccessOpen
	case agentapi.ImageAccess_IMAGE_ACCESS_LOGIN_REQUIRED:
		return engine.ImageAccessLoginRequired
	}
	return engine.ImageAccessUnknown
}

// PullImageWithRegistryCredentials pulls with credentials for this pull only.
// They go in this one request and are not kept. The same check the agent makes
// runs first, so credentials for another registry never leave Brine.
func (e *Engine) PullImageWithRegistryCredentials(ctx context.Context, ref string, c engine.RegistryPullCredentials) (io.ReadCloser, error) {
	if !engine.ValidRegistryPull(ref, c) {
		return nil, fmt.Errorf("%w: the credentials are not for this image's registry", cerrdefs.ErrInvalidArgument)
	}
	return e.pull(ctx, &agentapi.PullImageRequest{Reference: ref, Credentials: credentials(c)})
}

// PullImagePlatform pulls one platform of ref. An agent without
// FEATURE_PULL_PLATFORM ignores the platform and pulls the engine's own, so the
// caller asks only one that lists it.
func (e *Engine) PullImagePlatform(ctx context.Context, ref, platform string, c *engine.RegistryPullCredentials) (io.ReadCloser, error) {
	request := &agentapi.PullImageRequest{Reference: ref, Platform: platform}
	if c != nil {
		if !engine.ValidRegistryPull(ref, *c) {
			return nil, fmt.Errorf("%w: the credentials are not for this image's registry", cerrdefs.ErrInvalidArgument)
		}
		request.Credentials = credentials(*c)
	}
	return e.pull(ctx, request)
}

func credentials(c engine.RegistryPullCredentials) *agentapi.RegistryCredentials {
	return &agentapi.RegistryCredentials{Registry: c.Registry, Username: c.Username, Password: c.Password, Saved: c.Saved, Checked: c.Checked}
}

func (e *Engine) pull(ctx context.Context, request *agentapi.PullImageRequest) (io.ReadCloser, error) {
	client, err := e.client()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	stream, err := client.PullImage(ctx, request)
	if err == nil {
		err = opened(stream)
	}
	if err != nil {
		defer cancel()
		return nil, changeError(ctx, err)
	}
	return &reader{cancel: cancel, next: func() ([]byte, error) {
		message, err := stream.Recv()
		if err != nil && err != io.EOF {
			return nil, changeError(ctx, err)
		}
		return message.GetProgress(), err
	}}, nil
}

// opened waits for the agent to have opened the stream, and returns its error
// if it could not. The agent sends headers only once it has.
func opened[T any](stream grpc.ServerStreamingClient[T]) error {
	headers, err := stream.Header()
	if err != nil || headers != nil {
		return err
	}
	// It ended without headers, so this is the reason.
	if _, err = stream.Recv(); err == io.EOF {
		return nil
	}
	return err
}

// reader is a stream's data. Closing it ends the call on the agent.
type reader struct {
	cancel context.CancelFunc
	next   func() ([]byte, error)
	data   []byte
	err    error
}

func (r *reader) Read(p []byte) (int, error) {
	for len(r.data) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		r.data, r.err = r.next()
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func (r *reader) Close() error {
	r.cancel()
	return nil
}

func (e *Engine) ListImages(ctx context.Context) ([]engine.ImageInfo, error) {
	client, err := e.client()
	if err != nil {
		return nil, err
	}
	response, err := client.ListImages(ctx, &agentapi.ListImagesRequest{})
	if err != nil {
		return nil, readError(ctx, err)
	}
	out := make([]engine.ImageInfo, 0, len(response.GetImages()))
	for _, image := range response.GetImages() {
		short := image.GetId()
		if rest, ok := strings.CutPrefix(short, "sha256:"); ok {
			short = rest[:min(12, len(rest))]
		}
		tags := image.GetTags()
		if tags == nil {
			tags = []string{}
		}
		out = append(out, engine.ImageInfo{ID: short, FullID: image.GetId(), Tags: tags, Size: image.GetSizeBytes(), Created: at(image.GetCreatedAt()), Version: image.GetVersion()})
	}
	return out, nil
}

// RemoveImage takes an image ID, whole or shortened as the image list shows it.
// A tag is refused: removing the image it names could remove its other tags.
func (e *Engine) RemoveImage(ctx context.Context, ref string, force bool) error {
	defer engine.Changing()()
	id := ref
	if !fullImageID.MatchString(ref) {
		if !shortImageID.MatchString(ref) {
			return refused(agentapi.ReasonInvalidArgument)
		}
		images, err := e.ListImages(ctx)
		if err != nil {
			return err
		}
		prefix, matches := strings.TrimPrefix(ref, "sha256:"), map[string]bool{}
		for _, image := range images {
			if strings.HasPrefix(strings.TrimPrefix(image.FullID, "sha256:"), prefix) {
				matches[image.FullID] = true
			}
		}
		if len(matches) != 1 {
			return refused(agentapi.ReasonNotFound)
		}
		for match := range matches {
			id = match
		}
	}
	client, err := e.client()
	if err != nil {
		return err
	}
	if _, err := client.RemoveImage(ctx, &agentapi.RemoveImageRequest{Id: id, Force: force}); err != nil {
		return changeError(ctx, err)
	}
	return nil
}

// ReadRestartCounts returns the counts that came with the containers.
func (e *Engine) ReadRestartCounts(_ context.Context, containers []engine.ContainerInfo) map[string]uint64 {
	counts := map[string]uint64{}
	for _, c := range containers {
		if c.RestartCount != nil {
			counts[c.ID] = *c.RestartCount
		}
	}
	return counts
}

// ReadContainerMetrics needs two calls: the reading does not say what state the
// container is in.
func (e *Engine) ReadContainerMetrics(ctx context.Context, id string) (engine.ContainerMetrics, error) {
	var none engine.ContainerMetrics
	info, err := e.InspectContainer(ctx, id)
	if err != nil {
		return none, err
	}
	client, err := e.client()
	if err != nil {
		return none, err
	}
	s, err := client.GetContainerStats(ctx, &agentapi.GetContainerStatsRequest{ContainerId: info.ID})
	if err != nil {
		return none, readError(ctx, err)
	}
	m := engine.ContainerMetrics{
		ID: info.ID, State: info.State, HealthStatus: info.HealthStatus, HealthConfigured: info.HealthConfigured, RestartCount: info.RestartCount,
		SampleAt: at(s.GetSampledAt()), CPUPercent: s.CpuPercent, MemoryUsage: s.MemoryUsageBytes, MemoryLimit: s.MemoryLimitBytes,
		NetworkRX: s.NetworkReceivedBytes, NetworkTX: s.NetworkSentBytes,
	}
	m.SampleAvailable = !m.SampleAt.IsZero() || m.CPUPercent != nil || m.MemoryUsage != nil || m.MemoryLimit != nil || m.NetworkRX != nil || m.NetworkTX != nil
	return m, nil
}

// ReadResourceInventory leaves lists nil, meaning unavailable, when the host
// cannot be asked.
func (e *Engine) ReadResourceInventory(ctx context.Context) engine.ResourceInventory {
	var out engine.ResourceInventory
	client, err := e.client()
	if err != nil {
		return out
	}
	response, err := client.ListResources(ctx, &agentapi.ListResourcesRequest{})
	if err != nil {
		return out
	}
	out.AttachmentsComplete = response.GetAttachmentsComplete()
	if networks := response.GetNetworks(); networks != nil {
		out.Networks = make([]engine.NetworkResource, 0, len(networks.GetItems()))
		for _, n := range networks.GetItems() {
			out.Networks = append(out.Networks, engine.NetworkResource{ID: n.GetId(), Name: n.GetName(), Driver: n.GetDriver(), Scope: n.GetScope(), Subnets: list(n.GetSubnets()), Containers: list(n.GetContainers()), UnusedCandidate: n.UnusedCandidate, MadeByBrine: n.GetMadeByBrine(), Stacks: n.GetStacks(), Fixed: n.GetFixed()})
		}
	}
	if volumes := response.GetVolumes(); volumes != nil {
		out.Volumes = make([]engine.VolumeResource, 0, len(volumes.GetItems()))
		out.StacksReported = volumes.GetStacksReported()
		for _, v := range volumes.GetItems() {
			out.Volumes = append(out.Volumes, engine.VolumeResource{Name: v.GetName(), Driver: v.GetDriver(), Scope: v.GetScope(), Containers: list(v.GetContainers()), UnusedCandidate: v.UnusedCandidate, Stack: v.GetStack()})
		}
	}
	return out
}

// list is never nil, as the local engine's lists are not.
func list(items []string) []string { return append([]string{}, items...) }

// ErrResultUnknown means a change was asked for and may or may not have
// happened. Look at the host before trying again; nothing here retries.
var ErrResultUnknown = errors.New("the result is unknown")
