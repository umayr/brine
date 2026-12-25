package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
)

type hostRecordView struct {
	Stack, HostName, RequestID string
	Action, Fallback           string
	Job                        string
	Retry                      bool
	CSRF                       string
	State, Outcome, Reason     string
	Label, Tone                string
	// Words and Why are how a request that did not simply succeed ended, as
	// every page says it, and why.
	Words, Why string
	// Done is the line a request that succeeded is told with.
	Done             string
	Source, Revision string
	Actor            string
	// PlannedBy is who planned what Actor approved, where a second person was
	// needed.
	PlannedBy            string
	CreatedAt, UpdatedAt time.Time
	Resources            []hostResourceRow
	// Output is what failed jobs and unready containers last wrote. It is set
	// only when one request is opened, and is stored nowhere.
	Output []hostdeploy.Output
	// Checks and Detail are what Dill declined the request with.
	Checks                    []hostCheck
	Detail                    string
	Unresolved                bool
	Poll                      bool
	CanCancel, CanAcknowledge bool
	CanFence                  bool
	Cancelling                bool
	Acknowledged, Fenced      bool
	TakeOver                  bool
	NoRollback                string
	// Note explains what is not known. It is never empty for an unresolved or
	// unavailable record.
	Note string
	// Unavailable is set when Dill could not be asked just now.
	Unavailable string
	// Changes is what the deploy changed; GoBackName what going back to it goes
	// to.
	Changes    []string
	GoBackName string
	// CanGoBack offers this deploy's version again; GoBackMissing says why an
	// earlier successful one cannot be.
	CanGoBack     bool
	GoBackMissing string
	// RolledBack is hostdeploy.RolledBack or RollbackUncertain for a request with
	// rollback that ended so.
	RolledBack hostdeploy.RollbackState
	// SaveNotes say what a failed or unknown save left. ConfirmStopped words
	// the acknowledgement as a command that no longer runs.
	SaveNotes      []string
	ConfirmStopped bool
	// RemovalNotes say which expired snapshots were not, or perhaps not, deleted.
	RemovalNotes []string
	// Restored says what a restore that worked leaves behind.
	Restored string
	// KeptImages counts the images left on purpose, which are not listed.
	KeptImages int
	// Compact shows a settled record of the history as one line.
	Compact bool
}

func fallbackText(f hostdeploy.Fallback) string {
	switch f {
	case hostdeploy.FallbackSource:
		return "Brine could not read this stack's files, so the host found its containers by their labels, without the project. No hooks run and no dependency order is known."
	case hostdeploy.FallbackEvaluate:
		return "The host could not evaluate this stack's files, so it found its containers by their labels, without the project. No hooks run and no dependency order is known."
	case hostdeploy.FallbackHeld:
		return "An agent wrote this stack's files, or its repository moved, and nobody has applied a plan of them yet, so nothing reads them: the host found the stack's containers by their labels, without the project. No hooks run and no dependency order is known."
	}
	return ""
}

