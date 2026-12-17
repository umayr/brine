package remoteui

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/umayr/brine/internal/agentclient"
	"github.com/umayr/brine/internal/store"
)

// reviewPrepared converts a session-bound staged preview into a distinct
// Dill-owned candidate. The browser never supplies source or candidate digests.
func (h *Deployment) reviewPrepared(lease context.Context, w http.ResponseWriter, r *http.Request, p deploymentPage, session string) {
	if h.history != nil || r.PostForm.Get("confirm") != "prepare-update" {
		http.Error(w, "Prepared review unavailable", http.StatusConflict)
		return
	}
	review, ok := h.take(p.ID, session, "update")
	if !ok || review.Attended != nil || review.Prepared != nil || review.PreparedTarget == "" {
		http.Error(w, "Missing, expired, or already used update preview", http.StatusConflict)
		return
	}
	p.Host, p.Stack, p.ID = review.Host, review.Stack, ""
	release, ok := h.gitAdmission.try(review.Stack)
	if !ok {
		http.Error(w, "Deployment busy; preview again", http.StatusConflict)
		return
	}
	defer release()
	if !h.preparedProjectClear(review.Stack) {
		http.Error(w, "Project or recovery state prevents prepared review", http.StatusConflict)
		return
	}
	ctx, cancel := context.WithTimeout(lease, 60*time.Second)
	defer cancel()
	record, enrollment, recordLease, err := h.acquireDeploymentTarget(ctx, review.Host, false)
	if err != nil {
		http.Error(w, "Original target unavailable", http.StatusConflict)
		return
	}
	defer recordLease.Close()
	ctx = context.WithValue(ctx, deploymentEnrollmentKey{}, enrollment)
	if targetDigest(record) != review.TargetDigest || review.CredentialRevision == "" {
		http.Error(w, "Original target unavailable", http.StatusConflict)
		return
	}
	c, epoch, err := h.openDeploymentSession(ctx, record, review.CredentialRevision)
	if err != nil {
		http.Error(w, "Original deployment custody unavailable", http.StatusConflict)
		return
	}
	defer c.Close()
	if err := h.refusePreparedSecrets(review.Stack); err != nil {
		p.Error = err.Error()
		h.render(w, p)
		return
	}
	candidate, err := c.PrepareCandidate(ctx, epoch, agentclient.PreparedSelection{
		StageID: review.StageID, ManifestSHA256: review.Manifest, Stack: review.Stack,
		SelectionDigest: review.Selection, PriorRequestID: review.PriorRequestID,
		JournalID: review.Journal, TargetDigest: review.PreparedTarget,
	})
	if errors.Is(err, agentclient.ErrPreparedUnsupported) {
		p.Error = "This target does not support prepared updates with original-request recovery. No update was submitted."
	} else if err != nil || ctx.Err() != nil || h.deploymentCredentialRevision(ctx, record) != review.CredentialRevision || !time.Now().Before(review.Expiry) {
		p.Error = "Prepared review could not be verified. No update was submitted. Prepared updates do not support stacks that declare secrets."
	} else {
		review.Mode, review.Prepared = store.ManualPreparedUpdate, &candidate
		if candidate.ExpiresAt.Before(review.Expiry) {
			review.Expiry = candidate.ExpiresAt
		}
		p.ID = h.add(review)
		if p.ID == "" {
			p.Error = "Could not retain prepared review. No update was submitted."
		} else {
			p.Prepared = review.Prepared
		}
	}
	h.render(w, p)
}

func (h *Deployment) preparedProjectClear(name string) bool {
	stack, err := h.stacks.Get(name)
	return err == nil && stack != nil && stack.Name == name &&
		(stack.RemoteGit == nil || (!stack.RemoteGit.Enabled && stack.RemoteGit.Request == "")) && h.manualClear(name)
}
