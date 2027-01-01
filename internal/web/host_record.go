package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/findings"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
)

// hostRecordView is one request as the pages tell it: a line, and what the line
// opens to.
type hostRecordView struct {
	Ref                        string
	Stack, HostName, RequestID string
	// In is "history" for the copy in the History tab, whose parts have other IDs
	// than those of the copy on the Overview.
	In string
	// Level is the line's mark: running, done, wrong or unknown. Words are the
	// line, and Clock the time beside it.
	Level, Words, Clock string
	// Began is set while the clock runs.
	Began time.Time
	// Blocks says why nothing else can be planned while this request is not
	// settled, and is "" once it is.
	Blocks string
	// Why is the reason in words, and Brief the main reason of a failure in one
	// line, which is seen without opening the line.
	Why, Brief string
	// Actor sent it at At. PlannedBy is who planned what Actor approved, where a
	// second person was needed, and OnHost where it went, where that differs.
	Actor, PlannedBy, OnHost string
	At                       time.Time
	// Course is what the request does or did, step by step, and Plan what it was
	// to change: only for an account that may plan, as it shows values.
	Course deployCourse
	Plan   *planDiff
	// Outcome, Reason and Detail are what the host said, as it said it.
	Outcome, Reason, Detail string
	Checks                  []hostCheck
	Resources               []hostResourceRow
	// KeptImages counts the images left on purpose, which are not listed.
	KeptImages int
	// Output is what failed jobs and unready containers last wrote. The host is
	// asked for it only when one request is read by itself, and it is stored
	// nowhere: ReadOutput says that it is still to be asked for.
	Output     []hostdeploy.Output
	ReadOutput bool
	// Ask has the page read the request again as soon as it is drawn, and Poll
	// go on doing so. Follows is whether its output can be read as it comes.
	Ask, Poll, Follows                  bool
	CanCancel, CanAcknowledge, CanFence bool
	// RunJob offers to run a job, where the host refused for one that has not
	// succeeded.
	RunJob                        bool
	Job                           string // the one that RunJob is asked for
	Acknowledged, TakeOver, Retry bool
	// PlanAgain are the values of a new plan of a request that a job kept from
	// being carried out, whose review cannot be sent again.
	PlanAgain map[string]string
	// Asked are the lines of the apps that said not now, and NotNow is the
	// dialog that goes ahead anyway, for the page that sent the request. The
	// lines are containers' own text.
	Asked  []string
	NotNow *notNowAsked
	// HasLogs is whether a failed request left containers whose logs tell more:
	// one that changed nothing left none of its own.
	HasLogs              bool
	Fallback, NoRollback string
	// Changes is what the deploy changed; GoBackName what going back to it goes
	// to.
	Changes    []string
	GoBackName string
	// changedVariables names the variables that differ. limit adds them to
	// Changes for an account that may be told.
	changedVariables []string
	// CanGoBack offers this deploy's version again; GoBackMissing says why an
	// earlier successful one cannot be.
	CanGoBack     bool
	GoBackMissing string
	// SaveNotes say what a failed or unknown save left. ConfirmStopped words
	// the acknowledgement as a command that no longer runs.
	SaveNotes      []string
	ConfirmStopped bool
	// RemovalNotes say which expired snapshots were not, or perhaps not, deleted.
	RemovalNotes []string
	// Restored says what a restore that worked leaves behind.
	Restored string
}

// ID is the record's element, and starts the IDs of its parts.
func (v *hostRecordView) ID() string { return cmp.Or(v.In, "host") + "-record-" + v.RequestID }

// Row is a settled request in the history: a line among others, without a tint.
func (v *hostRecordView) Row() bool { return v.In != "" && v.Blocks == "" }

// Seconds is what the clock shows while it runs.
func (v *hostRecordView) Seconds() int { return int(max(time.Since(v.Began), 0) / time.Second) }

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

// notKnown and stillBlocked are said of a request whose outcome is not known:
// beside the actions that wait for it, and in its own line.
const (
	notKnown     = "The outcome of the last deploy is not known."
	stillBlocked = "Nothing else is deployed here until this is known."
)

// recordView is what a page says of rec. records are those of its stack, or nil
// when they cannot be read, which leaves what changed unsaid.
func (h *deployPages) recordView(rec *hostdeploy.Record, records []*hostdeploy.Record) *hostRecordView {
	return h.recordViewNamed(rec, records, deploys.ImageRefs(records))
}

