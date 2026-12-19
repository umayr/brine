package web

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/localattempts"
	"github.com/umayr/brine/internal/store"
)

// activitySession allows only an interactive browser session. The ledger and the
// recovery records carry request, journal and revision IDs, so neither a bearer
// token nor --no-auth reads them.
func (h *Handler) activitySession(w http.ResponseWriter, r *http.Request) (*http.Request, func(), bool) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "DENY")
	if h.auth == nil || !auth.CookieAuthenticated(r) {
		http.Error(w, "An interactive admin session is required for activity.", http.StatusForbidden)
		return r, nil, false
	}
	ctx, release, ok := h.auth.SessionContext(r)
	if !ok {
		http.Error(w, "Session expired", http.StatusForbidden)
		return r, nil, false
	}
	return r.WithContext(ctx), release, true
}

// activitySnapshot is one read of every source. Each source reports its own state,
// so one unreadable source never hides, or fakes, another.
type activitySnapshot struct {
	Records []activityRecord
	Sources []activitySource
	// Remarks are notes about a source that was read but is incomplete.
	Remarks []activitySource
}

func (s activitySnapshot) source(key string) activitySource {
	for _, src := range s.Sources {
		if src.Key == key {
			return src
		}
	}
	return activitySource{Key: key, State: "unavailable"}
}

func (h *Handler) readActivity(ctx context.Context, now time.Time) activitySnapshot {
	pendingAfter := 15 * time.Minute
	if h.deployTimeout > 0 {
		pendingAfter = h.deployTimeout + time.Minute
	}
	var stacks []*store.Stack
	stacksErr := h.store == nil
	if h.store != nil {
		var err error
		stacks, err = h.store.List()
		stacksErr = err != nil
	}
	var snap activitySnapshot
	add := func(key, label, state, reason string, recs []activityRecord) {
		snap.Sources = append(snap.Sources, activitySource{key, label, state, reason})
		snap.Records = append(snap.Records, recs...)
	}
	const stackReason = "The stack list could not be read."

	// Local lifecycle attempt ledger. Off is not the same as no activity.
	switch {
	case h.localAttempts == nil:
		add(srcAttempts, "Local attempts", "off", "Local attempt history is off.", nil)
	case stacksErr:
		add(srcAttempts, "Local attempts", "unavailable", stackReason, nil)
	default:
		attempts, failed := h.groupAttempts(stacks)
		if failed {
			add(srcAttempts, "Local attempts", "unavailable", "The attempt ledger could not be read.", nil)
		} else {
			add(srcAttempts, "Local attempts", "ok", "", attemptRecords(attempts, now, pendingAfter))
		}
	}

	// Remote manual deployment and attended lifecycle requests. Never provisions the
	// ledger and never waits for, or takes the place of, an operation's lock: when a
	// writer holds it the source is busy, which is not the same as unavailable.
	var intents []store.ManualDeploymentIntent
	var intentsErr error
	switch reader := h.store.(type) {
	case interface {
		ReadManualIntentsIfIdle() ([]store.ManualDeploymentIntent, error)
	}:
		intents, intentsErr = reader.ReadManualIntentsIfIdle()
	case interface {
		ExistingManualIntents() ([]store.ManualDeploymentIntent, error)
	}:
		intents, intentsErr = reader.ExistingManualIntents()
	default:
		intentsErr = store.ErrManualIntent
	}
	switch {
	case errors.Is(intentsErr, store.ErrManualBusy):
		add(srcManual, "Remote requests", "busy", "The request ledger is in use by another operation right now. Try again in a moment.", nil)
	case intentsErr != nil:
		add(srcManual, "Remote requests", "unavailable", "The request ledger could not be read.", nil)
	default:
		add(srcManual, "Remote requests", "ok", "", manualRecords(intents, h.remoteEnabled))
	}

	// Git auto-deploy policy stored with each stack.
	if stacksErr {
		add(srcGit, "Git auto-deploy", "unavailable", stackReason, nil)
	} else {
		add(srcGit, "Git auto-deploy", "ok", "", gitRecords(stacks, h.remoteEnabled))
	}

	// Incoming webhook requests (newest 200 as kept by the webhook store).
	if h.webhooks == nil {
		add(srcWebhooks, "Webhook requests", "off", "Webhooks are not configured.", nil)
	} else if reqs, err := h.webhooks.Requests(ctx, ""); err != nil {
		add(srcWebhooks, "Webhook requests", "unavailable", "The webhook request store could not be read.", nil)
	} else {
		names := activityNames{RemoteHosts: map[string]string{}, HostNames: h.hostName}
		for _, in := range intents {
			names.RemoteHosts[in.Target] = in.Host
		}
		for _, st := range stacks {
			if p := st.RemoteGit; p != nil && p.Target != "" && p.Host != "" {
				names.RemoteHosts[p.Target] = p.Host
			}
		}
		resolved := false
		if resolver, ok := h.webhookDispatcher.(ActivityNameResolver); ok {
			if sn, local, err := resolver.ActivityNames(); err == nil {
				names.Stacks, names.LocalTarget, resolved = sn, local, true
			}
		}
		if !resolved {
			snap.Remarks = append(snap.Remarks, activitySource{"webhook-names", "Webhook stack names", "note", "Stack and target names for webhook requests could not be resolved, so those rows show an unknown stack or target and are left out of the stack filter."})
		}
		add(srcWebhooks, "Webhook requests", "ok", "", webhookRecords(reqs, names))
	}
	// Deploys through paired hosts and Brine's own agent. One unreadable record
	// makes the source unavailable; a partial list is never shown as complete.
	switch {
	case h.hostDeploy == nil:
		add(srcDeploys, "Host deploys", "off", "Host deploys are off.", nil)
	case stacksErr:
		add(srcDeploys, "Host deploys", "unavailable", stackReason, nil)
	default:
		var recs []*hostdeploy.Record
		failed := false
		for _, st := range stacks {
			rows, err := h.hostDeploy.Store.List(st.Name)
			if err != nil {
				failed = true
				break
			}
			recs = append(recs, rows...)
		}
		if failed {
			add(srcDeploys, "Host deploys", "unavailable", "Deploy records could not be read.", nil)
		} else {
			add(srcDeploys, "Host deploys", "ok", "", deployRecords(recs, h.hostName, now, pendingAfter))
		}
	}
	snap.Records = mergeActivity(snap.Records)
	crossLinkWebhookAttempts(snap.Records)
	return snap
}

