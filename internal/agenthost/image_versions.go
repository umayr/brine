package agenthost

import (
	"context"
	"errors"
	"time"

	"github.com/distribution/reference"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/imagetags"
	"github.com/umayr/brine/internal/registrycheck"
)

const (
	versionsTimeout = 40 * time.Second
	maxSourceLabel  = 512
)

// CheckImageVersions picks the later versions of a service's tag among those
// the registry lists. Like CheckImageUpdate it asks from this host, and only
// about the repository that the running image was pulled from.
func (s *Service) CheckImageVersions(ctx context.Context, request *agentapi.CheckImageVersionsRequest) (*agentapi.CheckImageVersionsResponse, error) {
	ref := request.GetReference()
	login, err := loginFor(ref, request.GetLogin())
	if err != nil {
		return nil, err
	}
	reader, ids, err := s.imagesOf(ctx, request.GetStack(), request.GetService(), ref)
	if err != nil {
		return nil, err
	}
	out := &agentapi.CheckImageVersionsResponse{}
	if len(ids) == 0 {
		out.State = agentapi.UpdateState_UPDATE_STATE_NOT_RUNNING
		return out, nil
	}
	cannot := func(reason agentapi.UpdateReason) (*agentapi.CheckImageVersionsResponse, error) {
		out.State, out.Reason, out.Newer = agentapi.UpdateState_UPDATE_STATE_CANNOT_TELL, reason, nil
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, versionsTimeout)
	defer cancel()
	tagged, held, pinned := registrycheck.Pin(ref)
	if !pinned {
		tagged = ref
	}
	named, err := reference.ParseNormalizedNamed(tagged)
	if err != nil {
		return cannot(agentapi.UpdateReason_UPDATE_REASON_PINNED)
	}
	tag, ok := reference.TagNameOnly(named).(reference.Tagged)
	if !ok || imagetags.Parse(tag.Tag()) != nil {
		return cannot(agentapi.UpdateReason_UPDATE_REASON_TAG_UNCLEAR)
	}
	for _, id := range ids {
		local, err := reader.ImageOrigin(ctx, id)
		if err != nil || id == "" {
			return cannot(agentapi.UpdateReason_UPDATE_REASON_ENGINE)
		}
		if pinned {
			local.RepoDigests = []string{held}
		}
		if len(registrycheck.Held(tagged, local)) == 0 {
			return cannot(agentapi.UpdateReason_UPDATE_REASON_LOCAL_IMAGE)
		}
		if len(local.Source) <= maxSourceLabel {
			out.Source = local.Source
		}
	}
	refused := func(err error) (*agentapi.CheckImageVersionsResponse, error) {
		reason, notSent := updateReason(err)
		out.NotSent = notSent
		return cannot(reason)
	}
	tags, err := registrycheck.Tags(ctx, tagged, login)
	if err != nil {
		return refused(err)
	}
	newer, err := imagetags.Since(tag.Tag(), tags)
	if err != nil {
		return cannot(agentapi.UpdateReason_UPDATE_REASON_TAG_UNCLEAR)
	}
	out.State = agentapi.UpdateState_UPDATE_STATE_CURRENT
	for _, n := range newer {
		digest, err := registrycheck.Head(ctx, named.Name()+":"+n.Tag, login)
		// Listed and then gone is no offer to make.
		if errors.Is(err, registrycheck.ErrNotFound) {
			continue
		}
		if err != nil {
			return refused(err)
		}
		out.State = agentapi.UpdateState_UPDATE_STATE_AVAILABLE
		out.Newer = append(out.Newer, &agentapi.NewerTag{Step: n.Step, Tag: n.Tag, Digest: digest})
	}
	return out, nil
}