// recordViewNamed is recordView with deploys.ImageRefs of records, which a page
// with many views reads once: it decodes every record.
func (h *deployPages) recordViewNamed(rec *hostdeploy.Record, records []*hostdeploy.Record, refs map[[2]string]string) *hostRecordView {
	v := &hostRecordView{
		Stack: rec.Stack, Ref: h.refOf(rec.StackID, rec.Host, rec.Stack), HostName: h.hostName(rec.Host), RequestID: rec.RequestID, Fallback: fallbackText(rec.Fallback),
		Outcome: string(rec.Outcome), Reason: string(rec.Reason), Actor: rec.Actor, At: rec.Sent(),
		RunJob:       rec.Reason == host.ReasonJobRequired,
		Acknowledged: rec.Acknowledged, TakeOver: rec.TakeOver, NoRollback: rec.NoRollback, Restored: RestoredNote(rec),
		Course: courseOf(rec), Poll: rec.Unresolved() || rec.State == hostdeploy.StateReviewed, Follows: h.Deploys.Following(rec.StackID, rec.RequestID),
	}
	// A finished request keeps the name of its time; one still open is on the
	// host as it is called now.
	if !v.Poll && rec.HostName != "" {
		v.HostName = rec.HostName
	}
	if rec.ApprovedBy != "" {
		v.PlannedBy = plannerName(rec)
	}
	if records != nil {
		v.Changes, v.changedVariables = changesOf(rec, records)
		v.GoBackName = goBackName(rec, records)
	}
	if plan, err := hostdeploy.PlanOf(rec); err == nil {
		v.Plan = h.planDiff(rec, plan, refs)
	}
	_, v.Retry = rec.Job()
	v.readResult(rec)
	v.SaveNotes, v.ConfirmStopped = saveNotes(rec)
	v.RemovalNotes = RemovalNotes(rec)

	v.Level, v.Words = levelWrong, findings.OutcomeWords(rec)
	switch {
	case rec.NotNowDeclined() != nil:
		v.Level, v.Why = levelWaiting, findings.OutcomeReason(rec)
	case rec.State == hostdeploy.StateReviewed:
		v.Words, v.Why = "Not sent", "Brine has the plan and has not sent it. Plan again to apply it."
	case rec.Fenced:
		v.Why = "The host refuses this request from now on. It changed nothing."
	case rec.HostGone && !rec.Final():
		v.Level, v.Why = levelUnknown, "The stack was moved off this host before it answered, so how it ended stays unknown."
	case rec.Outcome == "" && !v.Follows:
		v.Level, v.Blocks = levelUnknown, notKnown
		v.Why = "Brine sent the request and has no answer of the host to it. It is not sent again. " + stillBlocked
		v.CanFence, v.CanCancel = true, true
	case rec.Outcome == "" || rec.Outcome == hostdeploy.OutcomeRunning:
		v.Level, v.Blocks = levelRunning, v.Course.Now().Words+". Wait for it to finish."
		v.Clock, v.Began = clock(time.Since(v.Course.Began)), v.Course.Began
		v.Words = v.Course.Now().Words
		v.CanCancel, v.CanFence = rec.CancelRequestedAt == nil, rec.Outcome == ""
		if !v.CanCancel {
			v.Words, v.Why = "Cancelling", "The host was asked to stop. It may still be at work."
		}
	case rec.Outcome == hostdeploy.OutcomeSucceeded:
		v.Level, v.Words, v.Clock = "done", doneWords(rec), v.Course.Took
		if len(v.RemovalNotes) > 0 {
			v.Level, v.Words = levelWrong, v.Words+", expired snapshot not deleted"
			if slices.ContainsFunc(hostdeploy.SnapshotResults(rec), func(x hostdeploy.SnapshotResult) bool { return x.State == "remove_unknown" }) {
				v.Level, v.Words = levelUnknown, doneWords(rec)+", snapshot removal unknown"
			}
		}
	case rec.Outcome == hostdeploy.OutcomeUnknown:
		v.Level, v.Why, v.CanAcknowledge = levelUnknown, findings.OutcomeReason(rec), !rec.Acknowledged
		if rec.Unresolved() {
			v.Blocks = notKnown
			v.Why += " " + stillBlocked
		}
	default:
		v.Why = findings.OutcomeReason(rec)
		if rec.Reason == hostdeploy.Reason("check_failed") && len(v.Checks) > 0 { // they are listed with what to do
			v.Why = "A check failed on the host, so nothing was changed. Images may have been pulled."
		}
	}
	if held := rec.JobsDeclined(); held != nil && !hostdeploy.IsJob(rec.ActionName()) {
		v.Why = jobsRunning(held.JobNames()) + " Nothing was changed."
		v.PlanAgain = planAgain(rec)
	}
	if held := rec.NotNowDeclined(); held != nil && !hostdeploy.IsJob(rec.ActionName()) {
		v.askedFirst(rec, held.Asked)
	}
	// A failure, not a wait: only the person who sent it is offered to go ahead.
	if rec.PlannedBy != hostdeploy.AutomaticPlanner {
		if failed := rec.FailedBeforeStop(); failed != nil {
			v.NotNow = newNotNowAsked(failed, anywayVerb(rec))
		}
	}
	if (v.Level == levelWrong || v.Level == levelWaiting) && rec.Outcome != hostdeploy.OutcomeSucceeded {
		v.Brief = v.mainReason(rec)
	}
	if strings.Contains(v.Why, sentence(v.Detail)) {
		v.Detail = ""
	}
	if strings.Contains(v.Why, v.Course.Reason) {
		v.Course.Reason = ""
	}
	v.HasLogs = v.Course.Reported() && findings.WhatIsLeft(rec) != "nothing changed"
	return v
}

