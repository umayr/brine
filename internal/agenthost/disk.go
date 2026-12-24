package agenthost

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
)

// diskTimeout bounds the engine's disk usage call, which is slow on a big one.
var diskTimeout = 2 * time.Minute

// agentStarted is before every review this process can vouch for: what was
// pulled or deployed before it is not remembered.
var agentStarted = time.Now()

// diskRead is one read that every caller arriving while it runs shares.
type diskRead struct {
	done chan struct{}
	out  *agentapi.GetDiskUsageResponse
	err  error
}

func (s *Service) imagesChanged() { s.imagesChangedAt.Store(time.Now().UnixNano()) }

func (s *Service) GetDiskUsage(ctx context.Context, _ *agentapi.GetDiskUsageRequest) (*agentapi.GetDiskUsageResponse, error) {
	reader, ok := s.Engine.(engine.DiskUsageReader)
	if !ok {
		return nil, agentapi.NewError(agentapi.ReasonUnsupported, "this engine does not report its disk usage")
	}
	s.diskMu.Lock()
	read := s.diskRead
	if read == nil {
		read = &diskRead{done: make(chan struct{})}
		s.diskRead = read
		go func() {
			// One caller leaving does not end it for the others.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), diskTimeout)
			defer cancel()
			read.out, read.err = s.readDisk(ctx, reader)
			s.diskMu.Lock()
			s.diskRead = nil
			s.diskMu.Unlock()
			close(read.done)
		}()
	}
	s.diskMu.Unlock()
	select {
	case <-read.done:
		return read.out, read.err
	case <-ctx.Done():
		return nil, engineError(ctx.Err())
	}
}

func (s *Service) readDisk(ctx context.Context, reader engine.DiskUsageReader) (*agentapi.GetDiskUsageResponse, error) {
	id, err := s.identify(ctx)
	if err != nil {
		return nil, err
	}
	// Before the lists, so that whatever changes during them counts as later.
	observed := timestamppb.Now()
	usage, err := reader.ReadDiskUsage(ctx, s.Kind == agentapi.EngineKind_ENGINE_KIND_PODMAN)
	if err != nil {
		return nil, engineError(err)
	}
	out := &agentapi.GetDiskUsageResponse{
		ObservedAt: observed, EngineId: id,
		Images: amount(usage.Images), StoppedContainers: amount(usage.StoppedContainers),
		Volumes: amount(usage.Volumes), BuildCache: amount(usage.BuildCache),
	}
	kept, release, why := s.holdImages(ctx)
	if release != nil {
		release()
	}
	out.KeptUnknown = why
	images, err := s.unusedImages(ctx)
	if err != nil {
		out.KeptUnknown = err.Error()
		return fit(out)
	}
	var size uint64
	for _, image := range images {
		size += uint64(max(image.Size, 0))
		message := &agentapi.DiskImage{Id: image.FullID, Names: imageNames(image), SizeBytes: image.Size, Kept: string(kept[hexID(image.FullID)])}
		if image.Created.Unix() > 0 {
			message.CreatedAt = timestamp(image.Created)
		}
		out.DiskImages = append(out.DiskImages, message)
	}
	count := uint64(len(images))
	out.UnusedImages = &agentapi.Amount{Count: &count, Bytes: &size}
	return fit(out)
}

func amount(a engine.Amount) *agentapi.Amount {
	out := &agentapi.Amount{}
	if a.Count != nil {
		v := uint64(max(*a.Count, 0))
		out.Count = &v
	}
	if a.Bytes != nil {
		v := uint64(max(*a.Bytes, 0))
		out.Bytes = &v
	}
	return out
}

func hexID(id string) string { return strings.TrimPrefix(id, "sha256:") }

// imageNames are an image's names, sorted.
func imageNames(image engine.ImageInfo) []string {
	names := slices.DeleteFunc(slices.Clone(image.Tags), func(tag string) bool { return tag == "<none>:<none>" })
	slices.Sort(names)
	return names
}

var (
	errImagesUnread = errors.New("the engine's images or containers could not be read")
	errImageUnsaid  = errors.New("the engine did not report every container's image")
)

