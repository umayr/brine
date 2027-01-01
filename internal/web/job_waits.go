package web

// What waits at a stack for runs of its jobs, as its page says it.

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// waitsView is the ui/stack-waits partial: the line of what waits, or of why a
// review's wait ended without its deploy.
type waitsView struct {
	Ref string
	// Since is when the oldest of what waits began, and empty while nothing
	// does: only then does the page not ask again.
	Since string
	// Line is what waits for which jobs, and Items who and since when.
	Line  string
	Items []waitItem
	// Said follows Line: what the app that said not now said, a container's
	// own text. Apps are the apps' lines where Said is how many they are, and
	// where jobs are what Line says.
	Said string
	Apps []hostdeploy.NotNow
	// Button cancels it all, and is empty for who may not deploy.
	Button string
	// Ended says why a wait ended, in a few words.
	Ended string
	// Unread says that what waits is not known.
	Unread bool
	// Record is the request that was sent since the wait the page knew of.
	Record *hostRecordView
}

type waitItem struct {
	Who   string
	Since hostStamp
	// Note says what Button does to this one, where its word does not.
	Note string
}

// Waiting reports whether something waits.
func (v *waitsView) Waiting() bool { return v != nil && v.Line != "" }

// Key changes when what the page shows does.
func (v *waitsView) Key() string {
	parts := []string{v.Line, v.Said, v.Button, v.Ended}
	for _, n := range v.Apps {
		parts = append(parts, n.Service, n.Words())
	}
	for _, item := range v.Items {
		parts = append(parts, item.Who, item.Since.ISO, item.Note)
	}
	if v.Unread {
		parts = append(parts, "unread")
	}
	return strings.Join(parts, "|")
}

// waitReasons are why a wait ended, or why one was not made, in a few words.
var waitReasons = map[string]string{
	"cannot_wait":              "only a signed-in person can wait",
	"nothing_to_wait_for":      "no job held it up",
	"nothing_waits":            "nothing was waiting",
	webhooks.ReasonReplaced:    "replaced by a newer deploy",
	webhooks.ReasonNotNow:      "not now",
	hostdeploy.WaitCancelled:   "cancelled",
	hostdeploy.WaitNotAsked:    "who asked may no longer deploy",
	"job_running":              "a job is running",
	"variables_changed":        "variables changed",
	"files_changed":            "files changed",
	"bindings_changed":         "secret bindings changed",
	"review_replaced":          "planned again",
	"engine_changed":           "the engine changed",
	"state_unavailable":        "state not readable",
	"stack_gone":               "the stack was deleted",
	"no_longer_wanted":         "no longer wanted",
	"start_not_confirmed":      "start not confirmed",
	"host_not_connected":       "the host is not connected",
	"host_no_answer":           "the host did not answer",
	"unresolved_request":       "an earlier request has no answer",
	"waiting_for_approval":     "waiting for approval",
	"approval_expired":         "approval expired",
	"image_unavailable":        "image not pulled",
	"secret_file_unavailable":  "secret file not readable",
	"secret_files_unsupported": "secret files not supported",
	// Why a schedule did not start its job.
	"missed":                     "Brine was not running",
	"stack_busy":                 "the stack was busy",
	"request_unresolved":         "an earlier request has no answer",
	"host_not_deployable":        "the host cannot deploy",
	"schedule_state_unavailable": "schedules not readable",
}

func waitReason(reason string) string {
	if words, ok := waitReasons[reason]; ok {
		return words
	}
	return strings.ReplaceAll(reason, "_", " ")
}

// notDone is what did not happen to a stack whose wait ended.
func notDone(action hostdeploy.Action) string {
	switch action {
	case hostdeploy.ActionUp, hostdeploy.ActionUpdate:
		return "Not deployed"
	case hostdeploy.ActionStop:
		return "Not stopped"
	case hostdeploy.ActionStart:
		return "Not started"
	case hostdeploy.ActionRestart:
		return "Not restarted"
	}
	return "Not done"
}

// waitsInstead reports whether the line of what waits is said in place of rec,
// a request the host declined over a job, or automatic work that was told not
// now, and that goes on waiting.
func waitsInstead(v *waitsView, rec *hostdeploy.Record) bool {
	return v.Waiting() && rec != nil && (rec.JobsDeclined() != nil || rec.PlannedBy == hostdeploy.AutomaticPlanner && rec.NotNowDeclined() != nil)
}

