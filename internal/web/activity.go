package web

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/umayr/brine/internal/findings"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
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
	{outSucceeded, "Succeeded", "ok"},
	{outFailed, "Failed", "err"},
	{outUnknown, "Unknown", "unknown"},
	{outPending, "In progress", "run"},
	{outRefused, "Refused", "err"},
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
	srcWebhooks = "webhooks"
	srcDeploys  = "deploys"
)

const activityPageSize = 50

// unknownStack stands in for a webhook stack ID that could not be resolved. It is
// never offered as a filter value.
const unknownStack = "(unknown stack)"

type activityField struct{ Label, Value string }

type activityLink struct{ Label, Href string }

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
	// run names the deploy the record is about, by stack and request.
	run string
}

func (a activityRecord) Tone() string { return outcomeTone(a.Outcome) }

// activitySource reports whether one source could be read. State is ok, off (not
// configured, which is different from empty) or unavailable.
type activitySource struct {
	Key, Label, State, Reason string
}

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

// ScheduleActor begins the actor of what a schedule started.
const ScheduleActor = "schedule: "

// oncePerRun leaves out a trigger's request whose deploy has a record of its
// own here.
func oncePerRun(records []activityRecord) []activityRecord {
	sent := map[string]bool{}
	for _, r := range records {
		if r.Kind == srcDeploys {
			sent[r.run] = true
		}
	}
	return slices.DeleteFunc(records, func(r activityRecord) bool { return r.Kind == srcWebhooks && r.run != "" && sent[r.run] })
}

// plainAction is an action in words: Dill calls a deploy "up". Records keep
// Dill's name.
func plainAction(action hostdeploy.Action) string {
	switch action {
	case hostdeploy.ActionUp:
		return "deploy"
	case hostdeploy.ActionSave:
		return webhooks.ActionBackup
	case hostdeploy.ActionJobStart:
		return "job start"
	}
	return string(action)
}

