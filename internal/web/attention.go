package web

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"time"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/localattempts"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// Attention severities. Unknown is its own severity: it is never counted as failed
// and never as fine.
const (
	attentionErr     = "err"
	attentionUnknown = "unknown"
	attentionWarn    = "warn"
)

// attentionItem is one row of the "needs attention" queue. Reason is text the
// system reported (engine status, sync error, delivery error), not Brine's guess.
type attentionItem struct {
	Sev, Title, Kind, Reason, Meta string
	Href, Action                   string
	At                             time.Time // zero when no event time was reported
	AtLabel                        string    // prefix for At, e.g. "last sync"
}

func severityRank(sev string) int {
	switch sev {
	case attentionErr:
		return 0
	case attentionUnknown:
		return 1
	}
	return 2
}

type attentionSummary struct{ Err, Unknown, Warn int }

func summarizeAttention(items []attentionItem) attentionSummary {
	var s attentionSummary
	for _, item := range items {
		switch item.Sev {
		case attentionErr:
			s.Err++
		case attentionUnknown:
			s.Unknown++
		default:
			s.Warn++
		}
	}
	return s
}

// stackAttempt is one recorded local lifecycle attempt.
type stackAttempt struct {
	Stack  string
	Record localattempts.Record
}

// hookOutcome is one webhook delivery as persisted.
// stackDeploy is one deploy record of the host that deploys Stack.
type stackDeploy struct {
	Stack, HostName string
	Record          *hostdeploy.Record
}

// sentAt is when the request was sent, or reviewed for records that predate it.
func (d stackDeploy) sentAt() time.Time {
	if d.Record.SentAt != nil {
		return *d.Record.SentAt
	}
	return d.Record.CreatedAt
}

// deployAttention is the item for a stack whose newest deploy record did not
// end cleanly, with Dill's own words. A request still waiting for an answer
// within the timeout, a success and a fenced request (nothing ran) are none.
func deployAttention(d stackDeploy, now time.Time, pendingAfter time.Duration) (attentionItem, bool) {
	r := d.Record
	action := capitalize(r.ActionName())
	item := attentionItem{Title: d.Stack, Href: stackHref(d.Stack) + "?tab=history", Action: "Inspect", At: r.UpdatedAt,
		Meta: action + " · " + r.Actor + " · " + d.HostName}
	switch r.Outcome {
	case hostdeploy.OutcomeSucceeded:
		return item, false
	case "", hostdeploy.OutcomeRunning:
		if r.Fenced || now.Sub(d.sentAt()) <= pendingAfter {
			return item, false
		}
		item.Sev, item.Kind, item.At = attentionUnknown, action+" has no outcome yet", d.sentAt()
		item.Reason = "No outcome was received from " + d.HostName + ". Open the stack's history to ask again before retrying."
	case hostdeploy.OutcomeUnknown:
		item.Sev, item.Kind = attentionUnknown, action+" outcome unknown"
		item.Reason = "Dill cannot tell what the engine did. Inspect the target before retrying."
		if r.Acknowledged {
			item.Reason = "Dill cannot tell what the engine did; the outcome was acknowledged. Inspect the target before retrying."
		}
	default:
		if r.Fenced {
			return item, false
		}
		item.Sev, item.Kind = attentionErr, action+" "+r.Outcome
		item.Reason = "Dill reported " + r.Outcome + "."
		if r.Reason != "" {
			item.Reason = "Dill reported " + r.Outcome + ": " + r.Reason + "."
		}
		item.Reason += " Inspect the stack's history before retrying."
	}
	return item, true
}

type hookOutcome struct {
	Endpoint, Status, ErrorCategory string
	Attempts, HTTPStatus            int
	At                              time.Time
}

// attentionInput is everything the queue is built from. Each source reports its own
// unavailability so one unreadable source never hides, or fakes, another.
type attentionInput struct {
	Now time.Time

	StacksUnavailable, ContainersUnavailable, ImagesUnavailable bool
	Stacks                                                      []*store.Stack
	Containers                                                  []engine.ContainerInfo

	// Hosts are the paired hosts, for the owner only, as the directory knows them.
	Hosts []hosts.Host

	Attempts            []stackAttempt
	AttemptsUnavailable bool
	// Deploys are the records of the host that deploys each stack, Brine's own
	// agent included; reviewed requests that were never sent are left out.
	Deploys            []stackDeploy
	DeploysUnavailable bool
	PendingAfter       time.Duration // an unfinished attempt older than this is an unknown outcome

	Hooks            []hookOutcome
	HooksUnavailable bool

	// Backups is every recorded snapshot outcome; BackupInterval is the configured
	// schedule (0: manual only, so nothing can be overdue).
	Backups            []backup.Record
	BackupInterval     time.Duration
	BackupsUnavailable bool
	// Audit is the audit log status; nil when it was not read (not the owner).
	Audit *audit.Status
}

