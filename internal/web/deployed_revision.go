package web

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/umayr/brine/internal/localattempts"
	"github.com/umayr/brine/internal/store"
)

// deployedRevision is what the stack header and History tab say about the
// source revision a local stack was last deployed from. It is derived from
// Brine's own local attempt ledger, never from live containers or a receipt.
type deployedRevision struct {
	// State is deployed, unknown, never, removed or unavailable. Show is false
	// when nothing can be said (no ledger, no source history, Git or remote).
	State  string
	Show   bool
	Number int // deployed rN; 0 unless State is deployed
	// Label is the status-line text; Ahead is the optional "rM not deployed" text.
	Label, Ahead, Detail string
	// ID is the deployed revision ID, used to mark the History row.
	ID string
}

// RetainedRevisionOf names the retained revision whose files exactly match the
// workspace right now, or "" when the workspace has unretained edits, no
// retained revision, or the lineage cannot be verified. The API records it when
// a deploy launches; it is never inferred afterwards.
func (h *Handler) RetainedRevisionOf(ctx context.Context, st *store.Stack) string {
	if h.sourceHistory == nil || st == nil || st.Git != nil {
		return ""
	}
	view, err := h.sourceHistory.workspace.ReviewSource(ctx, st.Name)
	if err != nil || len(view.Revisions) == 0 {
		return ""
	}
	if _, changed, err := h.sourceHistory.checkpointHead(view); err != nil || changed {
		return ""
	}
	return view.Revisions[len(view.Revisions)-1]
}

func (h *Handler) pendingAfter() time.Duration {
	if h.deployTimeout > 0 {
		return h.deployTimeout + time.Minute
	}
	return 15 * time.Minute
}

func (h *Handler) deployedRevision(ctx context.Context, st *store.Stack) deployedRevision {
	if h.localAttempts == nil || h.sourceHistory == nil || st == nil || st.Git != nil || h.remoteEnabled {
		return deployedRevision{}
	}
	records, err := h.localAttempts.List(st.Name, st.CreatedAt)
	if err != nil {
		return deployedRevision{State: "unavailable", Show: true, Label: "deployed revision unavailable",
			Detail: "Local attempt history could not be read. No deployed revision can be stated."}
	}
	d := localattempts.DeriveDeployed(records, time.Now().UTC(), h.pendingAfter())
	// Current source: the retained head, and whether files changed since it.
	head, edited, currentKnown := 0, false, false
	var lineage []string
	if view, err := h.sourceHistory.workspace.ReviewSource(ctx, st.Name); err == nil {
		lineage = view.Revisions
		head = len(lineage)
		if head > 0 {
			if _, changed, err := h.sourceHistory.checkpointHead(view); err == nil {
				edited, currentKnown = changed, true
			}
		}
	}
	exact := d.At.UTC().Format(time.RFC3339)
	out := deployedRevision{Show: true}
	switch d.State {
	case localattempts.DeployedRevision:
		n := slices.Index(lineage, d.Revision) + 1
		if n == 0 {
			out.State, out.Label = "unknown", "deployed revision unknown"
			out.Detail = "The recorded deployed revision is not in this stack's retained history, or history could not be read."
			return out
		}
		out.State, out.Number, out.ID = "deployed", n, d.Revision
		out.Label = fmt.Sprintf("deployed r%d", n)
		out.Detail = fmt.Sprintf("Dill returned without an error for a deploy of r%d at %s.", n, exact)
		if h.webhooks != nil {
			out.Detail += " Webhook-started deploys are not recorded here."
		}
		switch {
		case n != head:
			out.Ahead = fmt.Sprintf("r%d not deployed", head)
		case currentKnown && edited:
			out.Ahead = "unretained edits not deployed"
		}
	case localattempts.DeployedUnknown:
		out.State, out.Label, out.Detail = "unknown", "deployed revision unknown", d.Reason
	case localattempts.DeployedRemoved:
		out.State, out.Label = "removed", "not deployed (removed)"
		out.Detail = fmt.Sprintf("The last Down or Teardown returned without an error at %s.", exact)
	default:
		out.State, out.Label = "never", "never deployed"
		out.Detail = "No deploy from Brine has returned without an error for this stack."
	}
	return out
}
