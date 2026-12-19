package web

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/localattempts"
	"github.com/umayr/brine/internal/store"
)

// deployedRevision is what the stack header and History tab say about the
// source revision a stack was last deployed from. It is derived from Brine's
// own local attempt ledger and deploy records, never from live containers or a
// receipt.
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
	if h.sourceHistory == nil || st == nil || st.Git != nil || h.remoteEnabled {
		return deployedRevision{}
	}
	// The runner's ledger knows this machine; the deploy records know the host
	// that deploys the stack now, Brine's own agent included. Both are read and
	// one rule decides, so an unknown in either stays unknown.
	ledger := st.Host == "" && h.localAttempts != nil
	host, hosted := h.deployHost(st)
	if !ledger && !hosted {
		return deployedRevision{}
	}
	var records []localattempts.Record
	if ledger {
		rows, err := h.localAttempts.List(st.Name, st.CreatedAt)
		if err != nil {
			return deployedRevision{State: "unavailable", Show: true, Label: "deployed revision unavailable",
				Note: "Local attempt history could not be read. No deployed revision can be stated."}
		}
		records = rows
	}
	if hosted {
		recs, err := h.hostDeploy.Store.List(st.Name)
		if err != nil {
			return deployedRevision{State: "unavailable", Show: true, Label: "deployed revision unavailable",
				Note: "Deploy records could not be read. No deployed revision can be stated."}
		}
		// Records outlive a deleted stack; one made before this stack was is
		// another stack's, as the ledger's registration check says for it.
		mine := recs[:0:0]
		for _, rec := range recs {
			if !rec.CreatedAt.Before(st.CreatedAt) {
				mine = append(mine, rec)
			}
		}
		records = append(records, hostAttempts(mine, host)...)
		slices.SortStableFunc(records, func(a, b localattempts.Record) int { return b.StartedAt.Compare(a.StartedAt) })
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

// hostAttempts puts the deploy records for host in the ledger's terms, so that
// one rule decides the deployed revision from both. Only up, down, teardown
// and their outcomes count. A request Dill declined or fenced changed nothing. A revision
// is kept only from a workspace record, where it is the retained revision the
// files were read from; any other success leaves the revision unknown.
func hostAttempts(recs []*hostdeploy.Record, host string) []localattempts.Record {
	var out []localattempts.Record
	for _, rec := range recs {
		action := ""
		switch rec.ActionName() {
		case hostdeploy.ActionUp:
			action = "deploy"
		case hostdeploy.ActionDown:
			action = "down"
		case hostdeploy.ActionTeardown:
			action = "teardown" // a removal, as in the ledger
		}
		if action == "" || rec.Host != host || rec.State == hostdeploy.StateReviewed || rec.Fenced || rec.Outcome == hostdeploy.OutcomeDeclined {
			continue
		}
		a := localattempts.Record{ID: rec.RequestID, Input: localattempts.Input{Stack: rec.Stack, Actor: rec.Actor, Action: action}, StartedAt: rec.CreatedAt}
		if rec.SentAt != nil {
			a.StartedAt = *rec.SentAt
		}
		if rec.Source == "workspace" {
			a.Input.SourceRevision = rec.Revision
		}
		switch rec.Outcome {
		case "", hostdeploy.OutcomeRunning:
			a.State = localattempts.Pending
		case hostdeploy.OutcomeSucceeded:
			a.State, a.FinishedAt = localattempts.ReturnedOK, rec.UpdatedAt
		case hostdeploy.OutcomeFailed, hostdeploy.OutcomeCancelled:
			a.State, a.FinishedAt = localattempts.ReturnedError, rec.UpdatedAt
			a.Operation = &localattempts.Operation{ID: rec.RequestID, Outcome: rec.Outcome, Effects: resultEffects(rec.Result)}
			if a.Operation.Effects == "unknown" {
				a.State = localattempts.Unknown
			}
		default: // unknown, acknowledged or not, and any word Dill adds later
			a.State, a.FinishedAt = localattempts.Unknown, rec.UpdatedAt
		}
		out = append(out, a)
	}
	return out
}

// resultEffects reads what a request that did not succeed did to the engine
// from Dill's per-resource states. Only not_attempted and kept mean a resource
// was left alone: a failed one may have changed the engine before it failed (a
// recreate that removed the old container), so it counts as done. Unknown, a
// state Dill adds later and an unreadable result are unknown.
func resultEffects(raw json.RawMessage) string {
	var res agentapi.DeployResult
	if len(raw) == 0 || protojson.Unmarshal(raw, &res) != nil {
		return "unknown"
	}
	effects := "none"
	for _, r := range res.GetResources() {
		switch r.GetState() {
		case "not_attempted", "kept":
		case "done", "failed":
			effects = "partial"
		default:
			return "unknown"
		}
	}
	return effects
}
