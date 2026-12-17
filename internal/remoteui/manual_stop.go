package remoteui

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/umayr/brine/internal/agentclient"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/targetregistry"
)

// Manual Stop uses the existing managed journal protocol, not ordinary local
// execution. A known local source and a settled manual predecessor are required.
func (h *Deployment) manualStopSource(stack string) string {
	if h.history != nil || h.credentials == nil {
		return ""
	}
	s, err := h.stacks.Get(stack)
	if err != nil || s == nil || s.Name != stack || s.PklPath == "" || s.SourceHistory != nil || s.RemoteGit != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("manual-stop-source/1\x00%s\x00%s\x00%s\x00%s", s.Name, s.CreatedAt.UTC().Format(time.RFC3339Nano), s.PklPath, s.Entrypoint))))
}

func (h *Deployment) manualStopPredecessor(intent store.ManualDeploymentIntent) bool {
	intents, ok := h.stacks.(store.ManualDeploymentStore)
	if !ok {
		return false
	}
	prior, err := intents.GetManualIntent(intent.PriorRequest)
	return err == nil && prior.Resolved && prior.Request != intent.Request && prior.Host == intent.Host && prior.Target == intent.Target && prior.Stack == intent.Stack && prior.Journal == intent.Journal &&
		(prior.Mode == "create" || prior.Mode == "update" || prior.Mode == store.ManualPreparedUpdate || prior.Mode == "stop")
}

func manualStopCapabilities(ctx context.Context, c *agentclient.Client, epoch string) bool {
	caps, err := c.Capabilities(ctx, epoch)
	if err != nil {
		return false
	}
	for _, capability := range []string{"deployment.journal", "deployment.stop-preview", "deployment.stop", "deployment.status", "deployment.fence"} {
		if !slices.Contains(caps, capability) {
			return false
		}
	}
	return true
}

func (h *Deployment) previewManualStop(ctx context.Context, w http.ResponseWriter, p *deploymentPage, record targetregistry.Record, session string) {
	release, ok := h.gitAdmission.try(p.Stack)
	if !ok {
		http.Error(w, "Deployment busy; no operation sent", http.StatusConflict)
		return
	}
	defer release()
	source := h.manualStopSource(p.Stack)
	revision := h.deploymentCredentialRevision(ctx, record)
	if source == "" || revision == "" || !h.manualClear(p.Stack) {
		http.Error(w, "Managed Stop requires readable unprotected manual ownership and settled recovery; no operation sent", http.StatusConflict)
		return
	}
	c, epoch, err := h.openDeploymentSession(ctx, record, revision)
	if err != nil {
		http.Error(w, "Managed Stop target unavailable; no operation sent", http.StatusConflict)
		return
	}
	defer c.Close()
	if !manualStopCapabilities(ctx, c, epoch) {
		http.Error(w, "Target does not support recoverable managed Stop; no operation sent", http.StatusConflict)
		return
	}
	journal, err := c.DeploymentJournal(ctx, epoch)
	if err != nil {
		http.Error(w, "Managed Stop journal unavailable; no operation sent", http.StatusConflict)
		return
	}
	var plan *agentclient.DeploymentPreview
	_, err = h.observeTarget(ctx, ExecutionMetadata{Host: record.ID, Target: targetDigest(record), Stack: p.Stack, Action: "plan", RuntimeOnly: true}, func() (agentclient.DeploymentStatus, error) {
		var e error
		plan, e = c.PreviewLifecycle(ctx, epoch, p.Stack, "stop", journal)
		return agentclient.DeploymentStatus{}, e
	})
	intent := store.ManualDeploymentIntent{Host: p.Host, Target: targetDigest(record), Stack: p.Stack, Journal: journal}
	if plan != nil {
		intent.PriorRequest = plan.PriorRequestID
	}
	if err != nil || plan == nil || plan.Mode != "stop" || plan.JournalID != journal || plan.JournalCapacityLow || !h.manualStopPredecessor(intent) ||
		h.manualStopSource(p.Stack) != source || h.deploymentCredentialRevision(ctx, record) != revision || ctx.Err() != nil {
		http.Error(w, "Managed Stop preview or original manual ownership unavailable; no operation sent", http.StatusConflict)
		return
	}
	h.renderPlan(p, session, targetDigest(record), "", "", plan, nil, revision)
	h.mu.Lock()
	if review, ok := h.pending[p.ID]; ok {
		review.StopSource = source
		h.pending[p.ID] = review
	}
	h.mu.Unlock()
	h.render(w, *p)
}