// recordView is what a page says of rec. records are those of its stack, or nil
// when they cannot be read, which leaves what changed unsaid.
func (h *deployPages) recordView(rec *hostdeploy.Record, records []*hostdeploy.Record, csrf string) *hostRecordView {
	v := &hostRecordView{
		Stack: rec.Stack, HostName: h.hostName(rec.Host), RequestID: rec.RequestID, CSRF: csrf,
		Action: actionLabel(rec.ActionName()), Fallback: fallbackText(rec.Fallback),
		State: string(rec.State), Outcome: string(rec.Outcome), Reason: string(rec.Reason), Source: rec.Source, Revision: rec.Revision,
		Actor: rec.Actor, CreatedAt: rec.CreatedAt, UpdatedAt: rec.UpdatedAt, Unresolved: rec.Unresolved(),
		Acknowledged: rec.Acknowledged, Fenced: rec.Fenced, TakeOver: rec.TakeOver, Cancelling: rec.CancelRequestedAt != nil && rec.Unresolved(),
		NoRollback: rec.NoRollback,
	}
	if rec.ApprovedBy != "" {
		v.PlannedBy = plannerName(rec)
	}
	v.Job, v.Retry = rec.Job()
	if records != nil {
		v.Changes = changesOf(rec, records)
		v.GoBackName = goBackName(rec, records)
	}
	if rec.GoBack != "" {
		v.Action = capitalize(recordAction(rec))
	}
	if choice := rec.Recover(); choice != "" {
		v.Action = "Recover " + string(choice) + " containers"
	}
	if rec.DeletesData() {
		v.Action = "Teardown and delete data"
	}
	v.RolledBack = rec.RollbackState()
	if res := hostdeploy.ResultOf(rec); res != nil {
		v.Checks, _, _ = hostChecks(res.GetChecks())
		// Dill's own words for why nothing ran, such as an image that is no
		// longer on the host.
		v.Detail = res.GetDetail()
		for _, r := range res.GetResources() {
			row := hostResourceRow{Kind: r.GetResource().GetKind(), Name: r.GetResource().GetName(), Verb: r.GetVerb(), State: r.GetState(), Reason: r.GetReason(), Detail: r.GetDetail()}
			if row.Kind == "image" && row.State == "kept" {
				v.KeptImages++
				continue
			}
			if row.Kind == "snapshot" {
				row.Name, row.State = r.GetResource().GetService(), hostdeploy.SnapshotWord(row.Verb, row.State)
				if row.Verb == "keep" && row.State == "kept" {
					row.Verb, row.State = "expire", "expired"
					row.Detail = fmt.Sprintf("Snapshot %.8s is older than the stack file keeps. Its data is still stored; it may no longer be restorable.", r.GetResource().GetName())
				} else if row.Verb == "remove" {
					row.Detail = strings.TrimSuffix("Snapshot "+r.GetResource().GetName()+". "+row.Detail, " ")
				}
			}
			// What the paragraph above the rows says is not said again in them.
			if len(v.Checks) == 0 && strings.Contains(v.Detail, row.Detail) {
				row.Detail = ""
			}
			v.Resources = append(v.Resources, row)
		}
	}
	switch {
	case rec.State == hostdeploy.StateReviewed:
		v.Label, v.Tone = "Reviewed, not sent", "neutral"
	case rec.State == hostdeploy.StateSending && !rec.Fenced:
		v.Label, v.Tone = "Sent, no answer yet", "unknown"
		v.Note = "Brine sent the request and has not read the host's record of it. It is not sent again. The outcome is unknown until the host answers."
		v.CanFence, v.CanCancel = true, true
	case rec.Fenced:
		v.Label, v.Tone = "Never ran (fenced)", "neutral"
		v.Note = "The host refuses this request ID from now on. Nothing was changed by it."
	case rec.Outcome == hostdeploy.OutcomeRunning:
		v.Label, v.Tone = "Running", "run"
		v.CanCancel = true
	case rec.Outcome == hostdeploy.OutcomeSucceeded:
		v.Label, v.Tone, v.Done = "Succeeded", "ok", doneWords(rec.ActionName())
	case rec.Outcome == hostdeploy.OutcomeDeclined:
		v.Label, v.Tone = "Declined", "warn"
		v.Note = "The host refused the request before changing anything."
		if rec.Reason == "check_failed" {
			v.Note = "A check failed on the host, so nothing was changed. Images may have been pulled."
		}
		if hostdeploy.HeldByRemoval(rec) {
			v.Note = HeldByRemovalNote
		}
	case rec.Outcome == hostdeploy.OutcomeCancelled:
		v.Label, v.Tone = "Cancelled", "warn"
	case rec.Outcome == hostdeploy.OutcomeFailed:
		v.Label, v.Tone = "Failed", "err"
	case rec.Outcome == hostdeploy.OutcomeUnknown:
		v.Label, v.Tone = "Unknown", "unknown"
		v.Note = "The host cannot tell what happened on the engine. The stack stays blocked until someone inspects it and acknowledges. The outcome stays unknown."
		v.CanAcknowledge = !rec.Acknowledged
	default:
		v.Label, v.Tone = string(rec.Outcome), "unknown"
	}
	switch v.RolledBack {
	case hostdeploy.RolledBack:
		v.Label, v.Tone = v.Label+" · previous containers restored", "err"
		v.Note = rolledBackNote(rec)
	case hostdeploy.RollbackUncertain:
		v.Note = rollbackUncertainNote(rec) + " The stack stays blocked until someone inspects it and acknowledges."
	}
	if v.RemovalNotes = RemovalNotes(rec); len(v.RemovalNotes) > 0 && rec.Outcome == hostdeploy.OutcomeSucceeded {
		v.Label, v.Tone = "Succeeded · expired snapshot not deleted", "warn"
		if slices.ContainsFunc(hostdeploy.SnapshotResults(rec), func(x hostdeploy.SnapshotResult) bool { return x.State == "remove_unknown" }) {
			v.Label = "Succeeded · snapshot removal unknown"
		}
	}
	v.Words, v.Why = outcomeWords(rec), v.Note
	switch rec.Outcome {
	case hostdeploy.OutcomeSucceeded:
		v.Words += strings.TrimPrefix(v.Label, "Succeeded")
	case hostdeploy.OutcomeDeclined, hostdeploy.OutcomeFailed, hostdeploy.OutcomeCancelled:
		if len(v.Checks) == 0 { // they are listed below with what to do
			v.Why = outcomeReason(rec)
		}
	}
	if v.Note == v.Why {
		v.Note = ""
	}
	if strings.Contains(v.Why, sentence(v.Detail)) {
		v.Detail = ""
	}
	v.SaveNotes, v.ConfirmStopped = saveNotes(rec)
	v.Restored = RestoredNote(rec)
	if len(rec.Restores()) > 0 {
		v.Action = "Restore data"
	} else if len(rec.Accepts()) > 0 {
		v.Action = rec.DataAction()
	}
	v.Poll = v.Unresolved
	return v
}