type activityChip struct {
	Key, Label, Href string
	Count            int
	Pressed          bool
}

type activityPageData struct {
	pageData
	Crumbs                   []Crumb
	Rows                     []activityRecord
	Filter                   activityFilter
	Chips                    []activityChip
	Stacks, Targets          []string
	Sources, Problems, Notes []activitySource
	Remarks                  []activitySource
	Total, Matching          int
	From, To                 int
	PageNo, Pages            int
	PrevHref, NextHref       string
	ClearHref                string
}

func activityFilterFrom(r *http.Request) activityFilter {
	q := r.URL.Query()
	trim := func(s string) string {
		s = strings.TrimSpace(s)
		if len(s) > 200 {
			s = s[:200]
		}
		return s
	}
	f := activityFilter{Q: trim(q.Get("q")), Stack: trim(q.Get("stack")), Target: trim(q.Get("target"))}
	for _, o := range activityOutcomes {
		if q.Get("outcome") == o.Key {
			f.Outcome = o.Key
		}
	}
	return f
}

func distinct(records []activityRecord, get func(activityRecord) string) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range records {
		if v := get(r); v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

func (h *Handler) activityList(w http.ResponseWriter, r *http.Request) {
	r, release, ok := h.activitySession(w, r)
	if !ok {
		return
	}
	defer release()
	snap := h.readActivity(r.Context(), time.Now().UTC())
	if r.Context().Err() != nil {
		return
	}
	f := activityFilterFrom(r)
	page := 1
	if n := r.URL.Query().Get("page"); n != "" && len(n) <= 6 {
		page = 0
		for _, c := range n {
			if c < '0' || c > '9' {
				page = 1
				break
			}
			page = page*10 + int(c-'0')
		}
	}

	// Chip counts ignore the outcome filter so they show the distribution.
	base := activityFilter{Q: f.Q, Stack: f.Stack, Target: f.Target}
	scoped := base.apply(snap.Records)
	counts := map[string]int{}
	for _, rec := range scoped {
		counts[rec.Outcome]++
	}
	chips := []activityChip{{Key: "", Label: "All", Count: len(scoped), Href: "/activity" + base.query(1), Pressed: f.Outcome == ""}}
	for _, o := range activityOutcomes {
		next := base
		next.Outcome = o.Key
		chips = append(chips, activityChip{Key: o.Key, Label: o.Label, Count: counts[o.Key], Href: "/activity" + next.query(1), Pressed: f.Outcome == o.Key})
	}
	matching := f.apply(snap.Records)
	start, end, page, pages := pageOf(len(matching), page, activityPageSize)
	data := &activityPageData{
		pageData: pageData{Page: "activity"},
		Crumbs:   []Crumb{{Label: "Activity"}},
		Rows:     matching[start:end], Filter: f, Chips: chips,
		Stacks:  distinct(snap.Records, func(a activityRecord) string { return a.Stack }),
		Targets: distinct(snap.Records, func(a activityRecord) string { return a.Target }),
		Total:   len(snap.Records), Matching: len(matching), From: start + 1, To: end, PageNo: page, Pages: pages,
		ClearHref: "/activity",
	}
	if len(matching) == 0 {
		data.From = 0
	}
	for _, s := range snap.Sources {
		data.Sources = append(data.Sources, s)
		switch s.State {
		case "unavailable":
			data.Problems = append(data.Problems, s)
		case "off", "busy":
			data.Notes = append(data.Notes, s)
		}
	}
	data.Remarks = snap.Remarks
	if page > 1 {
		data.PrevHref = "/activity" + f.query(page-1)
	}
	if page < pages {
		data.NextHref = "/activity" + f.query(page+1)
	}
	w.Header().Set("Cache-Control", "no-store")
	h.render(w, r, "activity/index.html", data)
}

type activityDetailData struct {
	pageData
	Crumbs []Crumb
	Rec    activityRecord
	Source activitySource
}

type activityMissingData struct {
	pageData
	Crumbs []Crumb
	Source activitySource
}

func (h *Handler) activityDetail(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	r, release, ok := h.activitySession(w, r)
	if !ok {
		return
	}
	defer release()
	// Only <kind>-<32 hex> is accepted; nothing else reaches a source.
	if !validActivityID(id) {
		http.NotFound(w, r)
		return
	}
	snap := h.readActivity(r.Context(), time.Now().UTC())
	if r.Context().Err() != nil {
		return
	}
	for _, rec := range snap.Records {
		if rec.ID == id {
			w.Header().Set("Cache-Control", "no-store")
			h.render(w, r, "activity/detail.html", &activityDetailData{
				pageData: pageData{Page: "activity", ParentHref: "/activity"},
				Crumbs:   []Crumb{{Label: "Activity", Href: "/activity"}, {Label: rec.Action + " " + rec.Stack}},
				Rec:      rec, Source: snap.source(rec.Kind),
			})
			return
		}
	}
	// A record whose source could not be read is unavailable, not missing.
	key := map[byte]string{'a': srcAttempts, 'm': srcManual, 'g': srcGit, 'w': srcWebhooks, 'd': srcDeploys}[id[0]]
	if src := snap.source(key); src.State == "unavailable" || src.State == "busy" {
		if src.State == "busy" {
			w.Header().Set("Retry-After", "2")
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		h.render(w, r, "activity/missing.html", &activityMissingData{
			pageData: pageData{Page: "activity", ParentHref: "/activity"},
			Crumbs:   []Crumb{{Label: "Activity", Href: "/activity"}, {Label: "Unavailable"}},
			Source:   src,
		})
		return
	}
	http.NotFound(w, r)
}

// groupAttempts reads the ledger once and groups it by the stacks that exist. A
// record belongs to a stack only if it was registered at the stack's current
// creation time, so a deleted and recreated stack does not inherit old rows. A
// reader without ListAll (a test or fixture) falls back to one read per stack.
func (h *Handler) groupAttempts(stacks []*store.Stack) ([]stackAttempt, bool) {
	var out []stackAttempt
	if lister, ok := h.localAttempts.(localattempts.Lister); ok {
		all, err := lister.ListAll()
		if err != nil {
			return nil, true
		}
		byName := make(map[string]*store.Stack, len(stacks))
		for _, st := range stacks {
			byName[st.Name] = st
		}
		for _, rec := range all {
			if st := byName[rec.Input.Stack]; st != nil && rec.Input.RegisteredAt.Equal(st.CreatedAt.UTC()) {
				out = append(out, stackAttempt{Stack: st.Name, Record: rec})
			}
		}
		return out, false
	}
	for _, st := range stacks {
		rows, err := h.localAttempts.List(st.Name, st.CreatedAt)
		if err != nil {
			return nil, true
		}
		for _, rec := range rows {
			out = append(out, stackAttempt{Stack: st.Name, Record: rec})
		}
	}
	return out, false
}