// usedImages are the images of every container, running or not.
func (s *Service) usedImages(ctx context.Context) (map[string]bool, error) {
	containers, err := s.Engine.ListContainers(ctx)
	if err != nil {
		return nil, errImagesUnread
	}
	used := map[string]bool{}
	for _, c := range containers {
		if c.ImageID == "" {
			return nil, errImageUnsaid
		}
		used[hexID(c.ImageID)] = true
	}
	return used, nil
}

func (s *Service) unusedImages(ctx context.Context) ([]engine.ImageInfo, error) {
	images, err := s.Engine.ListImages(ctx)
	if err != nil {
		return nil, errImagesUnread
	}
	used, err := s.usedImages(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(images), func(i engine.ImageInfo) bool { return used[hexID(i.FullID)] }), nil
}

// holdImages is Dill's word on what it keeps, or why nobody knows. release is
// nil when why is set.
func (s *Service) holdImages(ctx context.Context) (kept map[string]host.ImageUse, release func(), why string) {
	if s.Access() != agentapi.Access_ACCESS_DEPLOY {
		return nil, nil, "this host's agent is read-only"
	}
	d, err := s.deployer()
	if err != nil {
		return nil, nil, "Dill is not ready on this host"
	}
	kept, release, err = d.Deployer.HoldImages(ctx)
	var failure *host.Error
	switch {
	case errors.As(err, &failure) && failure.Reason == host.ReasonStackBusy:
		return nil, nil, "a deploy or a removal is running on this host"
	case err != nil:
		return nil, nil, "Dill could not say which images it keeps"
	}
	return kept, release, ""
}

func (s *Service) RemoveUnusedImage(ctx context.Context, request *agentapi.RemoveUnusedImageRequest) (*agentapi.RemoveUnusedImageResponse, error) {
	id := request.GetId()
	if !imageIDPattern.MatchString(id) || request.GetReviewedAt() == nil {
		return nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "a full image ID and the time of the review are required")
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
	defer cancel()
	if _, err := s.identify(ctx); err != nil {
		return nil, err
	}
	kept := func(reason string) (*agentapi.RemoveUnusedImageResponse, error) {
		return &agentapi.RemoveUnusedImageResponse{Outcome: agentapi.ImageRemoval_IMAGE_REMOVAL_KEPT, Reason: reason}, nil
	}
	inUse := &agentapi.RemoveUnusedImageResponse{Outcome: agentapi.ImageRemoval_IMAGE_REMOVAL_IN_USE}
	if !s.imageUse.TryLock() {
		return kept("an image is being pulled or removed on this host")
	}
	defer s.imageUse.Unlock()
	held, release, why := s.holdImages(ctx)
	if why != "" {
		return kept(why)
	}
	defer release()
	reviewed := request.GetReviewedAt().AsTime()
	// LastPull has the pulls Brine makes itself on its own host.
	if reviewed.Before(agentStarted) || !reviewed.After(time.Unix(0, s.imagesChangedAt.Load())) || !reviewed.After(engine.LastPull()) {
		return kept("the host pulled or deployed since the review")
	}
	if held[hexID(id)] != "" {
		return kept("Dill keeps it")
	}
	images, err := s.Engine.ListImages(ctx)
	if err != nil {
		return kept(errImagesUnread.Error())
	}
	at := slices.IndexFunc(images, func(i engine.ImageInfo) bool { return hexID(i.FullID) == hexID(id) })
	if at < 0 {
		return kept("it is no longer on the host")
	}
	names := slices.Clone(request.GetNames())
	slices.Sort(names)
	if !slices.Equal(names, imageNames(images[at])) {
		return kept("its names changed since the review")
	}
	// Last, right before the removal.
	used, err := s.usedImages(ctx)
	if err != nil {
		return kept(err.Error())
	}
	if used[hexID(id)] {
		return inUse, nil
	}
	switch err := s.Engine.RemoveImage(ctx, id, false); {
	case err == nil:
		return &agentapi.RemoveUnusedImageResponse{Outcome: agentapi.ImageRemoval_IMAGE_REMOVAL_REMOVED}, nil
	case cerrdefs.IsConflict(err):
		if used, uerr := s.usedImages(ctx); uerr == nil && used[hexID(id)] {
			return inUse, nil
		}
		return kept("the engine removes it only with force, as with an image under several names")
	case cerrdefs.IsNotFound(err):
		return kept("it is no longer on the host")
	}
	// The engine may or may not have removed it.
	return &agentapi.RemoveUnusedImageResponse{}, nil
}