// waitsOf is what the page says of what waits at stack.
func (h *Handler) waitsOf(ctx context.Context, m may, stack *store.Stack) *waitsView {
	v := &waitsView{Ref: h.at(stack)}
	now, err := h.Deploys.Waiting(stack)
	if err != nil {
		v.Unread = true
		return v
	}
	var jobs []string
	var since time.Time
	add := func(item waitItem, at time.Time, runs []hostdeploy.HeldRun) {
		item.Since = timeStamp(at)
		v.Items = append(v.Items, item)
		if since.IsZero() || at.Before(since) {
			since = at
		}
		for _, run := range runs {
			if !slices.Contains(jobs, run.Job) {
				jobs = append(jobs, run.Job)
			}
		}
	}
	if rec := now.Review; rec != nil {
		add(waitItem{Who: personName(rec.Waits.By)}, rec.Waits.Since, rec.Waits.Runs)
	}
	if held := now.Deploy; held != nil {
		item := waitItem{Who: held.For}
		if held.Kind == deploys.HeldGit {
			item.Who = "Git commit " + shortCommit(held.Commit)
			if now.Review != nil {
				item.Note = "Cancel skips it"
			}
		}
		at := held.Since
		// Since is when it last asked; a request has when it was first asked for.
		if held.NotNow && held.Kind == deploys.HeldRequest {
			at = held.Asked
		}
		add(item, at, held.Runs)
	}
	if len(v.Items) > 0 {
		v.Since = since.UTC().Format(time.RFC3339Nano)
		var asked []hostdeploy.NotNow
		if now.Deploy != nil && now.Deploy.NotNow {
			asked = now.Deploy.Said
		}
		switch {
		case len(jobs) > 1:
			v.Line, v.Apps = "Waits for jobs "+strings.Join(jobs, ", "), asked
		case len(jobs) == 1 || now.Deploy == nil || !now.Deploy.NotNow:
			v.Line, v.Apps = webhooks.WaitWords(strings.Join(jobs, ""), ""), asked
		default:
			v.Line, v.Said = "Waits:", now.Deploy.Words()
			if len(asked) > 1 {
				v.Apps = asked
			}
		}
		if m.CanRun() && auth.MayStack(ctx, stack.ID, stack.CreatedAt) {
			v.Button = "Cancel"
			if now.Review == nil && now.Deploy.Kind == deploys.HeldGit {
				v.Button = "Skip this commit"
			}
		}
		return v
	}
	// One that was cancelled needs no word: the page says what is not deployed.
	if ended := now.Ended; ended != nil && ended.WaitEnded != hostdeploy.WaitCancelled && !h.sentAfter(ctx, stack, ended.CreatedAt) {
		v.Ended = notDone(ended.ActionName()) + ": " + waitReason(ended.WaitEnded)
	}
	return v
}

// newestSent is the newest request other than a job's that was sent after at,
// or nil.
func (h *Handler) newestSent(ctx context.Context, stack *store.Stack, at time.Time) *hostdeploy.Record {
	on, deploys := h.Deploys.Host(stack)
	if !deploys {
		return nil
	}
	records, err := h.Deploys.SeenRecords(ctx, stack.ID)
	if err != nil {
		return nil
	}
	var newest *hostdeploy.Record
	for _, rec := range records {
		if rec.Host == on && rec.State != hostdeploy.StateReviewed && !hostdeploy.IsJob(rec.ActionName()) && rec.Sent().After(at) &&
			(newest == nil || rec.Sent().After(newest.Sent())) {
			newest = rec
		}
	}
	return newest
}

func (h *Handler) sentAfter(ctx context.Context, stack *store.Stack, at time.Time) bool {
	return h.newestSent(ctx, stack, at) != nil
}

// hostWaits answers the line of what waits, which the page asks for while
// something does. since is the wait it knew of: what was sent since is answered
// with it, so that the line turns into that request's progress.
func (h *deployPages) hostWaits(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.hostAccess(w, r, false)
	if !ok {
		return
	}
	v := h.waitsOf(r.Context(), mayOf(r), stack)
	if since, err := time.Parse(time.RFC3339Nano, r.URL.Query().Get("since")); err == nil && !v.Waiting() {
		if rec := h.newestSent(r.Context(), stack, since); rec != nil {
			v.Record = h.oneRecord(r, rec, nil)
			v.Record.Ask = true
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	h.render(w, "stack-waits", v)
}