// deployRecords adapts deploy records kept for paired hosts and Brine's own
// agent. A reviewed record was never sent, so it is not activity. Dill's outcome
// and reason are shown as reported; a running or unanswered send older than
// pendingAfter is unknown, not in progress.
// link is the page of the stack a record is of.
func deployRecords(recs []*hostdeploy.Record, hostName func(string) string, link func(*hostdeploy.Record) string, now time.Time, pendingAfter time.Duration) []activityRecord {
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
			ID: hashID("d", r.Host+"\x00"+r.Stack+"\x00"+r.RequestID), Kind: srcDeploys, RecordKind: "Stack action",
			When: when, Action: plainAction(r.ActionName()), Stack: r.Stack, Target: cmp.Or(r.HostName, hostName(r.Host)), Source: "Browser", Actor: r.Actor,
		}
		switch r.ActionName() {
		case hostdeploy.ActionJob:
			rec.RecordKind = "Job run"
		case hostdeploy.ActionJobStart:
			rec.RecordKind = "Job start"
		}
		rec.run = string(r.StackID) + "\x00" + r.RequestID
		// Automation names itself in the actor: "api: <token>", "webhook: <trigger>",
		// "schedule: <trigger>", "git: <commit>".
		switch {
		case strings.HasPrefix(r.Actor, ScheduleActor):
			rec.Source, rec.RecordKind = "Schedule", "Stack action by schedule"
		case strings.HasPrefix(r.Actor, "webhook: "):
			rec.Source, rec.RecordKind = "Webhook", "Stack action by webhook"
		case strings.HasPrefix(r.Actor, deploys.GitActor):
			rec.Source, rec.RecordKind = "Git auto-deploy", "Stack action by Git auto-deploy"
		case strings.HasPrefix(r.Actor, "api: "):
			rec.Source = "API"
		}
		stale := now.Sub(when) > pendingAfter
		unknown := func(note string) {
			rec.Outcome, rec.Label, rec.Note = outUnknown, "Outcome unknown", note
		}
		switch {
		case r.Fenced:
			rec.Outcome, rec.Label, rec.Note = outRefused, "Fenced", "The request was fenced. Nothing is reported as deployed; inspect the target before retrying."
		case r.Outcome == hostdeploy.OutcomeSucceeded && r.ActionName() == hostdeploy.ActionJobStart:
			rec.Outcome, rec.Label, rec.Note = outSucceeded, "Started", "The job was started. This does not say how its run ends."
		case r.Outcome == hostdeploy.OutcomeSucceeded:
			rec.Outcome, rec.Label, rec.Note = outSucceeded, "Succeeded", "Dill reported success. Brine did not check the target afterwards."
		case r.Outcome == hostdeploy.OutcomeFailed:
			rec.Outcome, rec.Label, rec.Note = outFailed, "Failed", findings.OutcomeReason(r)
		case r.Outcome == hostdeploy.OutcomeCancelled:
			rec.Outcome, rec.Label, rec.Note = outFailed, "Cancelled", findings.OutcomeReason(r)
		case r.Outcome == hostdeploy.OutcomeDeclined:
			rec.Outcome, rec.Label, rec.Note = outFailed, "Declined", findings.OutcomeReason(r)
		case r.Outcome == hostdeploy.OutcomeUnknown && r.Acknowledged:
			unknown("Dill reported an unknown outcome and an operator acknowledged it. Acknowledging does not say what happened; inspect the target.")
			rec.Label = "Outcome unknown, acknowledged"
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
		switch r.RollbackState() {
		case hostdeploy.RolledBack:
			rec.Label, rec.Note = rec.Label+", restored", findings.RolledBackNote(r)
		case hostdeploy.RollbackUncertain:
			rec.Note = findings.RollbackUncertainNote(r)
		}
		if choice := r.Recover(); choice != "" {
			rec.Action = findings.RecordAction(r)
			addField(&rec.Fields, "Containers kept", string(choice))
		}
		if what := findings.EarlierWhat(r); what != "" {
			rec.Action = findings.RecordAction(r)
			addField(&rec.Fields, "Went back to", what)
		}
		if r.Rollback() {
			addField(&rec.Fields, "Rollback", "yes")
		}
		if len(r.Restores()) > 0 {
			rec.Action = "restore data"
		} else if len(r.Accepts()) > 0 {
			rec.Action = strings.ToLower(r.DataAction())
		}
		snapshotFields(r, func(label, value string) { addField(&rec.Fields, label, value) })
		addField(&rec.Fields, "Request ID", r.RequestID)
		addField(&rec.Fields, "Host", cmp.Or(r.HostName, hostName(r.Host)))
		addField(&rec.Fields, "Action", plainAction(r.ActionName()))
		if job, retry := r.Job(); job != "" {
			rec.Action = findings.RecordAction(r)
			addField(&rec.Fields, "Job", job)
			if retry {
				addField(&rec.Fields, "Retry", "yes")
			}
		}
		// A per-service action names its services, in the row and in a field.
		if services := r.Services(); len(services) > 0 {
			rec.Action = plainAction(r.ActionName()) + " (" + strings.Join(services, ", ") + ")"
			addField(&rec.Fields, "Services", strings.Join(services, ", "))
		}
		addField(&rec.Fields, "Recorded state", string(r.State))
		addField(&rec.Fields, "Dill outcome", string(r.Outcome))
		addField(&rec.Fields, "Dill reason", string(r.Reason))
		if r.Fenced {
			addField(&rec.Fields, "Fenced", "yes")
		}
		if r.Acknowledged {
			addField(&rec.Fields, "Acknowledged", "yes")
		}
		if r.ApprovedBy != "" {
			addField(&rec.Fields, "Planned by", plannerName(r))
			addField(&rec.Fields, "Approved by", personName(r.ApprovedBy))
		}
		addField(&rec.Fields, "Reviewed", stamp(r.CreatedAt))
		if r.SentAt != nil {
			addField(&rec.Fields, "Sent", stamp(*r.SentAt))
		}
		addField(&rec.Fields, "Stack source", r.Source)
		addField(&rec.Fields, "Source revision", r.Revision)
		rec.Links = append(rec.Links,
			activityLink{"History for this stack", link(r) + "?tab=history"},
			activityLink{"Open stack", link(r)})
		out = append(out, rec)
	}
	return out
}

// activityNames resolves the opaque webhook stack and local target IDs from local
// inventory only. It must not contact remote hosts.
type activityNames struct {
	// Stacks names a stack by its "host/name".
	Stacks      map[string]string
	LocalTarget string
	// HostNames names a paired host by ID. It may be nil.
	HostNames func(id string) string
}

// ActivityNameResolver is implemented by the webhook dispatcher.
type ActivityNameResolver interface {
	ActivityNames() (stacks map[string]string, localTarget string, err error)
}

// heldNotes say why a hold on a stack's source refused a request, by
// [hostdeploy.SourceHolds], in Activity and in the list of requests.
var heldNotes = map[string]string{
	"agent_source_not_planned": heldSince("an agent wrote the stack's source"),
	"agent_source_unknown":     "Refused, because whether an agent wrote the stack's source cannot be read.",
	"source_restored":          heldSince("an earlier version of the stack's files was restored"),
	"source_proposed":          heldSince("a proposed change to the stack's files was accepted"),
	"repository_moved":         heldSince("the stack's repository has another address, branch or folder"),
}