func stackHref(name string) string { return "/stacks/" + url.PathEscape(name) }

// buildAttention turns the observed signals into the severity-ordered queue.
func buildAttention(in attentionInput) []attentionItem {
	var items []attentionItem
	add := func(item attentionItem) { items = append(items, item) }

	for _, src := range []struct {
		unavailable bool
		name, route string
	}{{in.StacksUnavailable, "Stacks", "/stacks"}, {in.ContainersUnavailable, "Containers", "/containers"}, {in.ImagesUnavailable, "Images", "/images"}} {
		if src.unavailable {
			add(attentionItem{Sev: attentionErr, Title: src.name, Kind: "Inventory unavailable", Reason: "No current inventory was returned.",
				Href: src.route, Action: "Open", At: in.Now})
		}
	}

	if !in.ContainersUnavailable {
		known := map[string]bool{}
		for _, s := range in.Stacks {
			known[s.Name] = true
		}
		type stackProblems struct {
			problems     []containerProblem
			running, all int
		}
		byStack := map[string]*stackProblems{}
		var stackOrder []string
		for _, c := range in.Containers {
			managedKnown := c.Stack != "" && known[c.Stack]
			if managedKnown {
				sp := byStack[c.Stack]
				if sp == nil {
					sp = &stackProblems{}
					byStack[c.Stack] = sp
					stackOrder = append(stackOrder, c.Stack)
				}
				sp.all++
				if c.State == "running" {
					sp.running++
				}
			}
			p, ok := problemOf(c)
			if !ok {
				continue
			}
			if managedKnown {
				byStack[c.Stack].problems = append(byStack[c.Stack].problems, p)
				continue
			}
			add(attentionItem{Sev: p.Sev, Title: c.Name, Kind: p.Kind, Reason: p.Status, Meta: c.Image,
				Href: "/containers/" + url.PathEscape(c.ID), Action: "Inspect"})
		}
		for _, name := range stackOrder {
			sp := byStack[name]
			if len(sp.problems) == 0 {
				continue
			}
			worst := sp.problems[0]
			for _, p := range sp.problems[1:] {
				if severityRank(p.Sev) < severityRank(worst.Sev) {
					worst = p
				}
			}
			reason := worst.Name + ": " + worst.Status
			if n := len(sp.problems) - 1; n > 0 {
				reason += fmt.Sprintf(" (+%d more)", n)
			}
			kind := "Degraded"
			if sp.running == 0 {
				kind = "Not running"
			}
			add(attentionItem{Sev: worst.Sev, Title: name, Kind: kind, Reason: reason,
				Meta: fmt.Sprintf("%d/%d running", sp.running, sp.all), Href: stackHref(name), Action: "Open"})
		}
	}

	for _, s := range in.Stacks {
		if s.Git == nil || s.Git.SyncError == "" {
			continue
		}
		item := attentionItem{Sev: attentionWarn, Title: s.Name, Kind: "Git sync failed", Reason: s.Git.SyncError, Href: stackHref(s.Name), Action: "Open"}
		if s.Git.LastSyncAt != nil && !s.Git.LastSyncAt.IsZero() {
			item.At, item.AtLabel = *s.Git.LastSyncAt, "last sync"
		}
		add(item)
	}

	latest := map[string]stackAttempt{}
	for _, a := range in.Attempts {
		if cur, ok := latest[a.Stack]; !ok || a.Record.StartedAt.After(cur.Record.StartedAt) {
			latest[a.Stack] = a
		}
	}
	latestDeploy := map[string]stackDeploy{}
	for _, d := range in.Deploys {
		if cur, ok := latestDeploy[d.Stack]; !ok || d.sentAt().After(cur.sentAt()) {
			latestDeploy[d.Stack] = d
		}
	}
	// A stack with both kinds of record is decided by the newer one.
	for stack, d := range latestDeploy {
		if a, ok := latest[stack]; ok && a.Record.StartedAt.After(d.sentAt()) {
			continue
		}
		delete(latest, stack)
		if item, ok := deployAttention(d, in.Now, in.PendingAfter); ok {
			add(item)
		}
	}
	if in.DeploysUnavailable {
		add(attentionItem{Sev: attentionUnknown, Title: "Deploy records", Kind: "Unavailable", Reason: "Recorded deploy outcomes could not be read, so none can be assumed fine.", Href: "/stacks", Action: "Open", At: in.Now})
	}
	for _, a := range latest {
		r := a.Record
		at := r.StartedAt
		if !r.FinishedAt.IsZero() {
			at = r.FinishedAt
		}
		item := attentionItem{Title: a.Stack, Href: stackHref(a.Stack) + "/attempts", Action: "Inspect", At: at,
			Meta: capitalize(r.Input.Action) + " · " + r.Input.Actor}
		switch r.State {
		case localattempts.ReturnedError:
			item.Sev, item.Kind, item.Reason = attentionErr, capitalize(r.Input.Action)+" returned an error", "The attempt returned an error. Effects may be partial; inspect the target before retrying."
			if r.Operation != nil {
				item.Reason = r.Operation.Summary(r.State) + " Inspect the target before retrying."
			}
		case localattempts.Unknown:
			item.Sev, item.Kind, item.Reason = attentionUnknown, capitalize(r.Input.Action)+" outcome unknown", "No terminal outcome was recorded. Inspect the target before retrying."
			if r.Operation != nil {
				item.Reason = r.Operation.Summary(r.State) + " Inspect the target before retrying."
			}
		case localattempts.Pending:
			if in.Now.Sub(r.StartedAt) <= in.PendingAfter {
				continue // plausibly still running
			}
			item.Sev, item.Kind, item.Reason = attentionUnknown, capitalize(r.Input.Action)+" outcome unknown", "The attempt started but no outcome was recorded. Inspect the target before retrying."
		default:
			continue
		}
		add(item)
	}
	if in.AttemptsUnavailable {
		add(attentionItem{Sev: attentionUnknown, Title: "Local attempt history", Kind: "Unavailable", Reason: "Recorded lifecycle outcomes could not be read, so none can be assumed fine.", Href: "/stacks", Action: "Open", At: in.Now})
	}

	newestHook := map[string]hookOutcome{}
	for _, o := range in.Hooks {
		if cur, ok := newestHook[o.Endpoint]; !ok || o.At.After(cur.At) {
			newestHook[o.Endpoint] = o
		}
	}
	for endpoint, o := range newestHook {
		reason := o.ErrorCategory
		if o.HTTPStatus != 0 {
			reason = fmt.Sprintf("HTTP %d", o.HTTPStatus)
			if o.ErrorCategory != "" {
				reason += " · " + o.ErrorCategory
			}
		}
		item := attentionItem{Sev: attentionWarn, Title: endpoint, Reason: reason, Href: "/settings/webhooks", Action: "Open", At: o.At}
		switch {
		case o.Status == "exhausted":
			item.Kind = "Webhook delivery failed"
			item.Meta = fmt.Sprintf("%d attempts", o.Attempts)
		case o.Status == "pending" && o.Attempts > 0 && reason != "":
			item.Kind = "Webhook retrying"
			item.Meta = fmt.Sprintf("attempt %d", o.Attempts)
		default:
			continue
		}
		if item.Reason == "" {
			item.Reason = "No delivery detail was recorded."
		}
		add(item)
	}
	if a := in.Audit; a != nil {
		if a.WriteFailed {
			add(attentionItem{Sev: attentionErr, Title: "Audit log", Kind: "Cannot record", Reason: "The last attempt to write the audit log failed, so recent operations may not be recorded. Operations continue; check disk space and permissions on the host.", Href: "/settings/audit", Action: "Open", At: in.Now})
		}
		switch a.State {
		case audit.StateUnavailable:
			add(attentionItem{Sev: attentionUnknown, Title: "Audit log", Kind: "Unavailable", Reason: a.Reason + " Operations continue, but their records may be missing.", Href: "/settings/audit", Action: "Open", At: in.Now})
		case audit.StateFull:
			add(attentionItem{Sev: attentionErr, Title: "Audit log", Kind: "Full", Reason: "The audit log reached its size limit. New operations are not being recorded. Export it, then provision more space.", Href: "/settings/audit", Action: "Open", At: in.Now})
		case audit.StateNearFull:
			add(attentionItem{Sev: attentionWarn, Title: "Audit log", Kind: "Nearly full", Reason: fmt.Sprintf("The audit log is %d%% full. Recording stops at the limit; nothing is deleted.", a.Percent()), Href: "/settings/audit", Action: "Open", At: in.Now})
		}
	}
	if in.HooksUnavailable {
		add(attentionItem{Sev: attentionUnknown, Title: "Webhook delivery history", Kind: "Unavailable", Reason: "Recorded deliveries could not be read, so none can be assumed fine.", Href: "/settings/webhooks", Action: "Open", At: in.Now})
	}

	items = append(items, backupAttention(in)...)
	items = append(items, hostAttention(in)...)

	// Most severe first, then newest. Items without a reported time follow the dated
	// ones of the same severity; ties keep a stable order.
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if ra, rb := severityRank(a.Sev), severityRank(b.Sev); ra != rb {
			return ra < rb
		}
		if a.At.IsZero() != b.At.IsZero() {
			return !a.At.IsZero()
		}
		if !a.At.Equal(b.At) {
			return a.At.After(b.At)
		}
		return a.Title < b.Title
	})
	return items
}

