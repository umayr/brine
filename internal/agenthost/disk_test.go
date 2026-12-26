package agenthost

import (
	"context"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/enginefake"
)

var diskID = "sha256:" + strings.Repeat("d", 64)

// diskEngine is the fake engine with one image nothing uses, unless a test
// says otherwise.
type diskEngine struct {
	Engine
	mu                 sync.Mutex
	images             []engine.ImageInfo
	containers         []engine.ContainerInfo
	listErr, removeErr error
	removed            []string
	forced, reads      int
	slow               chan struct{}
}

func (e *diskEngine) ListImages(context.Context) ([]engine.ImageInfo, error) {
	return slices.Clone(e.images), nil
}

func (e *diskEngine) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	return slices.Clone(e.containers), e.listErr
}

func (e *diskEngine) RemoveImage(_ context.Context, id string, force bool) error {
	if force {
		e.forced++
	}
	if e.removeErr != nil {
		return e.removeErr
	}
	e.removed = append(e.removed, id)
	return nil
}

func (e *diskEngine) ReadDiskUsage(context.Context, bool) (engine.DiskUsage, error) {
	e.mu.Lock()
	e.reads++
	e.mu.Unlock()
	if e.slow != nil {
		<-e.slow
	}
	n := int64(1)
	return engine.DiskUsage{Images: engine.Amount{Count: &n, Bytes: &n}}, nil
}

