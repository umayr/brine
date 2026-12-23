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
	"github.com/umayr/brine/internal/store"
)

// deployedRevision is what the stack header and History tab say about the
// source revision a stack was last deployed from. It is derived from the deploy
// records of the stack's host, Brine's own agent included, never from live
// containers or a receipt.
type deployedRevision struct {
	// State is deployed, progress, unknown, never, removed or unavailable. Show
	// is false when nothing can be said (no source history, Git or remote).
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
	if h.sourceHistory == nil || st == nil || st.Git != nil {
		return deployedRevision{}
	}
	// The deploy records of the host that deploys the stack now, Brine's own
	// agent included, decide it.
	host, hosted := h.deployHost(st)
	if !hosted {
		return deployedRevision{}
	}
	d, err := h.deployState(st, host)
	if err != nil {
		return deployedRevision{State: "unavailable", Show: true, Label: "deployed revision unavailable",
			Note: "Deploy records could not be read. No deployed revision can be stated."}
	}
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
	case deployedAt:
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
	case deployedUnknown:
		out.State, out.Label, out.Note, out.At = "unknown", "deployed revision unknown", d.Reason, time.Time{}
	case deployedRemoved:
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

// deployState decides the stack's deployed marker from the deploy records of
// host.
func (h *Handler) deployState(st *store.Stack, host string) (deployed, error) {
	mine, err := h.hostDeploy.Store.ListSince(st.Name, st.CreatedAt)
	if err != nil {
		return deployed{}, err
	}
	return deployStateOf(mine, host, h.pendingAfter()), nil
}

// deployStateOf is deployState over records already read.
func deployStateOf(mine []*hostdeploy.Record, host string, pendingAfter time.Duration) deployed {
	attempts := hostAttempts(mine, host)
	slices.SortStableFunc(attempts, func(a, b deployAttempt) int { return b.StartedAt.Compare(a.StartedAt) })
	d := deriveDeployed(attempts, time.Now().UTC(), pendingAfter)
	var newest *hostdeploy.Record
	for _, rec := range mine {
		// A job changes neither what is deployed nor whether it is stopped.
		if rec.Host != host || rec.State == hostdeploy.StateReviewed || rec.ActionName() == hostdeploy.ActionJob {
			continue
		}
		if newest == nil || sentAt(rec).After(sentAt(newest)) {
			newest = rec
		}
	}
	if newest != nil {
		d.Newest = newest.RequestID
		d.Stopped = d.Last != nil && newest != d.Last && newest.ActionName() == hostdeploy.ActionStop && sentAt(newest).After(sentAt(d.Last))
	}
	return d
}

// sentAt is when a request was sent, or made when that was not kept.
func sentAt(rec *hostdeploy.Record) time.Time {
	if rec.SentAt != nil {
		return *rec.SentAt
	}
	return rec.CreatedAt
}

// hostAttempts puts the deploy records for host in the terms deriveDeployed
// decides by. Only up, update, down, teardown, recover and their outcomes
// count. A request Dill declined or fenced changed nothing, and neither did an
// update whose previous containers it reports back. A revision is kept only
// from a workspace record, where it is the retained revision the files were
// read from; any other success leaves the revision unknown.
func hostAttempts(recs []*hostdeploy.Record, host string) []deployAttempt {
	var out []deployAttempt
	for _, rec := range recs {
		action := ""
		switch rec.ActionName() {
		case hostdeploy.ActionUp, hostdeploy.ActionUpdate:
			action = "deploy"
		case hostdeploy.ActionDown:
			action = "down"
		case hostdeploy.ActionTeardown:
			action = "teardown" // a removal
		case hostdeploy.ActionRecover:
			action = "recover"
		}
		if action == "" || rec.Host != host || rec.State == hostdeploy.StateReviewed || rec.Fenced || rec.Outcome == hostdeploy.OutcomeDeclined {
			continue
		}
		a := deployAttempt{Action: action, StartedAt: rec.CreatedAt, Record: rec}
		if rec.SentAt != nil {
			a.StartedAt = *rec.SentAt
		}
		if rec.Source == "workspace" {
			a.Revision = rec.Revision
		}
		switch rec.Outcome {
		case "", hostdeploy.OutcomeRunning:
			a.State = attemptPending
		case hostdeploy.OutcomeSucceeded:
			a.State, a.FinishedAt = attemptOK, rec.UpdatedAt
		case hostdeploy.OutcomeFailed, hostdeploy.OutcomeCancelled:
			a.State, a.FinishedAt, a.Effects = attemptError, rec.UpdatedAt, resultEffects(rec.Result)
			if a.Effects == "unknown" {
				a.State = attemptUnknown
			}
		default: // unknown, acknowledged or not, and any word Dill adds later
			a.State, a.FinishedAt = attemptUnknown, rec.UpdatedAt
		}
		if rec.RollbackState() == hostdeploy.RolledBack {
			a.State, a.Effects = attemptError, "none"
		}
		out = append(out, a)
	}
	return settleRecovers(out)
}

// settleRecovers applies each recover that succeeded to what was before it, and
// leaves attempts without one as they are.
func settleRecovers(attempts []deployAttempt) []deployAttempt {
	succeeded := func(a deployAttempt) bool { return a.Action == "recover" && a.State == attemptOK }
	if !slices.ContainsFunc(attempts, succeeded) {
		return attempts
	}
	// Oldest first: a recover is about the request before it.
	slices.SortStableFunc(attempts, func(a, b deployAttempt) int { return a.StartedAt.Compare(b.StartedAt) })
	var out []deployAttempt
	for _, a := range attempts {
		if succeeded(a) {
			out = recovered(out, a)
		} else {
			out = append(out, a)
		}
	}
	return out
}

// recovered applies a recover that succeeded to the attempts before it, oldest
// first. It can say what runs only when the request just before it is Brine's
// own update with rollback that did not end cleanly, and that update created no
// container anew. Keeping the previous containers then leaves what was there
// before it. Keeping the current ones is that update only if every container it
// was to replace had been. Anything else leaves the revision unknown.
func recovered(before []deployAttempt, a deployAttempt) []deployAttempt {
	unknown := a
	unknown.State = attemptUnknown
	n := len(before) - 1
	if n < 0 {
		return append(before, unknown)
	}
	last := before[n]
	if last.Action != "deploy" || last.State == attemptOK || !last.Record.Rollback() || last.Record.RollbackState() == hostdeploy.RolledBack {
		return append(before, unknown)
	}
	update, err := hostdeploy.PlanOf(last.Record)
	if err != nil {
		return append(before, unknown)
	}
	recovery, err := hostdeploy.PlanOf(a.Record)
	if err != nil {
		return append(before, unknown)
	}
	kept := map[string]bool{}
	for _, c := range recovery.GetChanges() {
		if c.GetVerb() == "keep" {
			kept[c.GetResource().GetService()] = true
		}
	}
	whole := true
	for _, c := range update.GetChanges() {
		if c.GetResource().GetKind() != "container" {
			continue
		}
		switch c.GetVerb() {
		case "create":
			return append(before, unknown)
		case "recreate":
			whole = whole && kept[c.GetResource().GetService()]
		}
	}
	switch a.Record.Recover() {
	case hostdeploy.RecoverPrevious:
		return before[:n]
	case hostdeploy.RecoverCurrent:
		if whole {
			before[n].State, before[n].FinishedAt = attemptOK, a.FinishedAt
			return before
		}
	}
	return append(before, unknown)
}

// resultEffects reads what a request that did not succeed did to the engine
// from Dill's per-resource states. Only not_attempted, kept, skipped and
// not_needed mean a resource was left alone: a failed one may have changed the engine before it failed (a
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
		case "not_attempted", "kept", "skipped", "not_needed":
		case "done", "failed":
			effects = "partial"
		default:
			return "unknown"
		}
	}
	return effects
}