type containerProblem struct {
	Sev, Kind, Name, Status string
}

// problemOf reports whether a container belongs in the queue. An unmanaged container
// that exited 0 is not a problem; a managed one that is not running is shown as an
// observed state, not as a verdict.
func problemOf(c engine.ContainerInfo) (containerProblem, bool) {
	cl := classifyContainer(c)
	p := containerProblem{Name: c.Name, Status: c.Status + restartNote(c)}
	switch {
	case cl.Class == "failed":
		p.Sev, p.Kind = attentionErr, cl.Label
	case cl.Class == "restarting" || cl.Class == "unhealthy":
		p.Sev, p.Kind = attentionWarn, cl.Label
	case c.State == "exited" && cl.Class == "unknown":
		p.Sev, p.Kind = attentionUnknown, "Exit code unknown"
	case c.State == "exited" && c.Stack != "":
		p.Sev, p.Kind = attentionWarn, "Exited"
	case cl.Class == "unknown" && (c.State == "unknown" || c.State == "unreachable"):
		p.Sev, p.Kind = attentionUnknown, "State unknown"
	default:
		return p, false
	}
	return p, true
}

// restartNote appends the engine's restart count when it was read and is above
// zero. An unknown or zero count says nothing.
func restartNote(c engine.ContainerInfo) string {
	if c.RestartCount == nil || *c.RestartCount == 0 {
		return ""
	}
	if *c.RestartCount == 1 {
		return " · restarted 1 time"
	}
	return fmt.Sprintf(" · restarted %d times", *c.RestartCount)
}

