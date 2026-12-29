package agenthost

import (
	"context"
	"errors"
	"io"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
)

const (
	maxLogTail = 10000
	logChunk   = 32 << 10
)

func (s *Service) ListContainers(ctx context.Context, _ *agentapi.ListContainersRequest) (*agentapi.ListContainersResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	id, err := s.identify(ctx)
	if err != nil {
		return nil, err
	}
	observed := timestamppb.Now()
	containers, err := s.Engine.ListContainers(ctx)
	if err != nil {
		return nil, engineError(err)
	}
	engine.AttachRestartCounts(ctx, s.Engine, containers)
	out := &agentapi.ListContainersResponse{ObservedAt: observed, EngineId: id}
	for _, c := range containers {
		out.Containers = append(out.Containers, s.ownMarked(containerMessage(c)))
	}
	return fit(out)
}

// ownMarked says of the agent's own container that it is, so that Brine does not
// offer what the agent refuses.
func (s *Service) ownMarked(c *agentapi.Container) *agentapi.Container {
	c.Self = s.Self != "" && c.Id == s.Self
	return c
}

func containerMessage(c engine.ContainerInfo) *agentapi.Container {
	return &agentapi.Container{
		Id: c.ID, Name: c.Name, Image: c.Image, State: c.State, Status: c.Status,
		Ports: c.Ports, Labels: c.Labels, Stack: c.Stack,
		HealthStatus: c.HealthStatus, HealthConfigured: c.HealthConfigured,
		RestartCount: c.RestartCount, CreatedAt: timestamp(c.Created), HoldsStorage: c.HoldsStorage,
		ImageId: c.ImageID, ImageMounts: c.ImageMounts, Killed: c.Killed, MemoryLimit: c.MemoryLimit, NetworkOf: c.NetworkOf, CutOff: c.CutOff,
		WritesStorage: c.WritesStorage,
	}
}

func (s *Service) InspectContainer(ctx context.Context, request *agentapi.InspectContainerRequest) (*agentapi.InspectContainerResponse, error) {
	if err := checkContainerID(request.GetId()); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	observed := timestamppb.Now()
	detail, err := s.Engine.ReadContainerDetail(ctx, request.GetId())
	if err != nil {
		return nil, engineError(err)
	}
	info := detail.ContainerInfo
	restarts := []engine.ContainerInfo{info}
	engine.AttachRestartCounts(ctx, s.Engine, restarts)
	out := &agentapi.InspectContainerResponse{
		ObservedAt: observed, Container: s.ownMarked(containerMessage(restarts[0])), ImageId: detail.ImageID,
		Command: detail.Command, EnvironmentNames: detail.EnvironmentNames,
	}
	if info.Networks != nil {
		out.Networks = &agentapi.NetworkAttachments{}
		for _, n := range info.Networks {
			out.Networks.Items = append(out.Networks.Items, &agentapi.NetworkAttachment{Name: n.Name, Ipv4: n.IPv4, Ipv6: n.IPv6})
		}
	}
	if info.Mounts != nil {
		out.Mounts = &agentapi.MountAttachments{}
		for _, m := range info.Mounts {
			out.Mounts.Items = append(out.Mounts.Items, &agentapi.MountAttachment{Destination: m.Destination, Type: m.Type, Volume: m.Volume, Writable: m.Writable})
		}
	}
	return fit(out)
}

func (s *Service) StreamContainerLogs(request *agentapi.StreamContainerLogsRequest, stream grpc.ServerStreamingServer[agentapi.StreamContainerLogsResponse]) error {
	if err := checkContainerID(request.GetContainerId()); err != nil {
		return err
	}
	timed := request.GetTimestamps() || request.GetSince() != nil || request.GetUntil() != nil
	if tail := request.GetTail(); tail == 0 && request.GetSince() == nil || tail > maxLogTail {
		return agentapi.NewError(agentapi.ReasonInvalidArgument, "tail must be from 1 to 10000")
	}
	release, ok := s.logStreams.take(maxLogStreams)
	if !ok {
		return agentapi.NewError(agentapi.ReasonBusy, "too many log streams are open")
	}
	defer release()
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	var logs io.ReadCloser
	var err error
	if reader, ok := engine.As[engine.TimedLogReader](s.Engine); timed && ok {
		o := engine.LogOptions{Follow: request.GetFollow(), Tail: int(request.GetTail())}
		if t := request.GetSince(); t != nil {
			o.Since = t.AsTime()
		}
		if t := request.GetUntil(); t != nil {
			o.Until = t.AsTime()
		}
		logs, err = reader.ReadTimedLogs(ctx, request.GetContainerId(), o)
	} else if timed {
		return agentapi.NewError(agentapi.ReasonUnsupported, "this engine gives no times with its logs")
	} else {
		logs, err = s.Engine.ContainerLogs(ctx, request.GetContainerId(), request.GetFollow(), int(request.GetTail()))
	}
	if err != nil {
		return engineError(err)
	}
	defer logs.Close()
	// Brine waits for these to know the logs opened, even a quiet follow.
	if err := stream.SendHeader(nil); err != nil {
		return err
	}
	buffer := make([]byte, logChunk)
	for {
		n, err := logs.Read(buffer)
		if n > 0 {
			if err := stream.Send(&agentapi.StreamContainerLogsResponse{Data: append([]byte(nil), buffer[:n]...)}); err != nil {
				return err
			}
		}
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return engineError(err)
		}
	}
}

