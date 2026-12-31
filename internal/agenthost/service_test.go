package agenthost

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/enginefake"
	"github.com/umayr/brine/internal/testutil"
)

var (
	containerID = enginefake.ContainerID
	managedID   = enginefake.ManagedID
	imageID     = enginefake.ImageID
)

const planted = enginefake.Planted

// connect serves a Service on the fake engine over a real gRPC connection.
func connect(t *testing.T, adjust ...func(*Service)) (agentapi.HostServiceClient, *enginefake.Engine, *Service) {
	t.Helper()
	fake := enginefake.New()
	api := httptest.NewServer(fake)
	t.Cleanup(api.Close)
	eng, err := engine.NewDockerEngineWithHost("tcp://" + strings.TrimPrefix(api.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { eng.Close() })
	service := &Service{Version: "v1", DillVersion: "v0.25.0", Engine: eng, Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER, Access: func() agentapi.Access { return agentapi.Access_ACCESS_DEPLOY }}
	for _, f := range adjust {
		f(service)
	}
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer(grpc.MaxSendMsgSize(agentapi.MaxMessageBytes))
	agentapi.RegisterHostServiceServer(server, service)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	connection, err := grpc.NewClient("passthrough:engine",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(agentapi.MaxMessageBytes)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { connection.Close() })
	return agentapi.NewHostServiceClient(connection), fake, service
}

// clean fails if anything sent to Brine carries the planted value.
func clean(t *testing.T, message proto.Message, err error) {
	t.Helper()
	if err != nil && strings.Contains(err.Error(), planted) {
		t.Fatalf("error carries engine text: %v", err)
	}
	if message != nil {
		data, _ := protojson.Marshal(message)
		if strings.Contains(string(data), planted) {
			t.Fatalf("answer carries an environment value: %s", data)
		}
	}
}

func wantReason(t *testing.T, err error, reason agentapi.Reason) {
	t.Helper()
	if agentapi.ReasonOf(err) != reason {
		t.Fatalf("reason %q, want %q: %v", agentapi.ReasonOf(err), reason, err)
	}
	clean(t, nil, err)
}

func TestEngineDownAndBack(t *testing.T) {
	t.Parallel()
	c, fake, _ := connect(t)
	ctx := t.Context()
	fake.Set(func(f *enginefake.Engine) { f.Down = true })
	described, err := c.Describe(ctx, &agentapi.DescribeRequest{})
	if err != nil || described.GetEngine() != nil || described.GetHost().GetHostname() != "" || described.GetHost().CpuCount != nil {
		t.Fatalf("down: %v %v", described, err)
	}
	if described.GetAccess() != agentapi.Access_ACCESS_DEPLOY || described.GetAgentVersion() != "v1" {
		t.Fatalf("down: %v", described)
	}
	_, err = c.ListContainers(ctx, &agentapi.ListContainersRequest{})
	wantReason(t, err, agentapi.ReasonEngineUnavailable)
	_, err = c.InspectContainer(ctx, &agentapi.InspectContainerRequest{Id: containerID})
	wantReason(t, err, agentapi.ReasonEngineUnavailable)
	_, err = c.ListImages(ctx, &agentapi.ListImagesRequest{})
	wantReason(t, err, agentapi.ReasonEngineUnavailable)
	_, err = c.ListResources(ctx, &agentapi.ListResourcesRequest{})
	wantReason(t, err, agentapi.ReasonEngineUnavailable)
	_, err = c.ChangeContainerState(ctx, &agentapi.ChangeContainerStateRequest{ContainerId: containerID, Change: agentapi.ContainerChange_CONTAINER_CHANGE_STOP})
	wantReason(t, err, agentapi.ReasonEngineUnavailable)

	fake.Set(func(f *enginefake.Engine) { f.Down = false })
	described, err = c.Describe(ctx, &agentapi.DescribeRequest{})
	if err != nil || described.GetEngine().GetId() != "docker:ENGINE-ONE" || described.GetEngine().GetVersion() != "29.0.0" ||
		described.GetHost().GetHostname() != "nas" || described.GetHost().GetOperatingSystem() != "Debian 13" || described.GetHost().GetCpuCount() != 4 {
		t.Fatalf("back: %v %v", described, err)
	}
	listed, err := c.ListContainers(ctx, &agentapi.ListContainersRequest{})
	if err != nil || len(listed.Containers) != 1 || listed.EngineId != "docker:ENGINE-ONE" || listed.Containers[0].GetRestartCount() != 3 ||
		listed.Containers[0].GetCreatedAt().GetSeconds() != 1700000000 || listed.Containers[0].HealthStatus != nil {
		t.Fatalf("listed: %v %v", listed, err)
	}
}

// An engine that is too old is not used: Describe says why, with both versions,
// and so does every other answer.
func TestAnOldEngineIsRefused(t *testing.T) {
	t.Parallel()
	c, fake, _ := connect(t)
	fake.Set(func(f *enginefake.Engine) { f.API = "1.44" })
	described, err := c.Describe(t.Context(), &agentapi.DescribeRequest{})
	engine := described.GetEngine()
	const why = "This Docker (API 1.44) is too old: Docker 26 (API 1.45) or newer is needed"
	if err != nil || engine.GetRefused() != why || engine.GetId() != "" || engine.GetKind() != agentapi.EngineKind_ENGINE_KIND_DOCKER {
		t.Fatalf("described: %v %v", described, err)
	}
	_, err = c.ChangeContainerState(t.Context(), &agentapi.ChangeContainerStateRequest{ContainerId: containerID, Change: agentapi.ContainerChange_CONTAINER_CHANGE_STOP})
	wantReason(t, err, agentapi.ReasonEngineUnavailable)
	if !strings.Contains(err.Error(), why) {
		t.Fatalf("a stop: %v", err)
	}
	fake.Set(func(f *enginefake.Engine) {
		if len(f.Changes) != 0 {
			t.Errorf("sent to the engine: %v", f.Changes)
		}
		f.API = ""
	})
	if described, err = c.Describe(t.Context(), &agentapi.DescribeRequest{}); err != nil || described.GetEngine().GetId() == "" || described.GetEngine().GetRefused() != "" {
		t.Fatalf("upgraded: %v %v", described, err)
	}
}

// Brine gives up on Describe after 10 seconds, so a hung engine must not take
// that long to be reported.
func TestHungEngineIsStillDescribed(t *testing.T) {
	t.Parallel()
	c, fake, _ := connect(t)
	fake.Set(func(f *enginefake.Engine) { f.Hung = true })
	ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
	defer cancel()
	described, err := c.Describe(ctx, &agentapi.DescribeRequest{})
	if err != nil || described.GetEngine() != nil {
		t.Fatal(described, err)
	}
}

func TestReplacedEngineHasANewID(t *testing.T) {
	t.Parallel()
	c, fake, _ := connect(t)
	first, err := c.ListContainers(t.Context(), &agentapi.ListContainersRequest{})
	if err != nil {
		t.Fatal(err)
	}
	fake.Set(func(f *enginefake.Engine) { f.ID = "ENGINE-TWO" })
	second, err := c.ListContainers(t.Context(), &agentapi.ListContainersRequest{})
	if err != nil || first.EngineId == second.EngineId || second.EngineId != "docker:ENGINE-TWO" {
		t.Fatal(first.EngineId, second.GetEngineId(), err)
	}
	// An engine that reports no ID is unavailable, never given a made-up one.
	fake.Set(func(f *enginefake.Engine) { f.ID = "" })
	_, err = c.ListContainers(t.Context(), &agentapi.ListContainersRequest{})
	wantReason(t, err, agentapi.ReasonEngineUnavailable)
}

// The file is Dill's host/testdata/engine_identity.json: both sides follow one
// rule for engine_id.
func TestEngineIdentityGoldenValues(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/engine_identity.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name, Kind, DaemonID, GraphRoot, Want string
		RootlessUID                           uint32 `json:"rootlessUid"`
	}
	if err := json.Unmarshal(data, &cases); err != nil || len(cases) == 0 {
		t.Fatal(err)
	}
	kinds := map[string]agentapi.EngineKind{"docker": agentapi.EngineKind_ENGINE_KIND_DOCKER, "podman": agentapi.EngineKind_ENGINE_KIND_PODMAN}
	for _, c := range cases {
		if got := engineIdentity(kinds[c.Kind], c.DaemonID, c.GraphRoot, c.RootlessUID); got != c.Want {
			t.Errorf("%s: %q, want %q", c.Name, got, c.Want)
		}
	}
	for kind := range map[agentapi.EngineKind]bool{kinds["docker"]: true, kinds["podman"]: true} {
		if engineIdentity(kind, "", "", 0) != "" {
			t.Error("an ID was made from empty values")
		}
	}
}