// recentAttempt is one row of the dashboard's recent section.
type recentAttempt struct {
	Stack, Action, Actor, Tone, Outcome string
	At                                  time.Time
	// Href is where the record is shown: Attempts for the ledger, the stack's
	// History for a deploy record.
	Href string
}

func recentAttempts(attempts []stackAttempt, now time.Time, pendingAfter time.Duration, limit int) []recentAttempt {
	sorted := append([]stackAttempt(nil), attempts...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Record.StartedAt.After(sorted[j].Record.StartedAt) })
	var out []recentAttempt
	for _, a := range sorted {
		if len(out) == limit {
			break
		}
		r := a.Record
		row := recentAttempt{Stack: a.Stack, Action: capitalize(r.Input.Action), Actor: r.Input.Actor, At: r.StartedAt, Href: stackHref(a.Stack) + "/attempts"}
		switch r.State {
		case localattempts.ReturnedOK:
			row.Tone, row.Outcome = "ok", "Returned without an error"
		case localattempts.ReturnedError:
			row.Tone, row.Outcome = "err", "Returned an error"
		case localattempts.Pending:
			if now.Sub(r.StartedAt) <= pendingAfter {
				row.Tone, row.Outcome = "run", "In progress"
			} else {
				row.Tone, row.Outcome = "unknown", "Outcome unknown"
			}
		default:
			row.Tone, row.Outcome = "unknown", "Outcome unknown"
		}
		out = append(out, row)
	}
	return out
}