// rolledBackNote says what a request with rollback left when the previous
// containers are back.
func rolledBackNote(rec *hostdeploy.Record) string {
	what := "failed"
	if rec.Outcome == hostdeploy.OutcomeCancelled {
		what = "was cancelled"
	}
	return "The update " + what + " and the previous containers are back. Data is not restored: what the new version wrote stays."
}

// rollbackUncertainNote says what a request with rollback left when its outcome
// is unknown. There are previous containers to speak of only when it was to
// replace some.
func rollbackUncertainNote(rec *hostdeploy.Record) string {
	if !rec.Replaces() {
		return "The outcome is unknown: the host cannot tell what happened on the engine. Inspect the containers."
	}
	note := "The outcome is unknown: the host cannot tell whether the previous containers are all back. Data is not restored. Inspect the containers."
	if rec.RootlessPodman {
		note += " On rootless Podman, AppArmor can cause this by reporting a failed clean-up although the containers are back."
	}
	return note
}

// refusedSecretFiles names the files behind a "secret_file_unavailable"
// refusal with the status the host reported, such as "db-password (owner_mismatch)".
func refusedSecretFiles(r *agentapi.Refusal) string {
	var names []string
	for _, s := range r.GetSecrets() {
		status := s.GetStatus()
		if status == "" {
			status = "unavailable"
		}
		names = append(names, s.GetGrant().GetName()+" ("+status+")")
	}
	return strings.Join(names, ", ")
}