// Podman's own API gives the user; its Docker-compatible ID is random and unused.
func TestPodmanEngineID(t *testing.T) {
	t.Parallel()
	c, fake, _ := connect(t, func(s *Service) { s.Kind = agentapi.EngineKind_ENGINE_KIND_PODMAN })
	id := func(rootless bool, uid uint32) string {
		fake.Set(func(f *enginefake.Engine) { f.Rootless, f.UID, f.ID = rootless, uid, "random-"+time.Now().String() })
		described, err := c.Describe(t.Context(), &agentapi.DescribeRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return described.GetEngine().GetId()
	}
	// Podman leaves the version out of the distribution's name.
	if described, err := c.Describe(t.Context(), &agentapi.DescribeRequest{}); err != nil || described.GetHost().GetOperatingSystem() != "Debian 13 13" {
		t.Fatal(described, err)
	}
	root := "/var/lib/containers/storage"
	if got, want := id(false, 1000), engineIdentity(agentapi.EngineKind_ENGINE_KIND_PODMAN, "", root, 0); got != want {
		t.Fatal("rootful", got, want)
	}
	if got, want := id(true, 1000), engineIdentity(agentapi.EngineKind_ENGINE_KIND_PODMAN, "", root, 1000); got != want {
		t.Fatal("rootless", got, want)
	}
	// Without its user a rootless engine is unavailable, never taken as uid 0.
	fake.Set(func(f *enginefake.Engine) { f.NoUser = true })
	if got := id(true, 1000); got != "" {
		t.Fatal("guessed a user", got)
	}
	_, err := c.ListContainers(t.Context(), &agentapi.ListContainersRequest{})
	wantReason(t, err, agentapi.ReasonEngineUnavailable)
}

func TestEnvironmentValuesAreNeverSent(t *testing.T) {
	t.Parallel()
	c, _, _ := connect(t)
	inspected, err := c.InspectContainer(t.Context(), &agentapi.InspectContainerRequest{Id: containerID})
	if err != nil {
		t.Fatal(err)
	}
	clean(t, inspected, nil)
	if strings.Join(inspected.EnvironmentNames, ",") != "A,BARE,TOKEN" || inspected.ImageId != imageID ||
		strings.Join(inspected.Command, " ") != "nginx -g daemon off;" || inspected.Networks == nil || inspected.Mounts == nil {
		t.Fatalf("inspected: %v", inspected)
	}
	_, err = c.InspectContainer(t.Context(), &agentapi.InspectContainerRequest{Id: strings.Repeat("d", 64)})
	wantReason(t, err, agentapi.ReasonNotFound)
	_, err = c.InspectContainer(t.Context(), &agentapi.InspectContainerRequest{Id: "web"})
	wantReason(t, err, agentapi.ReasonInvalidArgument)
}

func TestStatsResourcesAndImages(t *testing.T) {
	t.Parallel()
	c, _, _ := connect(t)
	stats, err := c.GetContainerStats(t.Context(), &agentapi.GetContainerStatsRequest{ContainerId: containerID})
	if err != nil || stats.GetCpuPercent() != 40 || stats.GetMemoryUsageBytes() != 1024 || stats.GetNetworkSentBytes() != 7 || stats.SampledAt == nil {
		t.Fatalf("stats: %v %v", stats, err)
	}
	resources, err := c.ListResources(t.Context(), &agentapi.ListResourcesRequest{})
	if err != nil || len(resources.GetNetworks().GetItems()) != 1 || resources.Volumes != nil {
		t.Fatalf("an unreadable volume list must stay unset: %v %v", resources, err)
	}
	clean(t, resources, nil)
	images, err := c.ListImages(t.Context(), &agentapi.ListImagesRequest{})
	if err != nil || images.Images[0].Id != imageID || len(images.Images[0].Tags) != 1 {
		t.Fatalf("images: %v %v", images, err)
	}
	_, err = c.RemoveImage(t.Context(), &agentapi.RemoveImageRequest{Id: imageID})
	wantReason(t, err, agentapi.ReasonBusy)
	_, err = c.RemoveImage(t.Context(), &agentapi.RemoveImageRequest{Id: "nginx"})
	wantReason(t, err, agentapi.ReasonInvalidArgument)
}

func TestLimits(t *testing.T) {
	t.Parallel()
	c, fake, service := connect(t)
	for _, tail := range []uint32{0, maxLogTail + 1} {
		stream, err := c.StreamContainerLogs(t.Context(), &agentapi.StreamContainerLogsRequest{ContainerId: containerID, Tail: tail})
		if err != nil {
			t.Fatal(err)
		}
		_, err = stream.Recv()
		wantReason(t, err, agentapi.ReasonInvalidArgument)
	}
	// Each image carries over 160 bytes, so this is past the message limit.
	fake.Set(func(f *enginefake.Engine) { f.Images = agentapi.MaxMessageBytes / 160 })
	_, err := c.ListImages(t.Context(), &agentapi.ListImagesRequest{})
	wantReason(t, err, agentapi.ReasonLimitExceeded)
	for range maxLogStreams {
		service.logStreams.take(maxLogStreams)
	}
	stream, err := c.StreamContainerLogs(t.Context(), &agentapi.StreamContainerLogsRequest{ContainerId: containerID, Tail: 1})
	if err != nil {
		t.Fatal(err)
	}
	_, err = stream.Recv()
	wantReason(t, err, agentapi.ReasonBusy)
}

func TestCancelledLogStreamStops(t *testing.T) {
	t.Parallel()
	c, fake, service := connect(t)
	ctx, cancel := context.WithCancel(t.Context())
	stream, err := c.StreamContainerLogs(ctx, &agentapi.StreamContainerLogsRequest{ContainerId: containerID, Tail: 10, Follow: true})
	if err != nil {
		t.Fatal(err)
	}
	if first, err := stream.Recv(); err != nil || string(first.Data) != "hello\n" {
		t.Fatal(first, err)
	}
	cancel()
	select {
	case <-fake.Following:
	case <-time.After(5 * time.Second):
		t.Fatal("the engine's log stream was not closed")
	}
	testutil.Eventually(t, "the stream ends", func() bool {
		service.logStreams.mu.Lock()
		defer service.logStreams.mu.Unlock()
		return service.logStreams.n == 0
	})
}

func TestHostMetricsAreSharedAndStopWithTheLastStream(t *testing.T) {
	t.Parallel()
	proc := t.TempDir()
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(proc, name), []byte(text), 0o600); err != nil {
			t.Error(err)
		}
	}
	stat := func(busy, idle string) {
		write("stat", "cpu  "+busy+" 0 0 "+idle+" 0 0 0 0 5 5\ncpu0 1 0 0 1\ncpu1 1 0 0 1\nintr 1\n")
	}
	stat("100", "100")
	write("meminfo", "MemTotal:       8388608 kB\nMemAvailable:    1024 kB\n")
	write("loadavg", "1.00 0.5 0.2 1/100 4\n")
	c, fake, service := connect(t, func(s *Service) {
		s.metrics.procRoot, s.metrics.minInterval = proc, 20*time.Millisecond
		s.metrics.diskPath = func(string) string { return proc }
	})
	running := func() bool {
		service.metrics.mu.Lock()
		defer service.metrics.mu.Unlock()
		return service.metrics.stop != nil
	}
	if running() {
		t.Fatal("sampling with nobody watching")
	}
	open := func() (grpc.ServerStreamingClient[agentapi.StreamHostMetricsResponse], context.CancelFunc) {
		ctx, cancel := context.WithCancel(t.Context())
		stream, err := c.StreamHostMetrics(ctx, &agentapi.StreamHostMetricsRequest{IntervalSeconds: 1})
		if err != nil {
			t.Fatal(err)
		}
		return stream, cancel
	}
	first, stopFirst := open()
	sample, err := first.Recv()
	if err != nil || sample.CpuUsedRatio != nil || sample.GetMemoryTotalBytes() != 8<<30 || sample.GetMemoryAvailableBytes() != 1024<<10 ||
		sample.GetLoadPerCore() != 0.5 || sample.GetEngineDisk().GetTotalBytes() == 0 || sample.GetEngineId() != "docker:ENGINE-ONE" {
		t.Fatalf("first sample: %v %v", sample, err)
	}
	stat("400", "200")
	second, stopSecond := open()
	if sample, err = second.Recv(); err != nil || sample.CpuUsedRatio != nil {
		t.Fatalf("a new stream starts without a CPU share: %v %v", sample, err)
	}
	// The interval asked for is one second, so this takes that long.
	if sample, err = first.Recv(); err != nil || sample.GetCpuUsedRatio() != 0.75 {
		t.Fatalf("second sample: %v %v", sample, err)
	}
	fake.Set(func(f *enginefake.Engine) { f.Down = true })
	stopFirst()
	for {
		if sample, err = second.Recv(); err != nil {
			t.Fatal(err)
		}
		if sample.EngineId == nil {
			break
		}
	}
	if sample.MemoryTotalBytes == nil {
		t.Fatal("host readings lost with the engine")
	}
	stopSecond()
	testutil.Eventually(t, "the stream ends", func() bool { return !running() })
}

