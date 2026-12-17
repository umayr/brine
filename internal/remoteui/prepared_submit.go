package remoteui

import (
	"context"
	"net/http"
	"time"

	"github.com/umayr/brine/internal/agentclient"
	"github.com/umayr/brine/internal/store"
)

func (h *Deployment) submitPrepared(lease context.Context, w http.ResponseWriter, r *http.Request, p deploymentPage, session string) {
	if h.history != nil || r.PostForm.Get("confirm") != "apply-reviewed-candidate" {
		http.Error(w, "Explicit prepared update confirmation required", http.StatusConflict)
		return
	}
	review, ok := h.take(p.ID, session, store.ManualPreparedUpdate)
	candidate := review.Prepared
	if !ok || review.Attended != nil || candidate == nil || candidate.Stack != review.Stack || candidate.JournalID != review.Journal ||
		candidate.PriorRequestID != review.PriorRequestID || candidate.TargetDigest != review.PreparedTarget {
		http.Error(w, "Missing, expired, or already used prepared review", http.StatusConflict)
		return
	}
	p.Host, p.Stack = review.Host, review.Stack
	release, ok := h.gitAdmission.try(review.Stack)
	if !ok {
		http.Error(w, "Deployment busy; review again", http.StatusConflict)
		return
	}
	defer release()
	intents, ok := h.stacks.(store.ManualDeploymentStore)
	if !ok || !h.preparedProjectClear(review.Stack) {
		http.Error(w, "Project or recovery state prevents prepared apply; no update sent", http.StatusConflict)
		return
	}
	ctx, cancel := context.WithTimeout(lease, 6*time.Minute)
	defer cancel()
	record, enrollment, targetLease, err := h.acquireDeploymentTarget(ctx, review.Host, false)
	if err != nil {
		http.Error(w, "Original target unavailable; no update sent", http.StatusConflict)
		return
	}
	defer targetLease.Close()
	ctx = context.WithValue(ctx, deploymentEnrollmentKey{}, enrollment)
	if targetDigest(record) != review.TargetDigest || review.CredentialRevision == "" {
		http.Error(w, "Original target unavailable; no update sent", http.StatusConflict)
		return
	}
	c, epoch, err := h.openDeploymentSession(ctx, record, review.CredentialRevision)
	if err != nil || ctx.Err() != nil || !time.Now().Before(review.Expiry) {
		if c != nil {
			_ = c.Close()
		}
		http.Error(w, "Prepared review or original deployment custody unavailable; no update sent", http.StatusConflict)
		return
	}
	defer c.Close()
	required, err := h.prepareSecrets(ctx, record.ID, c, epoch, review.Stack, reviewedRequirements(review.Secrets))
	if err == nil {
		err = h.secretsSubmitted(review.Stack, record.ID, p.ID, required)
	}
	if err != nil {
		p.ID, p.Error = "", err.Error()
		h.render(w, p)
		return
	}
	intent := store.ManualDeploymentIntent{Host: review.Host, Target: review.TargetDigest, Stack: review.Stack, Mode: store.ManualPreparedUpdate,
		Request: p.ID, PriorRequest: review.PriorRequestID, Journal: review.Journal, Selection: review.Selection, Stage: review.StageID,
		Manifest: review.Manifest, CandidateDigest: candidate.CandidateDigest}
	if intents.SaveManualIntent(intent) != nil {
		http.Error(w, "Durable recovery unavailable or conflicting; no update sent", http.StatusConflict)
		return
	}
	p.PreparedRecover = true
	status, err := h.observeTarget(ctx, ExecutionMetadata{Host: record.ID, Target: review.TargetDigest, Stack: review.Stack, Action: "deploy", Request: intent.Request}, func() (agentclient.DeploymentStatus, error) {
		return c.ApplyPreparedCandidate(ctx, epoch, *candidate, intent.Request)
	})
	if err != nil || !preparedStatusMatches(status) {
		p.Error = "Prepared update outcome unconfirmed. Verify this original request; no retry was sent."
		p.JournalCapacityLow = err == agentclient.ErrJournalCapacity
	} else {
		p.Status = &status
		if status.State == "succeeded" {
			h.secretsSucceeded(review.Stack, record.ID, intent.Request)
		}
		if preparedStatusSettled(status) {
			if intents.ResolveManualIntent(intent) != nil {
				p.Error = "Verified terminal result, but recovery storage could not be updated. The stack remains blocked."
			} else {
				p.PreparedRecover = false
			}
		}
	}
	h.render(w, p)
}
