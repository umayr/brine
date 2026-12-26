package metricshistory

import (
	"context"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	"github.com/umayr/brine/internal/agentapi"
)

// fakeHost streams one sample at once, then one more each time next is sent.
type fakeHost struct {
	agentapi.HostServiceClient
	opened, closed chan string
	id             string
	interval       chan uint32
}

type fakeStream struct {
	ctx   context.Context
	first bool
	host  *fakeHost
}

func (f *fakeHost) StreamHostMetrics(ctx context.Context, in *agentapi.StreamHostMetricsRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[agentapi.StreamHostMetricsResponse], error) {
	f.interval <- in.GetIntervalSeconds()
	f.opened <- f.id
	go func() { <-ctx.Done(); f.closed <- f.id }()
	return &fakeStream{ctx: ctx, first: true, host: f}, nil
}

func (s *fakeStream) Recv() (*agentapi.StreamHostMetricsResponse, error) {
	if s.first {
		s.first = false
		cpu := 0.25
		return &agentapi.StreamHostMetricsResponse{CpuUsedRatio: &cpu}, nil
	}
	<-s.ctx.Done()
	return nil, s.ctx.Err()
}
func (s *fakeStream) Header() (metadata.MD, error) { return nil, nil }
func (s *fakeStream) Trailer() metadata.MD         { return nil }
func (s *fakeStream) CloseSend() error             { return nil }
func (s *fakeStream) Context() context.Context     { return s.ctx }
func (s *fakeStream) SendMsg(any) error            { return nil }
func (s *fakeStream) RecvMsg(any) error            { return nil }

type fakeDirectory struct {
	mu    sync.Mutex
	hosts []string
	byID  map[string]*fakeHost
}

func (d *fakeDirectory) Hosts() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.hosts...)
}
func (d *fakeDirectory) Client(id string) (agentapi.HostServiceClient, error) { return d.byID[id], nil }
func (d *fakeDirectory) set(hosts ...string) {
	d.mu.Lock()
	d.hosts = hosts
	d.mu.Unlock()
}

func TestRunRecordsEachHostAndStopsRevokedOnesAndOnShutdown(t *testing.T) {
	t.Parallel()
	s, _ := openTest(t, 0)
	opened, closed, interval := make(chan string, 4), make(chan string, 4), make(chan uint32, 4)
	dir := &fakeDirectory{byID: map[string]*fakeHost{}}
	for _, id := range []string{"local", "aa00aa00aa00aa00"} {
		dir.byID[id] = &fakeHost{opened: opened, closed: closed, id: id, interval: interval}
	}
	dir.set("local", "aa00aa00aa00aa00")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx, dir, Interval, 10*time.Millisecond); close(done) }()
	got := map[string]bool{<-opened: true, <-opened: true}
	if !got["local"] || !got["aa00aa00aa00aa00"] {
		t.Fatalf("opened %v", got)
	}
	if n := <-interval; n != 60 {
		t.Fatalf("asked for %d s", n)
	}
	// The paired host is revoked: its stream is cancelled, local's is not.
	dir.set("local")
	if id := <-closed; id != "aa00aa00aa00aa00" {
		t.Fatalf("closed %s", id)
	}
	cancel()
	<-done // Run returned only once every stream had ended
	if id := <-closed; id != "local" {
		t.Fatalf("closed %s", id)
	}
	from := time.Now().Add(-time.Hour)
	for _, id := range []string{"local", "aa00aa00aa00aa00"} {
		points, err := s.Read(context.Background(), id, from, time.Now().Add(time.Minute), time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		recorded := false
		for _, p := range points {
			recorded = recorded || p.CPU != nil
		}
		if !recorded {
			t.Fatalf("%s was not recorded", id)
		}
	}
}

func TestRunEndsWhenRecordingStops(t *testing.T) {
	t.Parallel()
	s, _ := openTest(t, 0)
	opened, closed, interval := make(chan string, 4), make(chan string, 4), make(chan uint32, 4)
	dir := &fakeDirectory{byID: map[string]*fakeHost{"local": {opened: opened, closed: closed, id: "local", interval: interval}}}
	dir.set("local")
	done := make(chan struct{})
	go func() { s.Run(context.Background(), dir, Interval, 10*time.Millisecond); close(done) }()
	<-opened
	s.Close()
	<-done
}