// jobsRunning says which jobs are in the way.
func jobsRunning(jobs []string) string {
	switch len(jobs) {
	case 0:
		return "A job is running."
	case 1:
		return "Job " + jobs[0] + " is running."
	}
	return "Jobs " + strings.Join(jobs, ", ") + " are running."
}

// planAgain are what the page asks for to plan rec again, or nil where it does
// not say enough of what was asked: of some services, or of data.
func planAgain(rec *hostdeploy.Record) map[string]string {
	switch action := rec.ActionName(); action {
	case hostdeploy.ActionUp, hostdeploy.ActionUpdate, hostdeploy.ActionStart, hostdeploy.ActionStop,
		hostdeploy.ActionRestart, hostdeploy.ActionDown, hostdeploy.ActionTeardown:
		var req agentapi.DeployRequest
		if protojson.Unmarshal(rec.Request, &req) != nil || len(req.GetServices()) > 0 || req.GetDeleteVolumes() || len(rec.Restores())+len(rec.Accepts()) > 0 {
			return nil
		}
		values := map[string]string{"action": string(action)}
		if rec.GoBack != "" {
			values["goback"] = rec.GoBack
		}
		return values
	}
	return nil
}

// mainReason picks from what the line opens to, so it says nothing that an
// account could not read there, or "" when no reason is known.
func (v *hostRecordView) mainReason(rec *hostdeploy.Record) string {
	if rec.Reason == hostdeploy.Reason("check_failed") {
		for _, c := range v.Checks { // failures are first
			if c.Status == string(host.CheckFail) && c.Detail != "" {
				return sentence(strings.TrimSpace(c.Kind+" "+c.Name) + ": " + c.Detail)
			}
		}
	}
	if v.Course.Reason != "" { // names the service and how it ended
		return v.Course.Reason
	}
	if v.Why == findings.NoReason {
		return ""
	}
	first, _, more := strings.Cut(firstLine(v.Why), ". ")
	if more {
		first += "."
	}
	return first
}