func heldSince(why string) string {
	return "Refused, because " + why + " and no person has deployed it since."
}

// webhookRecords adapts incoming webhook requests (what a trigger asked for and
// what it reported). A rejected request never started anything.
func webhookRecords(reqs []webhooks.IncomingRequest, names activityNames) []activityRecord {
	out := make([]activityRecord, 0, len(reqs))
	for _, r := range reqs {
		b := r.Binding
		at := names.Stacks[b.StackID]
		_, stack, _ := strings.Cut(at, "/")
		if stack == "" {
			stack = unknownStack
		}
		target := "Unknown target"
		switch {
		case names.LocalTarget != "" && b.TargetID == names.LocalTarget:
			target = hostdeploy.LocalHost
			if names.HostNames != nil {
				target = names.HostNames(hostdeploy.LocalHost)
			}
		case strings.HasPrefix(b.TargetID, "host_"):
			target = "Host"
			if names.HostNames != nil {
				if name := names.HostNames(strings.TrimPrefix(b.TargetID, "host_")); name != "" {
					target = name
				}
			}
		}
		rec := activityRecord{
			ID: hashID("w", r.ID), Kind: srcWebhooks, RecordKind: "Webhook request",
			When: r.CreatedAt, Finished: r.UpdatedAt, Action: plainAction(hostdeploy.Action(b.Action)), Stack: stack,
			Target: target, Source: "Webhook", Actor: "webhook: " + b.Name,
		}
		if b.Schedule != nil {
			rec.RecordKind, rec.Source, rec.Actor = "Scheduled run", "Schedule", ScheduleActor+b.Name
		}
		if r.Deploy != nil {
			rec.run = string(r.Deploy.Ref()) + "\x00" + r.Deploy.ID
		}
		switch r.Status {
		case "accepted":
			rec.Outcome, rec.Label, rec.Note = outPending, "In progress", "Accepted and waiting to start."
		case "running":
			rec.Outcome, rec.Label, rec.Note = outPending, "In progress", "Running; no outcome recorded yet."
		case "waiting":
			rec.Outcome, rec.Label, rec.Note = outPending, "Waiting", webhooks.WaitWords(r.Job, r.Reason)+"."
		case "completed":
			switch r.Outcome {
			case "success":
				rec.Outcome, rec.Label, rec.Note = outSucceeded, "Succeeded", "The request reported success. Brine did not check the target afterwards."
			case "failure":
				rec.Outcome, rec.Label, rec.Note = outFailed, "Failed", "The request reported a failure. Effects may be partial."
			default:
				rec.Outcome, rec.Label, rec.Note = outUnknown, "Outcome unknown", "The request finished without a recognised outcome."
			}
		case "rejected":
			rec.Outcome, rec.Label, rec.Note = outRefused, "Refused", "Rejected before anything was started."
			if r.Reason == webhooks.ReasonMaintenance {
				rec.Note = "The stack is stopped for maintenance, so it was left as it is."
			}
			if held := heldNotes[r.Reason]; held != "" {
				rec.Note = held
				if b.Action == "stop" {
					rec.Note += " The app was not stopped and keeps running."
				}
			}
		case "cancelled":
			rec.Outcome, rec.Label, rec.Note = outRefused, "Refused", "Cancelled before it started (trigger changed or revoked)."
		default:
			rec.Outcome, rec.Label, rec.Note = outUnknown, "Outcome unknown", "Outcome could not be proved. Inspect the target before retrying."
		}
		addField(&rec.Fields, "Request ID", r.ID)
		addField(&rec.Fields, "Operation ID", r.OperationID)
		addField(&rec.Fields, "Trigger", b.Name)
		addField(&rec.Fields, "Trigger ID", r.TriggerID)
		addField(&rec.Fields, "Recorded status", string(r.Status))
		addField(&rec.Fields, "Reported outcome", string(r.Outcome))
		addField(&rec.Fields, "Reason code", r.Reason)
		addField(&rec.Fields, "Stack ID", b.StackID)
		addField(&rec.Fields, "Target ID", b.TargetID)
		addField(&rec.Fields, "Received", stamp(r.CreatedAt))
		addField(&rec.Fields, "Last updated", stamp(r.UpdatedAt))
		rec.Links = append(rec.Links, activityLink{"Webhook requests", "/settings/webhooks"})
		if stack != unknownStack {
			rec.Links = append(rec.Links, activityLink{"Open stack", stackHref(at)})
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

// Any says something is filtered.
func (f activityFilter) Any() bool { return f != activityFilter{} }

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
		for term := range strings.FieldsSeq(q) {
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
	page = min(max(want, 1), pages)
	start = (page - 1) * size
	end = min(start+size, total)
	return
}