// Called after the single-use, session-bound Stop confirmation is consumed.
// The surrounding ordinary guard retains protected-state classification.
func (h *Deployment) submitManualStop(lease context.Context, w http.ResponseWriter, p deploymentPage, review deploymentReview) {
	p.Host, p.Stack = review.Host, review.Stack
	release, ok := h.gitAdmission.try(p.Stack)
	if !ok {
		http.Error(w, "Deployment busy; no operation sent", http.StatusConflict)
		return
	}
	defer release()
	if review.StopSource == "" || h.manualStopSource(p.Stack) != review.StopSource || !h.manualClear(p.Stack) {
		http.Error(w, "Manual Stop ownership changed or recovery is unresolved; no operation sent", http.StatusConflict)
		return
	}
	ctx, cancel := context.WithTimeout(lease, 6*time.Minute)
	defer cancel()
	record, enrollment, recordLease, err := h.acquireDeploymentTarget(ctx, p.Host, false)
	if err != nil {
		http.Error(w, "Managed Stop target unavailable; no operation sent", http.StatusConflict)
		return
	}
	defer recordLease.Close()
	ctx = context.WithValue(ctx, deploymentEnrollmentKey{}, enrollment)
	if targetDigest(record) != review.TargetDigest || h.deploymentCredentialRevision(ctx, record) != review.CredentialRevision {
		http.Error(w, "Managed Stop target or custody changed; no operation sent", http.StatusConflict)
		return
	}
	c, epoch, err := h.openDeploymentSession(ctx, record, review.CredentialRevision)
	if err != nil {
		http.Error(w, "Managed Stop target unavailable; no operation sent", http.StatusConflict)
		return
	}
	defer c.Close()
	intent := store.ManualDeploymentIntent{Host: p.Host, Target: review.TargetDigest, Stack: p.Stack, Mode: "stop", Request: p.ID, PriorRequest: review.PriorRequestID, Journal: review.Journal, Selection: review.Selection}
	intents, ok := h.stacks.(store.ManualDeploymentStore)
	if !ok || !h.manualStopPredecessor(intent) || h.manualStopSource(p.Stack) != review.StopSource || ctx.Err() != nil || intents.SaveManualIntent(intent) != nil {
		http.Error(w, "Durable manual Stop ownership or recovery unavailable; no operation sent", http.StatusConflict)
		return
	}
	status, err := h.observeTarget(ctx, ExecutionMetadata{Host: record.ID, Target: targetDigest(record), Stack: p.Stack, Action: "stop", Request: p.ID, RuntimeOnly: true}, func() (agentclient.DeploymentStatus, error) {
		return c.ApplyLifecycle(ctx, epoch, p.Stack, "stop", review.Selection, p.ID, review.PriorRequestID, review.Journal)
	})
	if code, refused := refusalFrom(err); refused {
		p.Refused, p.Error = code, refusalMessage(code)
		if !closeRefusedIntent(intents, intent, code) {
			p.Error += " Recovery storage could not be updated; the stack remains blocked."
		}
	} else if err == nil && status.Action == "stop" {
		p.Status = &status
	} else {
		p.Error = "Stop not confirmed. Look up this exact request before taking further action. No retry was sent."
		p.JournalCapacityLow = err == agentclient.ErrJournalCapacity
	}
	h.render(w, p)
}