// tooNewFor says what of the recipe an older agent refuses, or "": its Dill
// answers a property from after it as an unknown one, in these words.
func tooNewFor(r *agentapi.Refusal) string {
	if hostdeploy.Reason(r.GetReason()).Base() != "invalid_config" {
		return ""
	}
	for property, what := range map[string]string{
		"remove": "a remove command for expired snapshots",
		"gpus":   "a service with GPUs",
	} {
		words := fmt.Sprintf("unknown property %q", property)
		if strings.Contains(r.GetDetail(), words) ||
			slices.ContainsFunc(r.GetDiagnostics(), func(d *agentapi.Diagnostic) bool { return strings.Contains(d.GetMessage(), words) }) {
			return what
		}
	}
	return ""
}

func (h *deployPages) hostStatus(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, false)
	if !ok {
		return
	}
	id := r.URL.Query().Get("request")
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	host, _ := h.Deploys.Host(stack)
	rec, _, err := h.Deploys.Requests.Refresh(ctx, stack.Name, id, host)
	h.writeRecord(w, r, rec, err)
}

// limit takes from a record what the account may not do with it: cancelling and
// going back are a deployer's, and settling an unknown outcome is an owner's.
func (v *hostRecordView) limit(m may) {
	v.CanCancel = v.CanCancel && m.CanRun()
	v.CanGoBack = v.CanGoBack && m.CanRun()
	v.CanFence = v.CanFence && m.CanOwn()
	v.CanAcknowledge = v.CanAcknowledge && m.CanOwn()
}

func (h *deployPages) writeRecord(w http.ResponseWriter, r *http.Request, rec *hostdeploy.Record, err error) {
	if rec == nil {
		if errors.Is(err, hostdeploy.ErrNotFound) {
			http.Error(w, "Request not found", http.StatusNotFound)
			return
		}
		h.hostNotice(w, r, h.hostMessage(err))
		return
	}
	records, _ := h.Deploys.Records(rec.Stack)
	v := h.recordView(rec, records, h.csrf(r))
	v.limit(mayOf(r))
	if err != nil {
		n := h.hostMessage(err)
		v.Unavailable = n.Title + ". " + n.Text
	}
	if !rec.Unresolved() {
		v.Output = h.Deploys.Requests.Output(r.Context(), rec)
	}
	h.render(w, "host-record", v)
}

func (h *deployPages) hostRecordAction(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stack, ok := h.hostAccess(w, r, true)
		if !ok {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
		if r.ParseForm() != nil {
			http.Error(w, "Invalid request", http.StatusBadRequest)
			return
		}
		id := r.PostFormValue("request")
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		var rec *hostdeploy.Record
		var err error
		switch action {
		case "cancel":
			rec, err = h.Deploys.Requests.Cancel(ctx, stack.Name, id)
		case "acknowledge":
			rec, err = h.Deploys.Requests.Acknowledge(ctx, stack.Name, id)
		case "fence":
			rec, err = h.Deploys.Requests.Fence(ctx, stack.Name, id)
		case "discard":
			// Another person's waiting plan goes only from a page that showed
			// whose it is.
			if old, e := h.Deploys.Requests.Store.Load(stack.Name, id); e == nil && old.State == hostdeploy.StateReviewed && old.NeedsSecondPerson() &&
				stack.Approval != nil && stack.Approval.Required && old.PlannedBy != auth.By(r.Context()) {
				if r.PostFormValue("planned_by") != old.PlannedBy {
					h.hostNotice(w, r, hostNoticeData{Tone: "warn", Title: "Not discarded", Text: "This plan is " + personName(old.PlannedBy) + "'s and waits for approval. Show it from the stack page to discard it."})
					return
				}
				audit.NoteOption(r.Context(), "plan of "+old.PlannedBy)
			}
			if err = h.Deploys.Requests.Discard(stack.Name, id); err == nil {
				h.hostNotice(w, r, hostNoticeData{Tone: "neutral", Title: "Review discarded", Text: "Nothing was sent."})
				return
			}
		}
		h.writeRecord(w, r, rec, err)
	}
}

