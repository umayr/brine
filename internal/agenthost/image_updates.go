package agenthost

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/host"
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
	{host.ErrLoginRefused, agentapi.UpdateReason_UPDATE_REASON_LOGIN_REFUSED},
	{registrycheck.ErrNoAccess, agentapi.UpdateReason_UPDATE_REASON_LOGIN_NO_ACCESS},
	{host.ErrLoginPrivate, agentapi.UpdateReason_UPDATE_REASON_PRIVATE_TOKENS},
}

// updateReason is why a registry could not be asked, and for a login that was
// not sent the words host.LoginBlock reads. Nothing else of the error is told.
func updateReason(err error) (agentapi.UpdateReason, string) {
	for _, r := range updateReasons {
		if errors.Is(err, r.err) {
			return r.reason, ""
		}
	}
	if host.LoginBlock(err.Error()) != nil {
		return agentapi.UpdateReason_UPDATE_REASON_LOGIN_NOT_SENT, err.Error()
	}
	return agentapi.UpdateReason_UPDATE_REASON_NO_ANSWER, ""
}

// madeOf asks when the image was made, unless dated holds the digest. It was not
// asked when the registry could not be, so that a later check tries again.
func madeOf(ctx context.Context, ref, digest string, local registrycheck.Local, login *registrycheck.Login, dated []string) (bool, int64) {
	if slices.Contains(dated, digest) {
		return false, 0
	}
	made, err := registrycheck.Made(ctx, ref, digest, local, login)
	switch {
	case errors.Is(err, registrycheck.ErrRateLimit), errors.Is(err, registrycheck.ErrNoAnswer):
		return false, 0
	case err != nil || made.IsZero():
		return true, 0
	}
	return true, made.Unix()
}

// loginFor is the request's login, refused unless it is complete and for the
// image's own registry.
func loginFor(ref string, c *agentapi.RegistryCredentials) (*registrycheck.Login, error) {
	if c != nil && (!complete(c) || host.LoginRegistry(host.Docker, ref) != c.GetRegistry()) {
		return nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "the login is not for this image's registry")
	}
	return checkLogin(c), nil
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
	login, err := loginFor(ref, request.GetLogin())
	if err != nil {
		return nil, err
	}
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
		out.State = agentapi.UpdateState_UPDATE_STATE_CANNOT_TELL
		out.Reason, out.NotSent = updateReason(err)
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
	out.Digest, err = registrycheck.Head(ctx, ref, login)
	if err != nil {
		return cannot(err)
	}
	// The running image's own date says nothing new.
	if request.GetWantMade() && !slices.Contains(registrycheck.Held(ref, images[0]), out.Digest) {
		out.MadeAsked, out.Made = madeOf(ctx, ref, out.Digest, images[0], login, request.GetDated())
	}
	if out.Digest == request.GetKnownDigest() && out.ImageId == request.GetKnownImageId() {
		out.State = agentapi.UpdateState_UPDATE_STATE_UNCHANGED
		return out, nil
	}
	out.State = agentapi.UpdateState_UPDATE_STATE_CURRENT
	for _, local := range images {
		current, err := registrycheck.Current(ctx, ref, out.Digest, local, login)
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