func (s *Service) GetContainerStats(ctx context.Context, request *agentapi.GetContainerStatsRequest) (*agentapi.GetContainerStatsResponse, error) {
	if err := checkContainerID(request.GetContainerId()); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	m, err := s.Engine.ReadContainerMetrics(ctx, request.GetContainerId())
	if err != nil {
		// Tells a missing container from a silent engine, which the reading
		// cannot.
		if _, err := s.Engine.InspectContainer(ctx, request.GetContainerId()); err != nil {
			return nil, engineError(err)
		}
		return nil, agentapi.NewError(agentapi.ReasonEngineUnavailable, "container readings are unavailable")
	}
	// A container that is not running has no sample, and everything stays unset.
	out := &agentapi.GetContainerStatsResponse{
		CpuPercent: m.CPUPercent, MemoryUsageBytes: m.MemoryUsage, MemoryLimitBytes: m.MemoryLimit,
		NetworkReceivedBytes: m.NetworkRX, NetworkSentBytes: m.NetworkTX,
	}
	if m.SampleAvailable {
		out.SampledAt = timestamp(m.SampleAt)
	}
	return out, nil
}

// ChangeContainerState starts and restarts only containers that Dill does not
// manage: those need their stack's checks. Stopping is always allowed.
func (s *Service) ChangeContainerState(ctx context.Context, request *agentapi.ChangeContainerStateRequest) (*agentapi.ChangeContainerStateResponse, error) {
	id := request.GetContainerId()
	if err := checkContainerID(id); err != nil {
		return nil, err
	}
	guard := &engine.LifecycleGuard{Engine: s.Engine}
	var change func(context.Context, string) error
	switch request.GetChange() {
	case agentapi.ContainerChange_CONTAINER_CHANGE_START:
		change = guard.StartContainer
	case agentapi.ContainerChange_CONTAINER_CHANGE_STOP:
		change = s.Engine.StopContainer
	case agentapi.ContainerChange_CONTAINER_CHANGE_RESTART:
		change = guard.RestartContainer
	default:
		return nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "unknown change")
	}
	// Stopping or restarting the agent would cut this host off from Brine.
	if id == s.Self && request.GetChange() != agentapi.ContainerChange_CONTAINER_CHANGE_START {
		return nil, agentapi.NewError(agentapi.ReasonUnsupported, "this is the Brine agent itself; stop or restart it on the host")
	}
	if _, running := s.changing.LoadOrStore(id, struct{}{}); running {
		return nil, agentapi.NewError(agentapi.ReasonBusy, "this container is already being changed")
	}
	defer s.changing.Delete(id)
	// Once asked for, a change is not abandoned because Brine went away.
	ctx = context.WithoutCancel(ctx)
	inspecting, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	// Nothing has been sent yet, so this failure has a definite reason.
	info, err := s.Engine.InspectContainer(inspecting, id)
	if err != nil {
		return nil, engineError(err)
	}
	ctx, cancel = context.WithTimeout(ctx, changeTimeout+info.StopGrace)
	defer cancel()
	switch err := change(ctx, id); {
	case err == nil:
		return &agentapi.ChangeContainerStateResponse{}, nil
	case errors.Is(err, engine.ErrCheckedUpRequired):
		return nil, agentapi.NewError(agentapi.ReasonUnsupported, "Dill manages this container; deploy its stack instead")
	default:
		return nil, changeError(err)
	}
}

// changeError is for a request the engine may already have acted on, so only
// an answer that rules that out gets a narrower reason than INTERNAL.
func changeError(err error) error {
	reason := agentapi.ReasonOf(engineError(err))
	if reason != agentapi.ReasonNotFound && reason != agentapi.ReasonBusy {
		reason = agentapi.ReasonInternal
	}
	return agentapi.NewError(reason, "the engine did not confirm the change")
}
