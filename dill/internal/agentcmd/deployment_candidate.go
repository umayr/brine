package agentcmd

import (
	"context"
	"time"

	"github.com/umayr/brine/dill/internal/preflight"
	"github.com/umayr/brine/dill/internal/prepared"
)

const preparedReviewLifetime = 5 * time.Minute

type candidateReviewAction struct {
	Service string `json:"service"`
	Action  string `json:"action"`
	Image   string `json:"image"`
}

type candidateReview struct {
	Schema          string                  `json:"schema"`
	CandidateDigest string                  `json:"candidateDigest"`
	TargetDigest    string                  `json:"targetDigest"`
	JournalID       string                  `json:"journalId"`
	Stack           string                  `json:"stack"`
	PriorRequestID  string                  `json:"priorRequestId"`
	ExpiresAt       time.Time               `json:"expiresAt"`
	Actions         []candidateReviewAction `json:"actions"`
}

// prepare publishes only a fresh capture of the already-reviewed selection.
// The future HTTPS handler must authenticate the separate prepare grant.
func (p *preparedApplier) prepare(ctx context.Context, h *applyEndpoint, journal, stack, stage, manifest, selection, predecessor string) (candidateReview, error) {
	if p == nil || p.store == nil || p.current == nil || p.capture == nil || h == nil || h.stages == nil || h.history == nil || !validApplyID(journal) || journal != h.history.journal ||
		!validDeployStack(stack) || !validApplyID(stage) || !preflight.ValidDigest("sha256:"+manifest) || !preflight.ValidDigest(selection) || !validApplyID(predecessor) {
		return candidateReview{}, errOperationConflict
	}
	select {
	case h.slot <- struct{}{}:
		defer func() { <-h.slot }()
	default:
		return candidateReview{}, errOperationConflict
	}
	verify, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	previous, mode, plain := h.history.managedPlain(stack)
	policy, err := p.current()
	if err != nil || !plain || mode != "update" || previous.RequestID != predecessor || !policy.target.Valid() || policy.target.Engine != "docker" || !preflight.ValidDigest(policy.toolchain) || !preflight.ValidDigest(policy.policy) || verify.Err() != nil {
		return candidateReview{}, errOperationConflict
	}
	owned := ownership("update", previous)
	var review candidateReview
	err = h.stages.WithVerifiedEntrypoint(verify, stage, manifest, func(path string) error {
		update, err := p.capture(verify, path, stack, owned)
		if err != nil || update.Stack != stack || update.Target != policy.target || update.SelectionDigest != selection || !update.MatchesOwnership(owned) {
			return errOperationConflict
		}
		latest, mode, plain := h.history.managedPlain(stack)
		current, err := p.current()
		if err != nil || current != policy || !plain || mode != "update" || latest.RequestID != predecessor || verify.Err() != nil {
			return errOperationConflict
		}
		now := time.Now().UTC()
		record := prepared.Record{Version: prepared.RecordVersion, JournalID: journal, PriorRequestID: predecessor, StageID: stage, ManifestDigest: "sha256:" + manifest,
			ToolchainDigest: policy.toolchain, PolicyDigest: policy.policy, IssuedAt: now, ExpiresAt: now.Add(preparedReviewLifetime), Update: update}
		id, err := p.store.Publish(record, now)
		if err != nil {
			return err
		}
		review = candidateReview{Schema: prepared.RecordVersion, CandidateDigest: id, TargetDigest: update.Target.QualifiedIdentityDigest, JournalID: journal,
			Stack: stack, PriorRequestID: predecessor, ExpiresAt: record.ExpiresAt, Actions: make([]candidateReviewAction, 0, len(update.Replacements))}
		for _, replacement := range update.Replacements {
			review.Actions = append(review.Actions, candidateReviewAction{Service: replacement.Service, Action: "recreate", Image: replacement.Image})
		}
		return nil
	})
	if err != nil {
		return candidateReview{}, err
	}
	return review, nil
}