// recentLifecycle is the newest limit rows of the ledger and the deploy records
// together, by when they started.
func recentLifecycle(attempts []stackAttempt, deploys []stackDeploy, now time.Time, pendingAfter time.Duration, limit int) []recentAttempt {
	out := recentAttempts(attempts, now, pendingAfter, limit)
	for _, d := range deploys {
		r := d.Record
		row := recentAttempt{Stack: d.Stack, Action: capitalize(r.ActionName()), Actor: r.Actor, At: d.sentAt(), Href: stackHref(d.Stack) + "?tab=history"}
		switch {
		case r.Fenced:
			row.Tone, row.Outcome = "err", "Fenced"
		case r.Outcome == hostdeploy.OutcomeSucceeded:
			row.Tone, row.Outcome = "ok", "Succeeded"
		case r.Outcome == "" || r.Outcome == hostdeploy.OutcomeRunning:
			if now.Sub(d.sentAt()) <= pendingAfter {
				row.Tone, row.Outcome = "run", "In progress"
			} else {
				row.Tone, row.Outcome = "unknown", "No outcome yet"
			}
		case r.Outcome == hostdeploy.OutcomeUnknown:
			row.Tone, row.Outcome = "unknown", "Outcome unknown"
		default: // failed, declined, cancelled, as Dill said
			row.Tone, row.Outcome = "err", capitalize(r.Outcome)
		}
		out = append(out, row)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// attentionSnapshot is one read of every source the dashboard and the header pill use.
type attentionSnapshot struct {
	Stacks     []*store.Stack
	Containers []engine.ContainerInfo
	Images     []engine.ImageInfo
	Input      attentionInput
	Items      []attentionItem
	Recent     []recentAttempt
}

// readAttention reads the sources and builds the queue. Recorded outcomes need an
// interactive browser session, as on their own pages; without one they are not read
// and not reported.
func (h *Handler) readAttention(r *http.Request) attentionSnapshot {
	snap := attentionSnapshot{}
	in := attentionInput{Now: time.Now().UTC(), PendingAfter: 15 * time.Minute}
	if h.deployTimeout > 0 {
		in.PendingAfter = h.deployTimeout + time.Minute
	}
	var err error
	if h.store != nil {
		snap.Stacks, err = h.store.List()
		in.StacksUnavailable = err != nil
	}
	if h.agent != nil {
		snap.Containers, err = h.agent.Engine().ListContainers(r.Context())
		in.ContainersUnavailable = err != nil
		// A restart count costs one inspect per container, so read it only for the
		// containers that are restarting right now (the cache cap bounds the rest).
		var looping []int
		for i, c := range snap.Containers {
			if classifyContainer(c).Class == "restarting" {
				looping = append(looping, i)
			}
		}
		if len(looping) > 0 {
			subset := make([]engine.ContainerInfo, len(looping))
			for j, i := range looping {
				subset[j] = snap.Containers[i]
			}
			engine.AttachRestartCounts(r.Context(), h.agent.Engine(), subset)
			for j, i := range looping {
				snap.Containers[i].RestartCount = subset[j].RestartCount
			}
		}
		snap.Images, err = h.agent.Engine().ListImages(r.Context())
		in.ImagesUnavailable = err != nil
	}
	if in.StacksUnavailable {
		snap.Stacks = nil
	}
	if in.ContainersUnavailable {
		snap.Containers = nil
	}
	in.Stacks, in.Containers = snap.Stacks, snap.Containers
	if h.fleetOn(r) {
		in.Hosts = h.hosts.dir.List()
	}

	if h.auth != nil && auth.CookieAuthenticated(r) {
		if _, release, ok := h.auth.SessionContext(r); ok {
			defer release()
			if h.localAttempts != nil && !in.StacksUnavailable {
				for _, st := range snap.Stacks {
					rows, err := h.localAttempts.List(st.Name, st.CreatedAt)
					if err != nil {
						in.AttemptsUnavailable = true
						continue
					}
					for _, rec := range rows {
						in.Attempts = append(in.Attempts, stackAttempt{Stack: st.Name, Record: rec})
					}
				}
			}
			if h.hostDeploy != nil && !in.StacksUnavailable {
				in.Deploys, in.DeploysUnavailable = h.readDeploys(snap.Stacks)
			}
		}
	}
	if h.backup != nil {
		in.BackupInterval = h.backup.Settings().Interval
		in.Backups, err = h.backup.History()
		in.BackupsUnavailable = err != nil
		if err != nil {
			in.Backups = nil
		}
	}
	if h.audit != nil && auth.IsOwner(r) {
		st := h.audit.Status()
		in.Audit = &st
	}
	if h.webhooks != nil {
		endpoints, err := h.webhooks.Endpoints(r.Context())
		var deliveries []webhooks.Delivery
		if err == nil {
			deliveries, err = h.webhooks.Deliveries(r.Context(), "")
		}
		if err != nil {
			in.HooksUnavailable = true
		} else {
			names := map[string]string{}
			for _, ep := range endpoints {
				names[ep.ID] = ep.Name
			}
			for _, d := range deliveries {
				name, ok := names[d.EndpointID]
				if !ok {
					continue
				}
				in.Hooks = append(in.Hooks, hookOutcome{Endpoint: name, Status: d.Status, Attempts: d.Attempts, HTTPStatus: d.HTTPStatus, ErrorCategory: d.ErrorCategory, At: d.UpdatedAt})
			}
		}
	}

	snap.Input = in
	snap.Items = buildAttention(in)
	snap.Recent = recentLifecycle(in.Attempts, in.Deploys, in.Now, in.PendingAfter, 5)
	return snap
}

type attentionPageData struct {
	pageData
	Crumbs  []Crumb
	Items   []attentionItem
	Summary attentionSummary
}

// attentionPage lists every item in the queue.
func (h *Handler) attentionPage(w http.ResponseWriter, r *http.Request) {
	snap := h.readAttention(r)
	h.render(w, r, "attention.html", &attentionPageData{
		pageData: pageData{Page: "dashboard", ParentHref: "/"},
		Crumbs:   []Crumb{{Label: "Dashboard", Href: "/"}, {Label: "Needs attention"}},
		Items:    snap.Items, Summary: summarizeAttention(snap.Items),
	})
}

// attentionCount serves the header pill fragment. It is read lazily after page load so
// no page render waits on it. A failed request leaves the previous pill in place; the
// fragment never reports zero for a read that did not happen.
func (h *Handler) attentionCount(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	snap := h.readAttention(r)
	h.renderPartial(w, r, "attention-pill", struct {
		Count int
		Err   bool
	}{len(snap.Items), summarizeAttention(snap.Items).Err > 0})
}

// backupAttention reports a scheduled run that failed and has not been followed by a
// success, a schedule whose newest success is older than twice its interval, and an
// unreadable history. Manual-only installs are never "overdue".
func backupAttention(in attentionInput) []attentionItem {
	const href = "/settings/backup"
	if in.BackupsUnavailable {
		return []attentionItem{{Sev: attentionUnknown, Title: "Backup history", Kind: "Unavailable", Reason: "Recorded backups could not be read, so none can be assumed fine.", Href: href, Action: "Open", At: in.Now}}
	}
	var items []attentionItem
	var newestSched, newestOK *backup.Record
	for i := range in.Backups {
		rec := &in.Backups[i]
		if rec.Trigger == "schedule" && (newestSched == nil || rec.At.After(newestSched.At)) {
			newestSched = rec
		}
		if rec.Result == backup.Succeeded && (newestOK == nil || rec.At.After(newestOK.At)) {
			newestOK = rec
		}
	}
	// Alert while the newest scheduled run failed and no success (of any trigger) is
	// newer than it. A later manual failure does not clear it.
	if newestSched != nil && newestSched.Result != backup.Succeeded && (newestOK == nil || !newestOK.At.After(newestSched.At)) {
		reason := newestSched.Reason
		if reason == "" {
			reason = "No reason was recorded."
		}
		items = append(items, attentionItem{Sev: attentionErr, Title: "Scheduled backup", Kind: "Backup failed", Reason: reason, Href: href, Action: "Open", At: newestSched.At})
	}
	if in.BackupInterval > 0 && newestOK != nil && in.Now.Sub(newestOK.At) > 2*in.BackupInterval {
		items = append(items, attentionItem{Sev: attentionWarn, Title: "Backups", Kind: "Backup overdue",
			Reason: "The newest successful snapshot is older than twice the schedule interval.", Meta: scheduleLabel(in.BackupInterval),
			Href: href, Action: "Open", At: newestOK.At, AtLabel: "last success"})
	}
	return items
}

// readDeploys reads the sent deploy records of the host that deploys each stack.
// One unreadable stack makes the whole set unavailable rather than partial.
func (h *Handler) readDeploys(stacks []*store.Stack) ([]stackDeploy, bool) {
	var out []stackDeploy
	for _, st := range stacks {
		host, hosted := h.deployHost(st)
		if !hosted {
			continue
		}
		recs, err := h.hostDeploy.Store.List(st.Name)
		if err != nil {
			return nil, true
		}
		name := h.hostName(host)
		for _, rec := range recs {
			if rec.Host == host && rec.State != hostdeploy.StateReviewed {
				out = append(out, stackDeploy{Stack: st.Name, HostName: name, Record: rec})
			}
		}
	}
	return out, false
}
