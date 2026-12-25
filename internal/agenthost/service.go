// Package agenthost is what a Brine agent does on its host.
package agenthost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/docker/docker/client"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/composeproject"
	"github.com/umayr/brine/internal/engine"
)

const (
	// describeTimeout is under the 10s Brine waits for Describe, so a hung engine
	// is reported as unavailable instead of as no answer at all, and no more
	// than that under it: a busy Podman is slow to describe itself.
	describeTimeout = 7 * time.Second
	readTimeout     = 30 * time.Second
	changeTimeout   = 2 * time.Minute

	// A stack's page follows up to 30 containers, and saving a span reads as
	// many at once beside them.
	maxLogStreams    = 64
	maxMetricStreams = 16
	maxPulls         = 3
)

// Engine is what the agent needs from the host's container engine.
type Engine interface {
	engine.Engine
	engine.ContainerMetricsReader
	engine.ResourceInventoryReader
	engine.RestartCountReader
	engine.RegistryCredentialPuller
	ReadHostDetails(context.Context) (engine.HostDetails, error)
	ReadContainerDetail(context.Context, string) (engine.ContainerDetail, error)
	ReadPodmanStorage(context.Context) (graphRoot string, uid uint32, err error)
	ReadComposeProjects(context.Context, []string) ([]composeproject.Input, error)
}

// Service answers Brine's calls. Calls it does not implement fail as
// unsupported. What each call needs from Brine is enforced by the link, before
// it gets here.
type Service struct {
	agentapi.UnimplementedHostServiceServer
	// Version is the agent's own version and DillVersion that of the Dill
	// host package it deploys with, empty if unknown.
	Version, DillVersion string
	// Access returns what the host allows now.
	Access func() agentapi.Access
	// Engine is the container engine of this kind. It may be unreachable at
	// any time.
	Engine Engine
	Kind   agentapi.EngineKind
	// AllowConsole is the operator's permission, given on the host with
	// brine agent --allow-console, to open a shell in this host's containers.
	AllowConsole bool
	// Self is the ID of the agent's own container, or "" if unknown.
	Self string
	// OwnDataFolder is that of Brine's own agent: what it deploys from is in
	// Brine's data folder, so it refuses when the engine does not see it there.
	OwnDataFolder bool
	// Logf, if set, is told of what the agent decides that an operator should know.
	Logf func(format string, args ...any)
	// memoryTotal is the engine's last answer for its host's memory.
	memoryTotal atomic.Int64

	logStreams, metricStreams, pulls, consoles counter
	limits                                     consoleLimits
	changing                                   sync.Map // container ID while a change runs
	storageChecks                              sync.Map // stack while its storage is checked
	metrics                                    metricsHub
	deploying                                  deployState

	// imageUse is shared by pulls and held alone by a removal. imagesChangedAt
	// is when the last pull or deploy here began or ended, in the host's time.
	imageUse        sync.RWMutex
	imagesChangedAt atomic.Int64
	diskMu          sync.Mutex
	diskRead        *diskRead
	// networks is held while one is made or removed, so that what was checked
	// still holds.
	networks sync.Mutex
}

// counter limits how many of one long call run at once.
type counter struct {
	mu sync.Mutex
	n  int
}

func (c *counter) take(limit int) (release func(), ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.n >= limit {
		return nil, false
	}
	c.n++
	return func() {
		c.mu.Lock()
		c.n--
		c.mu.Unlock()
	}, true
}

func (s *Service) Describe(ctx context.Context, _ *agentapi.DescribeRequest) (*agentapi.DescribeResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, describeTimeout)
	defer cancel()
	out := &agentapi.DescribeResponse{
		AgentVersion: s.Version,
		DillVersion:  s.DillVersion,
		Access:       s.Access(),
		Features: []agentapi.Feature{
			agentapi.Feature_FEATURE_HOST_METRICS,
			agentapi.Feature_FEATURE_CONTAINER_STATS,
			agentapi.Feature_FEATURE_RESOURCES,
			agentapi.Feature_FEATURE_REGISTRY_CREDENTIALS,
		},
		Host: &agentapi.HostInfo{},
	}
	if _, ok := s.consoleOffered(); ok && out.Access == agentapi.Access_ACCESS_DEPLOY {
		// Its consoles are engine execs, which can be resized.
		out.Features = append(out.Features, agentapi.Feature_FEATURE_CONSOLE, agentapi.Feature_FEATURE_CONSOLE_RESIZE)
	}
	if s.Engine == nil {
		return out, nil
	}
	if s.Kind == agentapi.EngineKind_ENGINE_KIND_PODMAN {
		out.Features = append(out.Features, agentapi.Feature_FEATURE_PODMAN_STATS)
	}
	if engine.Offers[engine.TimedLogReader](s.Engine) {
		out.Features = append(out.Features, agentapi.Feature_FEATURE_LOG_TIMES)
	}
	if engine.Offers[engine.PlatformPuller](s.Engine) {
		out.Features = append(out.Features, agentapi.Feature_FEATURE_PULL_PLATFORM)
	}
	details, err := s.hostDetails(ctx)
	if err != nil {
		return out, nil
	}
	out.Host.Hostname, out.Host.OperatingSystem, out.Host.Architecture = details.Hostname, details.OperatingSystem, details.Architecture
	if s.Kind == agentapi.EngineKind_ENGINE_KIND_PODMAN && details.OperatingSystem != "" && details.OSVersion != "" {
		out.Host.OperatingSystem += " " + details.OSVersion
	}
	if details.CPUCount > 0 {
		out.Host.CpuCount = proto.Uint32(uint32(details.CPUCount))
	}
	if details.MemoryTotal > 0 {
		out.Host.MemoryTotalBytes = proto.Uint64(uint64(details.MemoryTotal))
	}
	if id, err := s.engineID(ctx, details); err == nil && id != "" {
		out.Engine = &agentapi.EngineInfo{Kind: s.Kind, Version: details.Version, Id: id, Rootless: details.Rootless}
	}
	if out.Access == agentapi.Access_ACCESS_DEPLOY && engine.Offers[engine.ImageOriginReader](s.Engine) {
		out.Features = append(out.Features, agentapi.Feature_FEATURE_IMAGE_UPDATES, agentapi.Feature_FEATURE_IMAGE_VERSIONS)
	}
	if _, ok := s.Engine.(engine.NetworkManager); ok {
		out.Features = append(out.Features, agentapi.Feature_FEATURE_NETWORKS)
	}
	if engine.Offers[engine.DiskUsageReader](s.Engine) {
		out.Features = append(out.Features, agentapi.Feature_FEATURE_DISK_USAGE)
	}
	if out.Access == agentapi.Access_ACCESS_DEPLOY {
		out.Features = append(out.Features, agentapi.Feature_FEATURE_SAVED_LOGINS)
		if !details.RegistryMirrors {
			out.Features = append(out.Features, agentapi.Feature_FEATURE_SAVED_HUB_LOGIN)
		}
		out.Features = append(out.Features, agentapi.Feature_FEATURE_DESCRIBE_PROJECT, agentapi.Feature_FEATURE_DESCRIBE_PROJECTS)
	}
	s.describeDeploy(ctx, out)
	return out, nil
}