// historyEntry is a line of the History tab: a request that was sent, or a version
// of the files.
type historyEntry struct {
	At      time.Time
	Request *hostRecordView
	Version *versionRow
}

// historyPage is how many entries the History tab shows, and adds with each
// "Show older".
const historyPage = 50

func (h *deployPages) hostHistory(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, false)
	if !ok {
		return
	}
	all, err := h.Deploys.Requests.Store.ListSince(stack.Name, stack.CreatedAt)
	var unreadable *hostdeploy.UnreadableError
	if err != nil && !errors.As(err, &unreadable) {
		h.hostNotice(w, r, h.hostMessage(err))
		return
	}
	host, _ := h.Deploys.Host(stack)
	whole := all
	if unreadable != nil {
		whole = nil
	}
	data := struct {
		Stack, HostName string
		Rows            []*hostRecordView
		Blocking        *hostRecordView
		// Unreadable names the records that are not among Rows.
		Unreadable string
		// Refusals are the updates the stack's rule left to a person.
		Refusals       []ruleRefusal
		RefusalsUnread bool
		// Entries are the newest of Rows and of Versions, and Older how many to ask
		// for to see more. Versions is nil where the account is not shown any.
		Entries  []historyEntry
		Older    int
		Versions *versionList
		CanClear bool
	}{Stack: stack.Name, HostName: h.hostName(host)}
	if unreadable != nil {
		data.Unreadable = h.hostMessage(err).Text
	}
	for _, rec := range all {
		if rec.State == hostdeploy.StateReviewed {
			continue
		}
		// The heading names a host only while every request below went to it.
		if rec.Host != host {
			data.HostName = ""
		}
		if rec.Unresolved() && data.Blocking == nil {
			// Whoever opens the page first asks the host what became of it, so a
			// request that is running is not shown as unanswered.
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			fresh, _, err := h.Deploys.Requests.Refresh(ctx, stack.Name, rec.RequestID, host)
			cancel()
			if fresh != nil {
				rec = fresh
			}
			v := h.recordView(rec, whole, h.csrf(r))
			if err != nil {
				n := h.hostMessage(err)
				v.Unavailable = n.Title + ". " + n.Text
			}
			if rec.Unresolved() {
				data.Blocking = v
			} else {
				data.Rows = append(data.Rows, v)
			}
			continue
		}
		v := h.recordView(rec, whole, h.csrf(r))
		data.Rows = append(data.Rows, v)
	}
	refusals, err := h.updates.ruleRefusals(r.Context(), stack)
	data.Refusals, data.RefusalsUnread = refusals, err != nil
	h.offerGoBack(r.Context(), stack.Name, host, data.Rows)
	for _, v := range data.Rows {
		v.Compact = !v.CanAcknowledge
		v.limit(mayOf(r))
	}
	if data.Blocking != nil {
		data.Blocking.limit(mayOf(r))
	}
	for _, v := range data.Rows {
		data.Entries = append(data.Entries, historyEntry{At: v.CreatedAt, Request: v})
	}
	if stack.Git == nil && mayOf(r).CanRun() {
		versions := h.versions.versionsOf(r, stack, hostdeploy.RunningNow(whole), unreadable == nil)
		for i, v := range versions.Rows {
			data.Entries = append(data.Entries, historyEntry{At: v.At, Version: &versions.Rows[i]})
		}
		data.Versions, data.CanClear = &versions, versions.Clearable && mayOf(r).CanOwn()
	}
	slices.SortStableFunc(data.Entries, func(a, b historyEntry) int { return b.At.Compare(a.At) })
	show, _ := strconv.Atoi(r.URL.Query().Get("show"))
	if show = max(show, historyPage); len(data.Entries) > show {
		data.Entries, data.Older = data.Entries[:show], show+historyPage
	}
	h.render(w, "host-history", data)
}
