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
	// State is deployed, progress, unknown, never, removed or unavailable. Show
	// is false when nothing can be said (no ledger, no source history, Git or remote).
	State  string
	Show   bool
	Number int // deployed rN; 0 unless a revision is known
	// Label is the status-line text; Ahead is the optional "rM not deployed" text.
	Label, Ahead string
	// Note is visible secondary text (the reason for unknown, or the previous
	// revision while a deploy is in progress). Qualifier is a visible
	// "last deploy failed" tag beside a deployed marker.
	Note, Qualifier string
	// At is when the deciding record finished; zero when not applicable.
	At time.Time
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
	// Secret-bound deploys run through the broker, which this ledger does not
	// record, so no revision can be stated for them.
	if sb := h.stackSecretBindings(st.Name); len(sb.Scopes) > 0 || (sb.Available && sb.Unavailable) {
		return deployedRevision{State: "unknown", Show: true, Label: "deployed revision unknown",
			Note: "This stack uses secret bindings; those deployments are not recorded in local attempt history."}
	}
	records, err := h.localAttempts.List(st.Name, st.CreatedAt)
	if err != nil {
		return deployedRevision{State: "unavailable", Show: true, Label: "deployed revision unavailable",
			Note: "Local attempt history could not be read. No deployed revision can be stated."}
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
	out := deployedRevision{Show: true, At: d.At}
	switch d.State {
	case localattempts.DeployedRevision:
		n := slices.Index(lineage, d.Revision) + 1
		if n == 0 {
			out.State, out.Label, out.At = "unknown", "deployed revision unknown", time.Time{}
			out.Note = "The recorded deployed revision is not in this stack's retained history, or history could not be read."
			break
		}
		out.State, out.Number, out.ID = "deployed", n, d.Revision
		out.Label = fmt.Sprintf("deployed r%d", n)
		switch {
		case n != head:
			out.Ahead = fmt.Sprintf("r%d not deployed", head)
		case currentKnown && edited:
			out.Ahead = "unretained edits not deployed"
		}
	case localattempts.DeployedUnknown:
		out.State, out.Label, out.Note, out.At = "unknown", "deployed revision unknown", d.Reason, time.Time{}
	case localattempts.DeployedRemoved:
		out.State, out.Label = "removed", "not deployed (removed)"
	default:
		out.State, out.Label = "never", "never deployed"
	}
	switch {
	case d.InProgress:
		// The older record is history while a newer launch is running.
		prev := ""
		if out.Number > 0 {
			prev = fmt.Sprintf("last deployed r%d", out.Number)
		}
		out = deployedRevision{Show: true, State: "progress", Label: d.InProgressAction + " in progress", Note: prev, At: d.InProgressAt}
		if d.InProgressAction == "deploy" {
			out.Label = "deploy in progress"
		}
	case d.LastFailed && (out.State == "deployed" || out.State == "never" || out.State == "removed"):
		out.Qualifier = "last deploy failed"
	}
	return out
}