// hostDetails asks the engine about its host, remembering the memory figure.
func (s *Service) hostDetails(ctx context.Context) (engine.HostDetails, error) {
	details, err := s.Engine.ReadHostDetails(ctx)
	if err == nil {
		s.memoryTotal.Store(details.MemoryTotal)
	}
	return details, err
}

// engineID names the engine installation that answered, or "" if it cannot.
func (s *Service) engineID(ctx context.Context, details engine.HostDetails) (string, error) {
	if s.Kind != agentapi.EngineKind_ENGINE_KIND_PODMAN {
		return engineIdentity(s.Kind, details.ID, "", 0), nil
	}
	graphRoot, uid, err := s.Engine.ReadPodmanStorage(ctx)
	if err != nil {
		return "", err
	}
	return engineIdentity(s.Kind, "", graphRoot, uid), nil
}

// engineIdentity is the engine_id rule shared with Dill's host package. Podman
// reports a random daemon ID on every call, so its ID comes from its storage:
// machines set up alike share one, so it tells the engines of one host apart
// and is never a host's identity. An empty input gives no ID.
func engineIdentity(kind agentapi.EngineKind, daemonID, graphRoot string, uid uint32) string {
	switch {
	case kind == agentapi.EngineKind_ENGINE_KIND_DOCKER && daemonID != "":
		return "docker:" + daemonID
	case kind == agentapi.EngineKind_ENGINE_KIND_PODMAN && graphRoot != "":
		sum := sha256.Sum256([]byte("dill.podman-engine/1\x00" + graphRoot + "\x00" + strconv.FormatUint(uint64(uid), 10)))
		return "podman:" + hex.EncodeToString(sum[:])
	}
	return ""
}

// identify returns the ID of the engine answering now.
func (s *Service) identify(ctx context.Context) (string, error) {
	details, err := s.hostDetails(ctx)
	if err != nil {
		return "", engineError(err)
	}
	id, err := s.engineID(ctx, details)
	if err != nil || id == "" {
		return "", agentapi.NewError(agentapi.ReasonEngineUnavailable, "the container engine could not be identified")
	}
	return id, nil
}

// engineError turns a failed read into a fixed reason. The engine's own text
// is dropped: it can quote configuration.
func engineError(err error) error {
	switch {
	case cerrdefs.IsNotFound(err):
		return agentapi.NewError(agentapi.ReasonNotFound, "not found on this host")
	case client.IsErrConnectionFailed(err), errors.Is(err, context.DeadlineExceeded), errors.Is(err, io.ErrUnexpectedEOF), cerrdefs.IsUnavailable(err):
		return agentapi.NewError(agentapi.ReasonEngineUnavailable, "the container engine is not answering")
	case cerrdefs.IsConflict(err):
		return agentapi.NewError(agentapi.ReasonBusy, "the engine reports a conflict")
	default:
		return agentapi.NewError(agentapi.ReasonInternal, "the agent could not complete this")
	}
}

var containerIDPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func checkContainerID(id string) error {
	if !containerIDPattern.MatchString(id) {
		return agentapi.NewError(agentapi.ReasonInvalidArgument, "a full container ID is required")
	}
	return nil
}

// fit refuses an answer too large to send.
func fit[T proto.Message](message T) (T, error) {
	if size := proto.Size(message); size > agentapi.MaxMessageBytes {
		var none T
		return none, agentapi.NewError(agentapi.ReasonLimitExceeded, fmt.Sprintf("the answer is %d bytes, over the limit", size))
	}
	return message, nil
}

func timestamp(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}
