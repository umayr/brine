package web

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/localattempts"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// Activity is one list of operations across stacks and targets. It is built only
// from records Brine already persists; it never calls Dill or a remote agent and
// never infers an outcome from live state. A record whose outcome was not stored
// stays unknown.

// Outcome keys. Each is a distinct state: unknown is never folded into failed or
// succeeded, and refused (nothing was started) is not failed.
const (
	outSucceeded = "succeeded"
	outFailed    = "failed"
	outUnknown   = "unknown"
	outPending   = "pending"
	outRefused   = "refused"
)

var activityOutcomes = []struct{ Key, Label, Tone string }{
	{outSucceeded, "Reported OK", "ok"},
	{outFailed, "Failed", "err"},
	{outUnknown, "Unknown", "unknown"},
	{outPending, "In progress", "run"},
	{outRefused, "Refused", "warn"},
}

func outcomeTone(key string) string {
	for _, o := range activityOutcomes {
		if o.Key == key {
			return o.Tone
		}
	}
	return "neutral"
}

// Source keys name where a record was read from.
const (
	srcAttempts = "attempts"
	srcManual   = "manual"
	srcGit      = "git"
	srcWebhooks = "webhooks"
	srcDeploys  = "deploys"
)

const activityPageSize = 50

// unknownStack stands in for a webhook stack ID that could not be resolved. It is
// never offered as a filter value.
const unknownStack = "(unknown stack)"

type activityField struct{ Label, Value string }

type activityLink struct{ Label, Href, Note string }

// activityRecord is one row. ID is opaque: kind letter plus 32 hex characters,
// derived from the stored record's identity. When is zero when the store keeps no
// time for the record; it is then listed after every dated record.
type activityRecord struct {
	ID, Kind, RecordKind string
	When, Finished       time.Time
	Action, Stack        string
	Target, Source       string
	Actor                string
	Outcome, Label, Note string
	Fields               []activityField
	Links                []activityLink
}

func (a activityRecord) Tone() string { return outcomeTone(a.Outcome) }

// activitySource reports whether one source could be read. State is ok, off (not
// configured, which is different from empty) or unavailable.
type activitySource struct {
	Key, Label, State, Reason string
}

var activityIDPattern = regexp.MustCompile(`^[amgwd]-[0-9a-f]{32}$`)

// validActivityID is checked before any lookup; nothing else reaches a source.
func validActivityID(id string) bool { return activityIDPattern.MatchString(id) }

