package agenthost

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/registrycheck"
)

var updateReasons = []struct {
	err    error
	reason agentapi.UpdateReason
}{
	{registrycheck.ErrPinned, agentapi.UpdateReason_UPDATE_REASON_PINNED},
	{registrycheck.ErrLocal, agentapi.UpdateReason_UPDATE_REASON_LOCAL_IMAGE},
	{registrycheck.ErrLogin, agentapi.UpdateReason_UPDATE_REASON_LOGIN_REQUIRED},
	{registrycheck.ErrNotFound, agentapi.UpdateReason_UPDATE_REASON_NOT_FOUND},
	{registrycheck.ErrRateLimit, agentapi.UpdateReason_UPDATE_REASON_RATE_LIMITED},
	{registrycheck.ErrNoPlatform, agentapi.UpdateReason_UPDATE_REASON_NO_PLATFORM},
	{registrycheck.ErrTooMany, agentapi.UpdateReason_UPDATE_REASON_TOO_MANY_TAGS},
}

func updateReason(err error) agentapi.UpdateReason {
	for _, r := range updateReasons {
		if errors.Is(err, r.err) {
			return r.reason
		}
	}
	return agentapi.UpdateReason_UPDATE_REASON_NO_ANSWER
}

// imagesOf are the images that run for a stack's service.
func (s *Service) imagesOf(ctx context.Context, stack, service, ref string) (engine.ImageOriginReader, []string, error) {
	if stack == "" || service == "" || ref == "" || len(ref) > 512 {
		return nil, nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "a stack, a service and an image are required")
	}
	reader, ok := s.Engine.(engine.ImageOriginReader)
	if !ok {
		return nil, nil, agentapi.NewError(agentapi.ReasonUnsupported, "this engine cannot say where an image came from")
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	containers, err := s.Engine.ListContainers(ctx)
	if err != nil {
		return nil, nil, engineError(err)
	}
	var ids []string
	for _, c := range containers {
		if c.Stack == stack && c.Labels["dill.service"] == service && !engine.SetAside(c) {
			ids = append(ids, c.ImageID)
		}
	}
	slices.Sort(ids)
	return reader, slices.Compact(ids), nil
}

// CheckImageUpdate compares what runs for a service with what the registry has
// under its tag. It asks the registry from this host; see registrycheck.
func (s *Service) CheckImageUpdate(ctx context.Context, request *agentapi.CheckImageUpdateRequest) (*agentapi.CheckImageUpdateResponse, error) {
	ref := request.GetReference()
	reader, ids, err := s.imagesOf(ctx, request.GetStack(), request.GetService(), ref)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	out := &agentapi.CheckImageUpdateResponse{ImageId: strings.Join(ids, ",")}
	if len(ids) == 0 {
		out.State = agentapi.UpdateState_UPDATE_STATE_NOT_RUNNING
		return out, nil
	}
	cannot := func(err error) (*agentapi.CheckImageUpdateResponse, error) {
		out.State, out.Reason = agentapi.UpdateState_UPDATE_STATE_CANNOT_TELL, updateReason(err)
		return out, nil
	}
	// With a digest written in the recipe, the tag is compared with that.
	tagged, held, pinned := registrycheck.Pin(ref)
	if pinned && tagged == "" {
		return cannot(registrycheck.ErrPinned)
	}
	if pinned {
		ref = tagged
	}
	var images []registrycheck.Local
	for _, id := range ids {
		local, err := reader.ImageOrigin(ctx, id)
		if err != nil || id == "" {
			out.State, out.Reason = agentapi.UpdateState_UPDATE_STATE_CANNOT_TELL, agentapi.UpdateReason_UPDATE_REASON_ENGINE
			return out, nil
		}
		if pinned {
			local.RepoDigests = []string{held}
		}
		// A local image is answered without asking the registry.
		if len(registrycheck.Held(ref, local)) == 0 {
			return cannot(registrycheck.ErrLocal)
		}
		images = append(images, local)
	}
	out.Digest, err = registrycheck.Head(ctx, ref)
	if err != nil {
		return cannot(err)
	}
	if out.Digest == request.GetKnownDigest() && out.ImageId == request.GetKnownImageId() {
		out.State = agentapi.UpdateState_UPDATE_STATE_UNCHANGED
		return out, nil
	}
	out.State = agentapi.UpdateState_UPDATE_STATE_CURRENT
	for _, local := range images {
		current, err := registrycheck.Current(ctx, ref, out.Digest, local)
		if err != nil {
			return cannot(err)
		}
		switch {
		case current:
		case pinned:
			out.State = agentapi.UpdateState_UPDATE_STATE_PIN_OUTDATED
		default:
			out.State = agentapi.UpdateState_UPDATE_STATE_AVAILABLE
		}
	}
	return out, nil
}
