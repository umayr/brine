package web

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/auth"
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
		var attempts []stackAttempt
		failed := false
		for _, st := range stacks {
			rows, err := h.localAttempts.List(st.Name, st.CreatedAt)
			if err != nil {
				failed = true
				break
			}
			for _, rec := range rows {
				attempts = append(attempts, stackAttempt{Stack: st.Name, Record: rec})
			}
		}
		if failed {
			add(srcAttempts, "Local attempts", "unavailable", "The attempt ledger could not be read.", nil)
		} else {
			add(srcAttempts, "Local attempts", "ok", "", attemptRecords(attempts, now, pendingAfter))
		}
	}

	// Remote manual deployment and attended lifecycle requests. Never provisions the ledger.
	if reader, ok := h.store.(interface {
		ExistingManualIntents() ([]store.ManualDeploymentIntent, error)
	}); !ok {
		add(srcManual, "Remote requests", "unavailable", "This store cannot read the request ledger.", nil)
	} else if rows, err := reader.ExistingManualIntents(); err != nil {
		add(srcManual, "Remote requests", "unavailable", "The request ledger could not be read.", nil)
	} else {
		add(srcManual, "Remote requests", "ok", "", manualRecords(rows, h.remoteEnabled))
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
		var names activityNames
		if resolver, ok := h.webhookDispatcher.(ActivityNameResolver); ok {
			if s, local, err := resolver.ActivityNames(); err == nil {
				names = activityNames{Stacks: s, LocalTarget: local}
			}
		}
		add(srcWebhooks, "Webhook requests", "ok", "", webhookRecords(reqs, names))
	}
	snap.Records = mergeActivity(snap.Records)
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
		case "off":
			data.Notes = append(data.Notes, s)
		}
	}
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
	// Validate before any session work or lookup: only <kind>-<32 hex> is accepted.
	if !validActivityID(id) {
		http.NotFound(w, r)
		return
	}
	r, release, ok := h.activitySession(w, r)
	if !ok {
		return
	}
	defer release()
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
	key := map[byte]string{'a': srcAttempts, 'm': srcManual, 'g': srcGit, 'w': srcWebhooks}[id[0]]
	if src := snap.source(key); src.State == "unavailable" {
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
