package agenthost

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/distribution/reference"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/imagetags"
	"github.com/umayr/brine/internal/registrycheck"
)

const (
	versionsTimeout = 40 * time.Second
	maxSourceLabel  = 512
	// maxAlso bounds the earlier tags asked about: one for each step.
	maxAlso = 3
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
	var running registrycheck.Local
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
		running = local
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
	// offer is a listed tag with its digest, or nil for one listed and then
	// gone, which is no offer to make.
	offer := func(step, t string) (*agentapi.NewerTag, error) {
		at := named.Name() + ":" + t
		digest, err := registrycheck.Head(ctx, at, login)
		if errors.Is(err, registrycheck.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		n := &agentapi.NewerTag{Step: step, Tag: t, Digest: digest}
		if request.GetWantMade() {
			n.MadeAsked, n.Made = madeOf(ctx, at, digest, running, login, request.GetDated())
		}
		return n, nil
	}
	out.State = agentapi.UpdateState_UPDATE_STATE_CURRENT
	for _, n := range newer {
		found, err := offer(n.Step, n.Tag)
		if err != nil {
			return refused(err)
		}
		if found != nil {
			out.State = agentapi.UpdateState_UPDATE_STATE_AVAILABLE
			out.Newer = append(out.Newer, found)
		}
	}
	also := request.GetAlsoTags()
	for _, t := range also[:min(len(also), maxAlso)] {
		if !slices.Contains(tags, t) || slices.ContainsFunc(out.Newer, func(n *agentapi.NewerTag) bool { return n.Tag == t }) {
			continue
		}
		found, err := offer("", t)
		if err != nil {
			return refused(err)
		}
		if found != nil {
			out.Also = append(out.Also, found)
		}
	}
	return out, nil
}