// readResult takes in what the host reported of each thing.
func (v *hostRecordView) readResult(rec *hostdeploy.Record) {
	res := hostdeploy.ResultOf(rec)
	v.Checks, _, _ = hostChecks(res.GetChecks())
	// Dill's own words for why nothing ran, such as an image that is no longer
	// on the host.
	v.Detail, v.Job = res.GetDetail(), res.GetJob()
	for _, r := range res.GetResources() {
		row := hostResourceRow{Kind: r.GetResource().GetKind(), Name: r.GetResource().GetName(), Verb: r.GetVerb(), State: r.GetState(), Reason: r.GetReason(), Detail: r.GetDetail()}
		if row.Kind == "image" && row.State == "kept" {
			v.KeptImages++
			continue
		}
		if row.Kind == "job" && row.Verb == "run" && rec.ActionName() == hostdeploy.ActionJobStart {
			row.Verb = "start" // done is of the start, not of the run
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
		// What is said for the whole request is not said again in the rows.
		if len(v.Checks) == 0 && strings.Contains(v.Detail, row.Detail) {
			row.Detail = ""
		}
		v.Resources = append(v.Resources, row)
	}
}

// unanswered notes that the host could not be asked about the request just now.
// Late is that it has had no answer for so long that its outcome is not known.
func (v *hostRecordView) unanswered(rec *hostdeploy.Record, n hostNoticeData, late bool) {
	v.Course.lose()
	v.Level, v.Clock, v.Began, v.CanCancel = levelUnknown, "", time.Time{}, false
	why := strings.TrimSpace(n.Title + ". " + n.Text + " What is shown is the last answer Brine has.")
	switch {
	case rec.Outcome == hostdeploy.OutcomeUnknown:
		v.Why += " " + why
		return
	case late:
		v.Words = findings.OutcomeWords(rec)
	default:
		v.Words = "Connection lost, checking"
	}
	v.Why, v.Blocks = why+" "+stillBlocked, notKnown
}

// onlyConflicting is whether every file behind the refusal is one the recipe
// grants two ways, which no value of a secret settles.
func onlyConflicting(r *agentapi.Refusal) bool {
	return len(r.GetSecrets()) > 0 && !slices.ContainsFunc(r.GetSecrets(), func(s *agentapi.SecretState) bool {
		return s.GetStatus() != string(host.SecretConflictingGrants)
	})
}

// refusedSecretFiles names the files behind a "secret_file_unavailable"
// refusal with the status the host reported, such as "db-password (owner_mismatch)".
func refusedSecretFiles(r *agentapi.Refusal) string {
	var names []string
	for _, s := range r.GetSecrets() {
		status := s.GetStatus()
		switch status {
		case "":
			status = "unavailable"
		case string(host.SecretConflictingGrants):
			status = "granted with different uid, gid or mode"
		}
		names = append(names, s.GetGrant().GetName()+" ("+status+")")
	}
	return strings.Join(names, ", ")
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
	rec, _, err := h.Deploys.Requests.Refresh(ctx, stack.ID, id, host)
	h.writeRecord(w, r, rec, err)
}

// limit takes from a record what the account may not do with it: cancelling and
// going back are a deployer's, as is reading a plan, and settling an unknown
// outcome is an owner's. It adds what only a deployer is told: the names of the
// variables that changed.
func (v *hostRecordView) limit(m may) {
	if !m.CanRun() {
		v.Plan = nil // it shows values
	} else if len(v.changedVariables) > 0 {
		v.Changes[len(v.Changes)-1] = variablesChanged + ": " + strings.Join(v.changedVariables, ", ")
	}
	v.CanCancel = v.CanCancel && m.CanRun()
	v.RunJob = v.RunJob && m.CanRun()
	if !m.CanRun() {
		v.PlanAgain, v.NotNow = nil, nil
	}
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
		h.hostNotice(w, r, h.hostMessage(r.Context(), err))
		return
	}
	v := h.oneRecord(r, rec, err)
	if r.URL.Query().Get("in") == "history" {
		v.In = "history"
	}
	if !rec.Unresolved() {
		v.Output = h.Deploys.Requests.Output(r.Context(), rec)
	}
	h.render(w, "host-record", v)
}