func TestStartAndRestartLeaveDillContainersAlone(t *testing.T) {
	t.Parallel()
	c, fake, service := connect(t)
	change := func(id string, what agentapi.ContainerChange) error {
		_, err := c.ChangeContainerState(t.Context(), &agentapi.ChangeContainerStateRequest{ContainerId: id, Change: what})
		return err
	}
	for _, what := range []agentapi.ContainerChange{agentapi.ContainerChange_CONTAINER_CHANGE_START, agentapi.ContainerChange_CONTAINER_CHANGE_RESTART} {
		wantReason(t, change(managedID, what), agentapi.ReasonUnsupported)
	}
	if len(fake.Changes) != 0 {
		t.Fatal("changed a Dill container", fake.Changes)
	}
	for _, step := range []struct {
		id   string
		what agentapi.ContainerChange
	}{
		{managedID, agentapi.ContainerChange_CONTAINER_CHANGE_STOP},
		{containerID, agentapi.ContainerChange_CONTAINER_CHANGE_START},
		{containerID, agentapi.ContainerChange_CONTAINER_CHANGE_RESTART},
	} {
		if err := change(step.id, step.what); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(fake.Changes, ",") != "stop,start,restart" {
		t.Fatal(fake.Changes)
	}
	wantReason(t, change(containerID, 0), agentapi.ReasonInvalidArgument)
	service.changing.Store(containerID, struct{}{})
	wantReason(t, change(containerID, agentapi.ContainerChange_CONTAINER_CHANGE_STOP), agentapi.ReasonBusy)
}

// slowStop is an engine with one container that may take an hour to stop.
type slowStop struct {
	Engine
	until time.Time
}

func (*slowStop) InspectContainer(context.Context, string) (*engine.ContainerInfo, error) {
	return &engine.ContainerInfo{ID: containerID, StopGrace: time.Hour}, nil
}

func (e *slowStop) StopContainer(ctx context.Context, _ string) error {
	e.until, _ = ctx.Deadline()
	return nil
}

func TestAStopIsGivenTheContainersOwnGrace(t *testing.T) {
	t.Parallel()
	fake := &slowStop{}
	_, err := (&Service{Engine: fake}).ChangeContainerState(t.Context(), &agentapi.ChangeContainerStateRequest{ContainerId: containerID, Change: agentapi.ContainerChange_CONTAINER_CHANGE_STOP})
	if err != nil || time.Until(fake.until) < time.Hour {
		t.Fatalf("given %s, %v", time.Until(fake.until), err)
	}
}

func TestPull(t *testing.T) {
	t.Parallel()
	c, fake, _ := connect(t)
	pull := func(request *agentapi.PullImageRequest) (string, error) {
		stream, err := c.PullImage(t.Context(), request)
		if err != nil {
			return "", err
		}
		var progress strings.Builder
		for {
			message, err := stream.Recv()
			if err == io.EOF {
				return progress.String(), nil
			}
			if err != nil {
				return progress.String(), err
			}
			progress.Write(message.Progress)
		}
	}
	progress, err := pull(&agentapi.PullImageRequest{Reference: "nginx:1.27"})
	if err != nil || progress != "{\"status\":\"Pulling\"}\n{\"status\":\"Done\"}\n" {
		t.Fatalf("%q %v", progress, err)
	}
	credentials := &agentapi.RegistryCredentials{Registry: "registry.example.com", Username: "u", Password: planted}
	_, err = pull(&agentapi.PullImageRequest{Reference: "nginx", Credentials: credentials})
	wantReason(t, err, agentapi.ReasonInvalidArgument)
	if progress, err = pull(&agentapi.PullImageRequest{Reference: "registry.example.com/app:1", Credentials: credentials}); err != nil || strings.Contains(progress, planted) {
		t.Fatal(progress, err)
	}
	if auth, _ := base64.URLEncoding.DecodeString(fake.PullAuth); !strings.Contains(string(auth), planted) {
		t.Fatal("credentials did not reach the engine")
	}
	fake.Set(func(f *enginefake.Engine) {
		f.Pull = `{"status":"Pulling"}` + "\n" + `{"errorDetail":{"message":"` + planted + `"},"error":"` + planted + `"}`
	})
	// An error the engine reports in its progress is sent as a fixed error
	// record, with a plain pull and with credentials, and the call still fails.
	for name, request := range map[string]*agentapi.PullImageRequest{
		"plain":       {Reference: "nginx"},
		"credentials": {Reference: "registry.example.com/app:1", Credentials: credentials},
	} {
		progress, err = pull(request)
		wantReason(t, err, agentapi.ReasonInternal)
		if strings.Contains(progress, planted) || !strings.HasSuffix(progress, EnginePullErrorRecord) {
			t.Fatalf("%s: %q", name, progress)
		}
	}
	_, err = pull(&agentapi.PullImageRequest{Reference: "Not A Reference"})
	wantReason(t, err, agentapi.ReasonInvalidArgument)
}

// /proc inside LXC can show the physical machine instead of the host.
func TestHostFiguresThatAreNotTheHostsStayUnset(t *testing.T) {
	t.Parallel()
	proc := t.TempDir()
	for name, text := range map[string]string{"stat": "cpu  1 0 0 1\ncpu0 1 0 0 1\n", "meminfo": "MemTotal: 67108864 kB\nMemAvailable: 1024 kB\n", "loadavg": "1.00 1 1 1/1 1\n"} {
		if err := os.WriteFile(filepath.Join(proc, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c, _, _ := connect(t, func(s *Service) {
		s.metrics.procRoot = proc
		s.metrics.diskPath = func(string) string { return proc }
	})
	stream, err := c.StreamHostMetrics(t.Context(), &agentapi.StreamHostMetricsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	sample, err := stream.Recv()
	if err != nil || sample.CpuUsedRatio != nil || sample.MemoryTotalBytes != nil || sample.MemoryAvailableBytes != nil || sample.LoadPerCore != nil || sample.EngineDisk == nil {
		t.Fatal(sample, err)
	}

	// The cgroup of everything in the LXC has them, for an agent that sees it.
	cgroups := t.TempDir()
	write := func(path, text string) {
		t.Helper()
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(cgroups, "memory.current"), "1000\n")
	write(filepath.Join(cgroups, "memory.stat"), "anon 300\nactive_file 400\ninactive_file 200\nslab_reclaimable 100\n")
	write(filepath.Join(cgroups, "cpu.stat"), "usage_usec 7000\nuser_usec 1\n")
	for own, want := range map[string]bool{"0::/system.slice/docker-1.scope\n": true, "0::/\n": false, "0::/../1\n": false, "4:memory:/docker/1\n0::/\n": false, "": false} {
		write(filepath.Join(proc, "self", "cgroup"), own)
		got := hostSample{at: started.Add(time.Second)}
		got.readCgroup(proc, cgroups, 5000, 2)
		if got.hasCPU != want || want && (*got.memoryTotal != 5000 || *got.memFree != 4700 || got.cpuBusy != 7000 || got.cpuTotal != 2_000_000) || !want && got.memoryTotal != nil || got.loadPerCore != nil {
			t.Errorf("%q: %+v", own, got)
		}
	}
	write(filepath.Join(proc, "self", "cgroup"), "0::/system.slice/docker-1.scope\n")
	if err := os.Remove(filepath.Join(cgroups, "memory.current")); err != nil {
		t.Fatal(err)
	}
	var machine hostSample
	if machine.readCgroup(proc, cgroups, 5000, 2); machine.hasCPU || machine.memoryTotal != nil {
		t.Errorf("the root of a real machine: %+v", machine)
	}

	for _, c := range []struct {
		proc   uint64
		engine int64
		want   bool
	}{{1000, 1000, true}, {1009, 1000, true}, {1011, 1000, false}, {980, 1000, false}, {1000, 0, false}} {
		if sameMemory(&c.proc, c.engine) != c.want {
			t.Error(c)
		}
	}
}

func TestTheAgentDoesNotStopItself(t *testing.T) {
	t.Parallel()
	c, fake, _ := connect(t, func(s *Service) { s.Self = containerID })
	for _, what := range []agentapi.ContainerChange{agentapi.ContainerChange_CONTAINER_CHANGE_STOP, agentapi.ContainerChange_CONTAINER_CHANGE_RESTART} {
		_, err := c.ChangeContainerState(t.Context(), &agentapi.ChangeContainerStateRequest{ContainerId: containerID, Change: what})
		wantReason(t, err, agentapi.ReasonUnsupported)
	}
	if len(fake.Changes) != 0 {
		t.Fatal(fake.Changes)
	}
}

func TestOwnContainerID(t *testing.T) {
	t.Parallel()
	id, volume := strings.Repeat("e", 64), strings.Repeat("f", 64)
	for name, c := range map[string]struct{ mountinfo, want string }{
		"docker":        {"1 2 0:1 /var/lib/docker/containers/" + id + "/resolv.conf /etc/resolv.conf rw - ext4 /dev/a rw", id},
		"docker nested": {"1 2 0:1 /var/lib/docker/volumes/" + volume + "/_data/containers/" + id + "/hostname /etc/hostname rw - ext4 /dev/a rw", id},
		"podman":        {"1 2 0:1 /containers/storage/overlay-containers/" + id + "/userdata/hostname /etc/hostname rw - tmpfs tmpfs rw", id},
		"not ours":      {"1 2 0:1 /var/lib/docker/containers/" + id + "/mounts/shm /dev/shm rw - tmpfs shm rw", ""},
		"a host":        {"1 2 0:1 / / rw - ext4 /dev/a rw", ""},
	} {
		path := filepath.Join(t.TempDir(), "mountinfo")
		if err := os.WriteFile(path, []byte(c.mountinfo+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := OwnContainerID(path); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// Forced removal on Podman would take the containers with the image.
func TestPodmanNeverRemovesContainersWithAnImage(t *testing.T) {
	t.Parallel()
	c, _, _ := connect(t, func(s *Service) { s.Kind = agentapi.EngineKind_ENGINE_KIND_PODMAN })
	_, err := c.RemoveImage(t.Context(), &agentapi.RemoveImageRequest{Id: imageID, Force: true})
	wantReason(t, err, agentapi.ReasonBusy)
	if !strings.Contains(err.Error(), "container uses this image") {
		t.Fatal("the engine was asked to remove it", err)
	}
}

// Podman answers a refused pull with 200 and an error record in the stream, as
// Docker can; the agent says so in the same way for both.
func TestPullErrorRecordIsTheSameOnPodman(t *testing.T) {
	t.Parallel()
	c, fake, _ := connect(t, func(s *Service) { s.Kind = agentapi.EngineKind_ENGINE_KIND_PODMAN })
	fake.Set(func(f *enginefake.Engine) {
		f.Pull = `{"status":"Trying to pull"}` + "\n" + `{"error":"` + planted + `"}`
	})
	stream, err := c.PullImage(t.Context(), &agentapi.PullImageRequest{Reference: "registry.example.com/app:1", Credentials: &agentapi.RegistryCredentials{Registry: "registry.example.com", Username: "u", Password: planted}})
	if err != nil {
		t.Fatal(err)
	}
	var progress strings.Builder
	for {
		message, err := stream.Recv()
		if err != nil {
			wantReason(t, err, agentapi.ReasonInternal)
			break
		}
		progress.Write(message.Progress)
	}
	if strings.Contains(progress.String(), planted) || !strings.HasSuffix(progress.String(), EnginePullErrorRecord) {
		t.Fatalf("%q", progress.String())
	}
}

// An engine that answers a pull with an HTTP refusal (Podman does for a wrong
// login, with no stream at all) is a known failure, for a plain pull and with
// credentials, on both engines. Its text never reaches Brine. An answer that
// says nothing about the request (a 500) stays unknown.
func TestPullRefusedByTheEngineIsKnown(t *testing.T) {
	t.Parallel()
	credentials := &agentapi.RegistryCredentials{Registry: "registry.example.com", Username: "u", Password: planted}
	for kindName, kind := range map[string]agentapi.EngineKind{"docker": agentapi.EngineKind_ENGINE_KIND_DOCKER, "podman": agentapi.EngineKind_ENGINE_KIND_PODMAN} {
		for _, status := range []int{401, 403, 400} {
			for name, request := range map[string]*agentapi.PullImageRequest{
				"plain":       {Reference: "registry.example.com/app:1"},
				"credentials": {Reference: "registry.example.com/app:1", Credentials: credentials},
			} {
				c, fake, _ := connect(t, func(s *Service) { s.Kind = kind })
				fake.Set(func(f *enginefake.Engine) { f.PullStatus = status })
				stream, err := c.PullImage(t.Context(), request)
				if err != nil {
					t.Fatalf("%s %s %d: the pull did not open: %v", kindName, name, status, err)
				}
				var progress strings.Builder
				var last error
				for {
					message, err := stream.Recv()
					if err != nil {
						last = err
						break
					}
					progress.Write(message.Progress)
				}
				wantReason(t, last, agentapi.ReasonInternal)
				want := EnginePullErrorRecord
				if status == 401 {
					want = EnginePullLoginRecord
				}
				if progress.String() != want || strings.Contains(progress.String(), planted) || strings.Contains(last.Error(), planted) {
					t.Errorf("%s %s %d: %q %v", kindName, name, status, progress.String(), last)
				}
			}
		}
	}
	// A 500 says nothing about whether anything was pulled.
	c, fake, _ := connect(t)
	fake.Set(func(f *enginefake.Engine) { f.PullStatus = 500 })
	stream, err := c.PullImage(t.Context(), &agentapi.PullImageRequest{Reference: "registry.example.com/app:1", Credentials: credentials})
	if err == nil {
		var message *agentapi.PullImageResponse
		for err == nil {
			message, err = stream.Recv()
			if err == nil && strings.Contains(string(message.Progress), "error") {
				t.Fatalf("a 500 was sent as a known refusal: %q", message.Progress)
			}
		}
	}
	wantReason(t, err, agentapi.ReasonInternal)
}