func diskService(t *testing.T) (*Service, *diskEngine, *fakeDeployer) {
	t.Helper()
	api := httptest.NewServer(enginefake.New())
	t.Cleanup(api.Close)
	real, err := engine.NewDockerEngineWithHost("tcp://" + strings.TrimPrefix(api.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &diskEngine{Engine: real,
		images:     []engine.ImageInfo{{FullID: diskID, Tags: []string{"old:1"}, Size: 5}},
		containers: []engine.ContainerInfo{{Name: "web", ImageID: imageID, State: "running"}},
	}
	dill := newFakeDeployer()
	s := &Service{Engine: fake, Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER, Access: func() agentapi.Access { return agentapi.Access_ACCESS_DEPLOY }}
	s.EnableDeploy(&Deploying{Deployer: dill, Snapshots: t.TempDir()})
	return s, fake, dill
}

func removal(reviewed time.Time) *agentapi.RemoveUnusedImageRequest {
	return &agentapi.RemoveUnusedImageRequest{Id: diskID, Names: []string{"old:1"}, ReviewedAt: timestamppb.New(reviewed)}
}

func TestRemoveUnusedImageRefuses(t *testing.T) {
	const (
		stops   = agentapi.ImageRemoval_IMAGE_REMOVAL_STOPPED
		kept    = agentapi.ImageRemoval_IMAGE_REMOVAL_KEPT
		inUse   = agentapi.ImageRemoval_IMAGE_REMOVAL_IN_USE
		unknown = agentapi.ImageRemoval_IMAGE_REMOVAL_UNSPECIFIED
	)
	stopped := engine.ContainerInfo{Name: "old", ImageID: diskID, State: "exited"}
	aside := engine.ContainerInfo{Name: "web.dill-previous", Stack: "s", ImageID: diskID, State: "exited"}
	for name, test := range map[string]struct {
		set  func(*Service, *diskEngine, *fakeDeployer, *agentapi.RemoveUnusedImageRequest)
		want agentapi.ImageRemoval
		why  string
	}{
		"a stopped container": {set: func(_ *Service, e *diskEngine, _ *fakeDeployer, _ *agentapi.RemoveUnusedImageRequest) {
			e.containers = append(e.containers, stopped)
		}, want: inUse},
		"a set-aside container": {set: func(_ *Service, e *diskEngine, _ *fakeDeployer, _ *agentapi.RemoveUnusedImageRequest) {
			e.containers = append(e.containers, aside)
		}, want: inUse},
		"a container without an image": {set: func(_ *Service, e *diskEngine, _ *fakeDeployer, _ *agentapi.RemoveUnusedImageRequest) {
			e.containers = append(e.containers, engine.ContainerInfo{Name: "x"})
		}, want: kept, why: "every container's image"},
		"an image mounted by another tool's container": {set: func(_ *Service, e *diskEngine, _ *fakeDeployer, _ *agentapi.RemoveUnusedImageRequest) {
			e.containers[0].ImageMounts = []string{diskID}
		}, want: inUse},
		"an image mounted by name": {set: func(_ *Service, e *diskEngine, _ *fakeDeployer, _ *agentapi.RemoveUnusedImageRequest) {
			e.containers[0].ImageMounts = []string{"old:1"}
		}, want: kept, why: "does not name by ID"},
		"containers unread": {set: func(_ *Service, e *diskEngine, _ *fakeDeployer, _ *agentapi.RemoveUnusedImageRequest) {
			e.listErr = errors.New(planted)
		}, want: kept, why: "could not be read"},
		"kept by Dill": {set: func(_ *Service, _ *diskEngine, d *fakeDeployer, _ *agentapi.RemoveUnusedImageRequest) {
			d.held = map[string]host.ImageUse{strings.Repeat("d", 64): host.ImageSnapshot}
		}, want: kept, why: "Dill keeps it"},
		"a deploy running": {set: func(_ *Service, _ *diskEngine, d *fakeDeployer, _ *agentapi.RemoveUnusedImageRequest) {
			d.holdErr = &host.Error{Reason: host.ReasonStackBusy}
		}, want: stops, why: "a deploy started"},
		"a stack Dill has not noted": {set: func(_ *Service, _ *diskEngine, d *fakeDeployer, _ *agentapi.RemoveUnusedImageRequest) {
			d.holdErr = &host.Error{Reason: host.ReasonImagesUnknown, Detail: "shop"}
		}, want: kept, why: "plan the stack shop once"},
		"an old review": {set: func(_ *Service, _ *diskEngine, _ *fakeDeployer, r *agentapi.RemoveUnusedImageRequest) {
			r.ReviewedAt = timestamppb.New(time.Now().Add(-reviewLasts - time.Second))
		}, want: kept, why: "too old"},
		"Dill cannot say": {set: func(_ *Service, _ *diskEngine, d *fakeDeployer, _ *agentapi.RemoveUnusedImageRequest) {
			d.holdErr = &host.Error{Reason: host.ReasonStateUnavailable, Detail: planted}
		}, want: kept, why: "could not say"},
		"no Dill": {set: func(s *Service, _ *diskEngine, _ *fakeDeployer, _ *agentapi.RemoveUnusedImageRequest) {
			s.deploying.deploy = nil
		}, want: kept, why: "not ready"},
		"read-only": {set: func(s *Service, _ *diskEngine, _ *fakeDeployer, _ *agentapi.RemoveUnusedImageRequest) {
			s.Access = func() agentapi.Access { return agentapi.Access_ACCESS_READ_ONLY }
		}, want: kept, why: "read-only"},
		"a pull running": {set: func(s *Service, _ *diskEngine, _ *fakeDeployer, _ *agentapi.RemoveUnusedImageRequest) {
			s.imageUse.RLock()
		}, want: kept, why: "being pulled"},
		"pulled or deployed since": {set: func(s *Service, _ *diskEngine, _ *fakeDeployer, _ *agentapi.RemoveUnusedImageRequest) {
			s.imagesChanged()
		}, want: kept, why: "since the review"},
		"pulled by Brine itself since": {set: func(_ *Service, _ *diskEngine, _ *fakeDeployer, r *agentapi.RemoveUnusedImageRequest) {
			puller, _ := engine.NewDockerEngineWithHost(pullServer(t))
			stream, err := puller.PullImage(context.Background(), "nginx:1")
			if err != nil {
				t.Fatal(err)
			}
			stream.Close()
		}, want: kept, why: "since the review"},
		"reviewed before the agent started": {set: func(_ *Service, _ *diskEngine, _ *fakeDeployer, r *agentapi.RemoveUnusedImageRequest) {
			agentStarted = time.Now()
			r.ReviewedAt = timestamppb.New(agentStarted.Add(-time.Second))
		}, want: kept, why: "since the review"},
		"renamed": {set: func(_ *Service, e *diskEngine, _ *fakeDeployer, _ *agentapi.RemoveUnusedImageRequest) {
			e.images[0].Tags = []string{"old:1", "new:2"}
		}, want: kept, why: "names changed"},
		"already gone": {set: func(_ *Service, e *diskEngine, _ *fakeDeployer, _ *agentapi.RemoveUnusedImageRequest) {
			e.images = nil
		}, want: kept, why: "no longer"},
		"the engine wants force": {set: func(_ *Service, e *diskEngine, _ *fakeDeployer, _ *agentapi.RemoveUnusedImageRequest) {
			e.removeErr = cerrdefs.ErrConflict
		}, want: kept, why: "only with force"},
		"no answer from the engine": {set: func(_ *Service, e *diskEngine, _ *fakeDeployer, _ *agentapi.RemoveUnusedImageRequest) {
			e.removeErr = errors.New(planted)
		}, want: unknown},
	} {
		t.Run(name, func(t *testing.T) {
			s, fake, dill := diskService(t)
			request := removal(time.Now())
			test.set(s, fake, dill, request)
			out, err := s.RemoveUnusedImage(t.Context(), request)
			if err != nil || out.GetOutcome() != test.want || !strings.Contains(out.GetReason(), test.why) {
				t.Fatalf("got %v %q %v, want %v %q", out.GetOutcome(), out.GetReason(), err, test.want, test.why)
			}
			clean(t, out, nil)
			if len(fake.removed) != 0 || fake.forced != 0 {
				t.Fatalf("removed %v, forced %d", fake.removed, fake.forced)
			}
		})
	}
}

// pullServer is the address of an engine that answers a pull.
func pullServer(t *testing.T) string {
	api := httptest.NewServer(enginefake.New())
	t.Cleanup(api.Close)
	return "tcp://" + strings.TrimPrefix(api.URL, "http://")
}

// Not parallel: a pull in another test, of any engine, makes a review too old.
func TestRemoveUnusedImage(t *testing.T) {
	s, fake, _ := diskService(t)
	for _, bad := range []*agentapi.RemoveUnusedImageRequest{
		{Id: "old:1", ReviewedAt: timestamppb.Now()}, {Id: diskID[7:19], ReviewedAt: timestamppb.Now()}, {Id: diskID},
	} {
		_, err := s.RemoveUnusedImage(t.Context(), bad)
		wantReason(t, err, agentapi.ReasonInvalidArgument)
	}
	out, err := s.RemoveUnusedImage(t.Context(), removal(time.Now()))
	if err != nil || out.GetOutcome() != agentapi.ImageRemoval_IMAGE_REMOVAL_REMOVED || !slices.Equal(fake.removed, []string{diskID}) || fake.forced != 0 {
		t.Fatal(out, err, fake.removed, fake.forced)
	}
	if agentapi.Allowed(agentapi.Access_ACCESS_READ_ONLY, agentapi.HostService_RemoveUnusedImage_FullMethodName) {
		t.Fatal("a read-only agent serves removal")
	}
}

func TestDiskUsageListsUnusedAndIsReadOnce(t *testing.T) {
	t.Parallel()
	s, fake, dill := diskService(t)
	dill.held = map[string]host.ImageUse{strings.Repeat("d", 64): host.ImageGoBack}
	fake.images = append(fake.images, engine.ImageInfo{FullID: imageID, Tags: []string{"nginx:1"}, Size: 7})
	fake.slow = make(chan struct{})
	answers := make(chan *agentapi.GetDiskUsageResponse, 3)
	for range 3 {
		go func() {
			out, _ := s.GetDiskUsage(context.Background(), &agentapi.GetDiskUsageRequest{})
			answers <- out
		}()
	}
	time.Sleep(100 * time.Millisecond)
	close(fake.slow)
	for range 3 {
		out := <-answers
		if len(out.GetDiskImages()) != 1 || out.GetDiskImages()[0].GetId() != diskID || out.GetDiskImages()[0].GetKept() != "go_back" || out.GetUnusedImages().GetBytes() != 5 {
			t.Fatal(out)
		}
		// Not reported is not zero.
		if out.GetBuildCache().Count != nil || out.GetVolumes().Bytes != nil {
			t.Fatal("an unreported number was sent", out)
		}
	}
	if fake.reads != 1 {
		t.Fatal("reads", fake.reads)
	}
	if dill.holds != 0 {
		t.Fatal("a look took the removal's lock")
	}

	// Without knowing what is in use or kept, nothing is offered.
	fake.listErr = errors.New(planted)
	out, err := s.GetDiskUsage(t.Context(), &agentapi.GetDiskUsageRequest{})
	if err != nil || out.GetKeptUnknown() == "" || out.UnusedImages != nil || len(out.GetDiskImages()) != 0 {
		t.Fatal(out, err)
	}
	clean(t, out, nil)
}

func TestRemoveUnusedImageRefusesAReviewFromTheFuture(t *testing.T) {
	t.Parallel()
	s, fake, _ := diskService(t)
	out, err := s.RemoveUnusedImage(t.Context(), removal(time.Now().Add(time.Hour)))
	if err != nil || out.GetOutcome() != agentapi.ImageRemoval_IMAGE_REMOVAL_KEPT || len(fake.removed) != 0 {
		t.Fatal(out, err, fake.removed)
	}
}