func hashID(kind, identity string) string {
	sum := sha256.Sum256([]byte("brine/activity/v1\x00" + kind + "\x00" + identity))
	return kind + "-" + hex.EncodeToString(sum[:16])
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func addField(fs *[]activityField, label, value string) {
	if value != "" {
		*fs = append(*fs, activityField{label, value})
	}
}

func remoteStatusHref(host, request string) string {
	return "/remote/deployment?" + url.Values{"host": {host}, "id": {request}}.Encode()
}

// attemptRecords adapts local lifecycle attempts. A pending record older than
// pendingAfter has no recorded outcome and is unknown, not in progress.
func attemptRecords(stacks []stackAttempt, now time.Time, pendingAfter time.Duration) []activityRecord {
	out := make([]activityRecord, 0, len(stacks))
	for _, a := range stacks {
		r := a.Record
		rec := activityRecord{
			ID: hashID("a", r.ID), Kind: srcAttempts, RecordKind: "Local attempt",
			When: r.StartedAt, Finished: r.FinishedAt, Action: r.Input.Action, Stack: a.Stack,
			Target: "Local", Source: "UI / API", Actor: r.Input.Actor,
		}
		if r.Input.Actor == "webhook" {
			rec.Source = "Webhook"
			rec.RecordKind = "Local attempt (webhook)"
		}
		switch r.State {
		case localattempts.ReturnedOK:
			rec.Outcome, rec.Label, rec.Note = outSucceeded, "Returned OK", "Dill returned without an error. Brine did not check the target afterwards."
		case localattempts.ReturnedError:
			rec.Outcome, rec.Label, rec.Note = outFailed, "Failed", "Returned an error. Effects may be partial; inspect the target before retrying."
		case localattempts.Pending:
			if now.Sub(r.StartedAt) <= pendingAfter {
				rec.Outcome, rec.Label, rec.Note = outPending, "In progress", "Started; no outcome recorded yet."
			} else {
				rec.Outcome, rec.Label, rec.Note = outUnknown, "Unknown", "Started but no outcome was recorded. Inspect the target before retrying."
			}
		default:
			rec.Outcome, rec.Label, rec.Note = outUnknown, "Unknown", "No terminal outcome was recorded. Inspect the target before retrying."
		}
		if op := r.Operation; op != nil {
			rec.Note = op.Summary(r.State)
			addField(&rec.Fields, "Dill outcome", op.Outcome)
			addField(&rec.Fields, "Dill effects", op.Effects)
			addField(&rec.Fields, "Dill operation ID", op.ID)
		}
		addField(&rec.Fields, "Attempt ID", r.ID)
		addField(&rec.Fields, "Recorded state", string(r.State))
		addField(&rec.Fields, "Started", stamp(r.StartedAt))
		addField(&rec.Fields, "Finished", stamp(r.FinishedAt))
		addField(&rec.Fields, "Stack source", r.Input.Source)
		addField(&rec.Fields, "Attempted source revision", r.Input.SourceRevision)
		addField(&rec.Fields, "Configured endpoint fingerprint", r.Input.TargetDigest)
		addField(&rec.Fields, "Matched Brine-managed inputs", r.Input.InputsTag)
		addField(&rec.Fields, "Workspace metadata updated", stamp(r.Input.SourceUpdatedAt))
		rec.Links = append(rec.Links,
			activityLink{"Lifecycle attempts for this stack", stackHref(a.Stack) + "/attempts", ""},
			activityLink{"Open stack", stackHref(a.Stack), ""})
		out = append(out, rec)
	}
	return out
}

// deployRecords adapts deploy records kept for paired hosts and Brine's own
// agent. A reviewed record was never sent, so it is not activity. Dill's outcome
// and reason are shown as reported; a running or unanswered send older than
// pendingAfter is unknown, not in progress.
func deployRecords(recs []*hostdeploy.Record, hostName func(string) string, now time.Time, pendingAfter time.Duration) []activityRecord {
	out := make([]activityRecord, 0, len(recs))
	for _, r := range recs {
		if r.State == hostdeploy.StateReviewed {
			continue
		}
		when := r.CreatedAt
		if r.SentAt != nil {
			when = *r.SentAt
		}
		rec := activityRecord{
			ID: hashID("d", r.Host+"\x00"+r.Stack+"\x00"+r.RequestID), Kind: srcDeploys, RecordKind: "Host deploy",
			When: when, Action: r.ActionName(), Stack: r.Stack, Target: hostName(r.Host), Source: "UI", Actor: r.Actor,
		}
		// Automation names itself in the actor: "api: <token>", "webhook: <trigger>",
		// "git: <commit>".
		switch {
		case strings.HasPrefix(r.Actor, "webhook: "):
			rec.Source, rec.RecordKind = "Webhook", "Host deploy (webhook)"
		case strings.HasPrefix(r.Actor, GitAutoDeployActor):
			rec.Source, rec.RecordKind = "Git auto-deploy", "Host deploy (Git auto-deploy)"
		case strings.HasPrefix(r.Actor, "api: "):
			rec.Source = "API"
		}
		stale := now.Sub(when) > pendingAfter
		unknown := func(note string) {
			rec.Outcome, rec.Label, rec.Note = outUnknown, "Unknown", note
		}
		switch {
		case r.Fenced:
			rec.Outcome, rec.Label, rec.Note = outRefused, "Fenced", "The request was fenced. Nothing is reported as deployed; inspect the target before retrying."
		case r.Outcome == hostdeploy.OutcomeSucceeded:
			rec.Outcome, rec.Label, rec.Note = outSucceeded, "Succeeded", "Dill reported success. Brine did not check the target afterwards."
		case r.Outcome == hostdeploy.OutcomeFailed:
			rec.Outcome, rec.Label, rec.Note = outFailed, "Failed", "Dill reported failure. Effects may be partial; inspect the target before retrying."
		case r.Outcome == hostdeploy.OutcomeCancelled:
			rec.Outcome, rec.Label, rec.Note = outFailed, "Cancelled", "Dill reported the operation as cancelled."
		case r.Outcome == hostdeploy.OutcomeDeclined:
			rec.Outcome, rec.Label, rec.Note = outFailed, "Declined", "Dill declined the operation."
		case r.Outcome == hostdeploy.OutcomeUnknown && r.Acknowledged:
			unknown("Dill reported an unknown outcome and an operator acknowledged it. Acknowledging does not say what happened; inspect the target.")
			rec.Label = "Unknown (acknowledged)"
		case r.Outcome == hostdeploy.OutcomeUnknown:
			unknown("Dill reported an unknown outcome. Inspect the target before retrying.")
		case r.Outcome == hostdeploy.OutcomeRunning || r.Outcome == "" && r.State == hostdeploy.StateSending:
			if stale {
				unknown("Sent but no outcome was recorded. Inspect the target before retrying.")
			} else {
				rec.Outcome, rec.Label, rec.Note = outPending, "In progress", "Sent; no final outcome recorded yet."
			}
		default:
			unknown("No recognised outcome was recorded. Inspect the target before retrying.")
		}
		addField(&rec.Fields, "Request ID", r.RequestID)
		addField(&rec.Fields, "Host", hostName(r.Host))
		addField(&rec.Fields, "Action", r.ActionName())
		// A per-service action names its services, in the row and in a field.
		if services := r.Services(); len(services) > 0 {
			rec.Action = r.ActionName() + " (" + strings.Join(services, ", ") + ")"
			addField(&rec.Fields, "Services", strings.Join(services, ", "))
		}
		addField(&rec.Fields, "Recorded state", r.State)
		addField(&rec.Fields, "Dill outcome", r.Outcome)
		addField(&rec.Fields, "Dill reason", r.Reason)
		if r.Fenced {
			addField(&rec.Fields, "Fenced", "yes")
		}
		if r.Acknowledged {
			addField(&rec.Fields, "Acknowledged", "yes")
		}
		addField(&rec.Fields, "Reviewed", stamp(r.CreatedAt))
		if r.SentAt != nil {
			addField(&rec.Fields, "Sent", stamp(*r.SentAt))
		}
		addField(&rec.Fields, "Stack source", r.Source)
		addField(&rec.Fields, "Source revision", r.Revision)
		rec.Links = append(rec.Links,
			activityLink{"History for this stack", stackHref(r.Stack) + "?tab=history", ""},
			activityLink{"Open stack", stackHref(r.Stack), ""})
		out = append(out, rec)
	}
	return out
}

var manualActions = map[string]string{
	store.ManualPreparedUpdate: "update (prepared)",
}

// manualRecords adapts remote manual deployment and attended lifecycle intents.
// The ledger stores no time and no result: an unresolved intent is unknown, and a
// resolved one only says a verified terminal result was seen, not what it was.
// rows are in append order; newer rows get a higher Order so ties sort newest first.
func manualRecords(rows []store.ManualDeploymentIntent, remoteEnabled bool) []activityRecord {
	out := make([]activityRecord, 0, len(rows))
	for _, row := range rows {
		action := row.Mode
		if v, ok := manualActions[row.Mode]; ok {
			action = v
		}
		rec := activityRecord{
			ID: hashID("m", row.Request), Kind: srcManual, RecordKind: "Remote request",
			Action: action, Stack: row.Stack, Target: row.Host, Source: "UI",
		}
		if row.Resolved && row.Refusal != "" {
			rec.Outcome, rec.Label = outRefused, "Refused"
			rec.Note = "Refused, nothing started: Dill refused this request before admitting it (" + row.Refusal + "). Review again to try once more."
		} else if row.Resolved {
			rec.Outcome, rec.Label = outUnknown, "Unknown"
			rec.Note = "A verified terminal result closed this request, but Brine did not store what the result was."
		} else {
			rec.Outcome, rec.Label = outUnknown, "Unknown"
			rec.Note = "Unresolved. No terminal result has been verified. Do not retry; check the original request."
		}
		resolved := "no"
		if row.Resolved {
			resolved = "yes"
		}
		addField(&rec.Fields, "Request ID", row.Request)
		addField(&rec.Fields, "Journal ID", row.Journal)
		addField(&rec.Fields, "Mode", row.Mode)
		addField(&rec.Fields, "Prior request", row.PriorRequest)
		addField(&rec.Fields, "Host", row.Host)
		addField(&rec.Fields, "Target fingerprint", row.Target)
		addField(&rec.Fields, "Selection", row.Selection)
		addField(&rec.Fields, "Stage ID", row.Stage)
		addField(&rec.Fields, "Manifest", row.Manifest)
		addField(&rec.Fields, "Candidate digest", row.CandidateDigest)
		addField(&rec.Fields, "Resolved", resolved)
		addField(&rec.Fields, "Refusal", row.Refusal)
		addField(&rec.Fields, "Time", "not recorded")
		if remoteEnabled && row.Refusal == "" { // Dill holds no record of a refused ID
			note := "Looks up the original request without resubmitting it."
			if !row.Resolved {
				note = "Open the request page to look it up or check and fence it. Looking it up does not retry."
			}
			rec.Links = append(rec.Links, activityLink{"Remote request status", remoteStatusHref(row.Host, row.Request), note})
		}
		rec.Links = append(rec.Links, activityLink{"Open stack", stackHref(row.Stack), ""})
		out = append(out, rec)
	}
	// Newest appended first among records that share "no time".
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

var gitReasons = map[string]string{
	"awaiting-status":         "No terminal status has been recorded yet.",
	"running":                 "Dill admitted the request and it is running.",
	"unknown":                 "Dill admitted the request but cannot prove its outcome. Inspect the target; do not retry.",
	"status-unavailable":      "The exact request or its original journal could not be verified.",
	"staging-or-preview":      "Staging or preview did not complete. Inspect the receiver before taking further action.",
	"journal-capacity":        "Dill reports that its journal is near capacity. No apply was sent.",
	"no-journal":              "The agent does not advertise a recoverable journal. No apply was sent.",
	"not-admitted":            "Dill fenced or refused the request without admitting it. Nothing was started. Automation is disabled and the same commit will not be resubmitted.",
	"failed":                  "Dill reported a failure. Inspect the target before re-enabling automation.",
	"source-sync-unconfirmed": "A source sync could not be confirmed.",
}

// gitRecords adapts the Git auto-deploy policy that is stored with each stack. The
// policy keeps only the latest attempted commit, its request and phase, so there is
// at most one row per stack and it has no time.
func gitRecords(stacks []*store.Stack, remoteEnabled bool) []activityRecord {
	var out []activityRecord
	for _, st := range stacks {
		p := st.RemoteGit
		if p == nil || p.Commit == "" {
			continue
		}
		rec := activityRecord{
			Kind: srcGit, RecordKind: "Git auto-deploy (latest attempt)", Action: "deploy", Stack: st.Name,
			Target: p.Host, Source: "Git auto-deploy",
		}
		rec.ID = hashID("g", st.Name+"\x00"+p.Source+"\x00"+p.Commit)
		reason := gitReasons[p.Reason]
		switch p.Phase {
		case "succeeded":
			rec.Outcome, rec.Label, rec.Note = outSucceeded, "Succeeded", "The latest attempted commit is recorded as applied."
		case "pending":
			if p.Reason == "running" {
				rec.Outcome, rec.Label, rec.Note = outPending, "In progress (as last seen)", reason+" This record has no time, so it may be out of date."
			} else {
				rec.Outcome, rec.Label, rec.Note = outUnknown, "Unknown", reason
				if reason == "" {
					rec.Note = "No terminal status has been recorded."
				}
			}
		case "blocked":
			switch p.Reason {
			case "failed":
				rec.Outcome, rec.Label = outFailed, "Failed"
			case "not-admitted", "no-journal", "journal-capacity":
				rec.Outcome, rec.Label = outRefused, "Refused"
			default:
				rec.Outcome, rec.Label = outUnknown, "Unknown"
			}
			rec.Note = reason
			if rec.Note == "" {
				rec.Note = "Automation is blocked. Inspect the target before re-enabling it."
			}
		default:
			// ready and disabled hold a seen commit, not an attempt with an outcome.
			continue
		}
		enabled := "no"
		if p.Enabled {
			enabled = "yes"
		}
		addField(&rec.Fields, "Attempted commit", p.Commit)
		addField(&rec.Fields, "Phase", p.Phase)
		addField(&rec.Fields, "Reason code", p.Reason)
		addField(&rec.Fields, "Request ID", p.Request)
		addField(&rec.Fields, "Journal ID", p.Journal)
		addField(&rec.Fields, "Last deployment request", p.DeploymentRequest)
		addField(&rec.Fields, "Last deployment journal", p.DeploymentJournal)
		addField(&rec.Fields, "Source sync request", p.SourceSync)
		addField(&rec.Fields, "Host", p.Host)
		addField(&rec.Fields, "Target fingerprint", p.Target)
		addField(&rec.Fields, "Source fingerprint", p.Source)
		addField(&rec.Fields, "Automation enabled", enabled)
		addField(&rec.Fields, "Time", "not recorded")
		if remoteEnabled && p.Request != "" {
			rec.Links = append(rec.Links, activityLink{"Remote request status", remoteStatusHref(p.Host, p.Request), "Looks up the pending request. Open it to check and fence the request if needed; this does not retry."})
		}
		rec.Links = append(rec.Links, activityLink{"Open stack", stackHref(st.Name), ""})
		out = append(out, rec)
	}
	return out
}

// activityNames resolves the opaque webhook stack and local target IDs from local
// inventory only. It must not contact remote hosts.
type activityNames struct {
	Stacks      map[string]string
	LocalTarget string
	// RemoteHosts maps a remote target fingerprint to the host name recorded with
	// remote requests and Git policies; it is read from those records only.
	RemoteHosts map[string]string
	// HostNames names a paired host by ID. It may be nil.
	HostNames func(id string) string
}

// ActivityNameResolver is implemented by the webhook dispatcher.
type ActivityNameResolver interface {
	ActivityNames() (stacks map[string]string, localTarget string, err error)
}

// webhookRecords adapts incoming webhook requests (what a trigger asked for and
// what it reported). A rejected request never started anything.
func webhookRecords(reqs []webhooks.IncomingRequest, names activityNames) []activityRecord {
	out := make([]activityRecord, 0, len(reqs))
	for _, r := range reqs {
		b := r.Binding
		stack := names.Stacks[b.StackID]
		if stack == "" {
			stack = unknownStack
		}
		target := "Unknown target"
		switch {
		case names.LocalTarget != "" && b.TargetID == names.LocalTarget:
			target = "Local"
		case strings.HasPrefix(b.TargetID, "host_"):
			target = "Host"
			if names.HostNames != nil {
				if name := names.HostNames(strings.TrimPrefix(b.TargetID, "host_")); name != "" {
					target = name
				}
			}
		case strings.HasPrefix(b.TargetID, "remote_"):
			target = "Remote target"
			if host := names.RemoteHosts[strings.TrimPrefix(b.TargetID, "remote_")]; host != "" {
				target = host
			}
		}
		rec := activityRecord{
			ID: hashID("w", r.ID), Kind: srcWebhooks, RecordKind: "Webhook request",
			When: r.CreatedAt, Finished: r.UpdatedAt, Action: b.Action, Stack: stack,
			Target: target, Source: "Webhook", Actor: "webhook: " + b.Name,
		}
		switch r.Status {
		case "accepted":
			rec.Outcome, rec.Label, rec.Note = outPending, "In progress", "Accepted and waiting to start."
		case "running":
			rec.Outcome, rec.Label, rec.Note = outPending, "In progress", "Running; no outcome recorded yet."
		case "completed":
			switch r.Outcome {
			case "success":
				rec.Outcome, rec.Label, rec.Note = outSucceeded, "Reported success", "The request reported success. Brine did not check the target afterwards."
			case "failure":
				rec.Outcome, rec.Label, rec.Note = outFailed, "Failed", "The request reported a failure. Effects may be partial."
			default:
				rec.Outcome, rec.Label, rec.Note = outUnknown, "Unknown", "The request finished without a recognised outcome."
			}
		case "rejected":
			rec.Outcome, rec.Label, rec.Note = outRefused, "Refused", "Rejected before anything was started."
		case "cancelled":
			rec.Outcome, rec.Label, rec.Note = outRefused, "Refused", "Cancelled before it started (trigger changed or revoked)."
		case "awaiting_review":
			rec.Outcome, rec.Label, rec.Note = outUnknown, "Unknown", "Awaiting review. Inspect the target before resolving."
		default:
			rec.Outcome, rec.Label, rec.Note = outUnknown, "Unknown", "Outcome could not be proved. Inspect the target before retrying."
		}
		addField(&rec.Fields, "Request ID", r.ID)
		addField(&rec.Fields, "Operation ID", r.OperationID)
		addField(&rec.Fields, "Trigger", b.Name)
		addField(&rec.Fields, "Trigger ID", r.TriggerID)
		addField(&rec.Fields, "Recorded status", r.Status)
		addField(&rec.Fields, "Reported outcome", r.Outcome)
		addField(&rec.Fields, "Reason code", r.Reason)
		addField(&rec.Fields, "Stack ID", b.StackID)
		addField(&rec.Fields, "Target ID", b.TargetID)
		addField(&rec.Fields, "Received", stamp(r.CreatedAt))
		addField(&rec.Fields, "Last updated", stamp(r.UpdatedAt))
		rec.Links = append(rec.Links, activityLink{"Webhook requests", "/settings/webhooks", "Requests that need review are resolved here."})
		if stack != unknownStack {
			rec.Links = append(rec.Links, activityLink{"Open stack", stackHref(stack), ""})
		}
		out = append(out, rec)
	}
	return out
}

// mergeActivity orders every record newest first. Dated records come first, ties
// break on kind then ID so the order (and so paging) is stable. Records with no
// recorded time follow in the order their adapter produced them, which is
// preserved by a stable sort.
func mergeActivity(groups ...[]activityRecord) []activityRecord {
	var all []activityRecord
	for _, g := range groups {
		all = append(all, g...)
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.When.IsZero() != b.When.IsZero() {
			return !a.When.IsZero()
		}
		if a.When.IsZero() {
			return false
		}
		if !a.When.Equal(b.When) {
			return a.When.After(b.When)
		}
		return a.ID < b.ID
	})
	return all
}

type activityFilter struct {
	Q, Stack, Target, Outcome string
}

func (f activityFilter) match(r activityRecord) bool {
	if f.Stack != "" && r.Stack != f.Stack {
		return false
	}
	if f.Target != "" && r.Target != f.Target {
		return false
	}
	if f.Outcome != "" && r.Outcome != f.Outcome {
		return false
	}
	if q := strings.ToLower(strings.TrimSpace(f.Q)); q != "" {
		text := strings.ToLower(strings.Join([]string{r.Stack, r.Target, r.Action, r.Source, r.Actor, r.Label}, " "))
		for _, term := range strings.Fields(q) {
			if !strings.Contains(text, term) {
				return false
			}
		}
	}
	return true
}

func (f activityFilter) apply(in []activityRecord) []activityRecord {
	var out []activityRecord
	for _, r := range in {
		if f.match(r) {
			out = append(out, r)
		}
	}
	return out
}

func (f activityFilter) query(page int) string {
	v := url.Values{}
	if f.Q != "" {
		v.Set("q", f.Q)
	}
	if f.Stack != "" {
		v.Set("stack", f.Stack)
	}
	if f.Target != "" {
		v.Set("target", f.Target)
	}
	if f.Outcome != "" {
		v.Set("outcome", f.Outcome)
	}
	if page > 1 {
		v.Set("page", fmt.Sprint(page))
	}
	if len(v) == 0 {
		return ""
	}
	return "?" + v.Encode()
}

// pageOf returns the 1-based page, clamped to the available range, and the page count.
func pageOf(total, want, size int) (start, end, page, pages int) {
	pages = (total + size - 1) / size
	if pages == 0 {
		pages = 1
	}
	page = want
	if page < 1 {
		page = 1
	}
	if page > pages {
		page = pages
	}
	start = (page - 1) * size
	end = start + size
	if end > total {
		end = total
	}
	return
}

// crossLinkWebhookAttempts links each local attempt launched by a webhook with the
// webhook requests that could have started it, and back. The ledger records no
// request reference, so this is a match on stack, action and time only; it is
// offered as a possibility and never merges or hides a row.
func crossLinkWebhookAttempts(recs []activityRecord) {
	for i := range recs {
		a := &recs[i]
		if a.Kind != srcAttempts || a.Source != "Webhook" {
			continue
		}
		for j := range recs {
			w := &recs[j]
			if w.Kind != srcWebhooks || w.Stack != a.Stack || w.Action != a.Action || w.Target != "Local" || w.When.IsZero() || a.When.Before(w.When) || a.When.After(w.Finished.Add(time.Minute)) {
				continue
			}
			a.Links = append(a.Links, activityLink{"Possible webhook request", "/activity/" + w.ID, "Matched by stack, action and time only; the ledger records no request reference."})
			w.Links = append(w.Links, activityLink{"Possible local attempt", "/activity/" + a.ID, "Matched by stack, action and time only; the ledger records no request reference."})
		}
	}
}