// oneRecord is rec as this account is shown it. err is why its host could not be
// asked about it, if it was.
func (h *deployPages) oneRecord(r *http.Request, rec *hostdeploy.Record, err error) *hostRecordView {
	records, _ := h.Deploys.SeenRecords(r.Context(), rec.StackID)
	rec = hostdeploy.ShownRecord(r.Context(), rec)
	v := h.recordView(rec, records)
	if err != nil && rec.Unresolved() {
		v.unanswered(rec, h.hostMessage(r.Context(), err), time.Since(rec.Sent()) > h.Deploys.PendingAfter())
	}
	v.limit(mayOf(r))
	return v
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
			rec, err = h.Deploys.Requests.Cancel(ctx, stack.ID, id)
		case "acknowledge":
			rec, err = h.Deploys.Requests.Acknowledge(ctx, stack.ID, id)
		case "fence":
			rec, err = h.Deploys.Requests.Fence(ctx, stack.ID, id)
		case "discard":
			// Another person's waiting plan goes only from a page that showed
			// whose it is.
			if old, e := h.Deploys.SeenRecord(r.Context(), stack.ID, id); e == nil && old.State == hostdeploy.StateReviewed && old.NeedsSecondPerson() &&
				stack.Approval != nil && stack.Approval.Required && old.PlannedBy != auth.By(r.Context()) {
				if r.PostFormValue("planned_by") != old.PlannedBy {
					h.hostNotice(w, r, hostNoticeData{Tone: "err", Title: "Not discarded", Text: "This plan is " + personName(old.PlannedBy) + "'s and waits for approval. Show it from the stack page to discard it."})
					return
				}
				audit.NoteOption(r.Context(), "plan of "+old.PlannedBy)
			}
			if err = h.Deploys.Requests.Discard(stack.ID, id); err == nil {
				w.Header().Set("HX-Trigger", "brine:plan-discarded")
				w.WriteHeader(http.StatusNoContent)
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
	// record is what Request is made of, once the entry is known to be shown.
	record *hostdeploy.Record
}

// historyPage is how many entries the History tab shows, and adds with each
// "Show older".
const historyPage = 50

func (h *deployPages) hostHistory(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, false)
	if !ok {
		return
	}
	all, err := h.Deploys.SeenSince(r.Context(), stack.ID, stack.CreatedAt)
	var unreadable *hostdeploy.UnreadableError
	if err != nil && !errors.As(err, &unreadable) {
		h.hostNotice(w, r, h.hostMessage(r.Context(), err))
		return
	}
	host, _ := h.Deploys.Host(stack)
	whole := all
	if unreadable != nil {
		whole = nil
	}
	data := struct {
		Stack    string
		Ref      string
		Blocking *hostRecordView
		// Unreadable names the records that are not among Entries.
		Unreadable string
		// Refusals are the updates the stack's rule left to a person.
		Refusals       []ruleRefusal
		RefusalsUnread bool
		// Entries are the newest of the requests and of Versions, and Older how many
		// to ask for to see more. Versions is nil where the account is not shown any.
		Entries  []historyEntry
		Older    int
		Versions *versionList
		CanClear bool
	}{Stack: stack.Name, Ref: h.at(stack)}
	if unreadable != nil {
		data.Unreadable = h.hostMessage(r.Context(), err).Text
	}
	// A view decodes its record and others of the stack, so only the entries
	// that are shown get one.
	refs := deploys.ImageRefs(whole)
	view := func(rec *hostdeploy.Record, unasked error) *hostRecordView {
		v := h.recordViewNamed(rec, whole, refs)
		v.Ref = data.Ref
		if unasked != nil && rec.Unresolved() {
			v.unanswered(rec, h.hostMessage(r.Context(), unasked), time.Since(rec.Sent()) > h.Deploys.PendingAfter())
		}
		v.In, v.ReadOutput = "history", v.Course.Wrote
		if rec.Host != host {
			v.OnHost = v.HostName
		}
		return v
	}
	for _, rec := range all {
		if rec.State == hostdeploy.StateReviewed {
			continue
		}
		var err error
		if first := rec.Unresolved() && data.Blocking == nil; first {
			// Whoever opens the page first asks the host what became of it, so a
			// request that is running is not shown as unanswered.
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			var fresh *hostdeploy.Record
			fresh, _, err = h.Deploys.Requests.Refresh(ctx, stack.ID, rec.RequestID, host)
			cancel()
			rec = cmp.Or(fresh, rec)
		}
		if rec.Unresolved() && data.Blocking == nil {
			data.Blocking = view(rec, err)
		} else {
			data.Entries = append(data.Entries, historyEntry{At: rec.Sent(), record: rec})
		}
	}
	refusals, err := h.updates.ruleRefusals(r.Context(), stack)
	data.Refusals, data.RefusalsUnread = refusals, err != nil
	if data.Blocking != nil {
		data.Blocking.limit(mayOf(r))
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
	var rows []*hostRecordView
	for i, e := range data.Entries {
		if e.record != nil {
			v := view(e.record, nil)
			data.Entries[i].Request, rows = v, append(rows, v)
		}
	}
	h.offerGoBack(r.Context(), stack.ID, host, rows)
	for _, v := range rows {
		v.limit(mayOf(r))
	}
	h.render(w, "host-history", data)
}

// askedFirst says which apps said not now to rec, and has the dialog for a
// person's own request.
func (v *hostRecordView) askedFirst(rec *hostdeploy.Record, asked []hostdeploy.NotNow) {
	v.PlanAgain = planAgain(rec)
	for _, n := range asked {
		v.Asked = append(v.Asked, n.Service+": "+n.Words())
	}
	if rec.PlannedBy != hostdeploy.AutomaticPlanner {
		v.NotNow = newNotNowAsked(asked, anywayVerb(rec))
	}
}
