package web

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
)

// activityPages are what happened, and the audit log.
type activityPages struct{ *Handler }

func (h *activityPages) routes(r router) {
	r.short.Get("/activity", h.activityList)
	r.short.Get("/activity/{id}", h.activityDetail)
	r.short.Get("/settings/audit", h.settingsAudit)
	r.short.Get("/settings/audit/export", h.settingsAuditExport)
}

// activitySession allows only an interactive browser session. The ledger and the
// recovery records carry request, journal and revision IDs, so neither a bearer
// token nor --no-auth reads them.
func (h *activityPages) activitySession(w http.ResponseWriter, r *http.Request) (*http.Request, func(), bool) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "DENY")
	if !auth.CookieAuthenticated(r) {
		http.Error(w, "An interactive admin session is required for activity.", http.StatusForbidden)
		return r, nil, false
	}
	ctx, release, ok := h.Auth.SessionContext(r)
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

func (h *activityPages) readActivity(ctx context.Context, now time.Time) activitySnapshot {
	pendingAfter := h.Deploys.PendingAfter()
	var snap activitySnapshot
	add := func(key, label, state, reason string, recs []activityRecord) {
		snap.Sources = append(snap.Sources, activitySource{key, label, state, reason})
		snap.Records = append(snap.Records, recs...)
	}

	// Incoming webhook requests (newest 200 as kept by the webhook store).
	if h.Webhooks == nil {
		add(srcWebhooks, "Webhook requests", "off", "Webhooks are not configured.", nil)
	} else if reqs, err := h.Webhooks.Requests(ctx, ""); err != nil {
		add(srcWebhooks, "Webhook requests", "unavailable", "The webhook request store could not be read.", nil)
	} else {
		names := activityNames{HostNames: h.hostName}
		resolved := false
		if resolver, ok := h.Triggers.(ActivityNameResolver); ok {
			if sn, local, err := resolver.ActivityNames(); err == nil {
				names.Stacks, names.LocalTarget, resolved = sn, local, true
			}
		}
		if !resolved {
			snap.Remarks = append(snap.Remarks, activitySource{"webhook-names", "Webhook stack names", "note", "Stack and target names for webhook requests could not be resolved, so those rows show an unknown stack or target and are left out of the stack filter."})
		}
		add(srcWebhooks, "Webhook requests", "ok", "", webhookRecords(reqs, names))
	}
	// Deploys through paired hosts and Brine's own agent, of removed stacks too.
	// With records that cannot be read the source is unavailable and names their
	// stacks: the others are shown, and never as a complete list.
	if stacks, err := h.Deploys.Requests.Store.Stacks(); err != nil {
		add(srcDeploys, "Deploys", "unavailable", "Deploy records could not be read.", nil)
	} else {
		var recs []*hostdeploy.Record
		var unread []string
		for _, stack := range stacks {
			rows, err := h.Deploys.Requests.Store.List(stack)
			if err != nil {
				unread = append(unread, stack)
			}
			recs = append(recs, rows...)
		}
		rows := deployRecords(recs, h.hostName, now, pendingAfter)
		if len(unread) > 0 {
			add(srcDeploys, "Some deploys", "unavailable", "Not every deploy record of "+andWords(unread)+" could be read.", rows)
		} else {
			add(srcDeploys, "Deploys", "ok", "", rows)
		}
	}
	snap.Records = mergeActivity(oncePerRun(snap.Records))
	return snap
}

type activityChip struct {
	Key, Label, Href string
	Count            int
	Pressed          bool
}

type activityPageData struct {
	pageData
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

func (h *activityPages) activityList(w http.ResponseWriter, r *http.Request) {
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
		pageData: h.head(r, "activity"),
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
	data.Remarks = snap.Remarks
	if page > 1 {
		data.PrevHref = "/activity" + f.query(page-1)
	}
	if page < pages {
		data.NextHref = "/activity" + f.query(page+1)
	}
	w.Header().Set("Cache-Control", "no-store")
	h.render(w, "activity/index.html", data)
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

func (h *activityPages) activityDetail(w http.ResponseWriter, r *http.Request) {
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
			h.render(w, "activity/detail.html", &activityDetailData{
				pageData: h.head(r, "activity").under("/activity"),
				Crumbs:   []Crumb{{Label: "Activity", Href: "/activity"}, {Label: rec.Action + " " + rec.Stack}},
				Rec:      rec, Source: snap.source(rec.Kind),
			})
			return
		}
	}
	// A record whose source could not be read is unavailable, not missing.
	key := map[byte]string{'w': srcWebhooks, 'd': srcDeploys}[id[0]]
	if src := snap.source(key); src.State == "unavailable" {
		w.WriteHeader(http.StatusServiceUnavailable)
		h.render(w, "activity/missing.html", &activityMissingData{
			pageData: h.head(r, "activity").under("/activity"),
			Crumbs:   []Crumb{{Label: "Activity", Href: "/activity"}, {Label: "Unavailable"}},
			Source:   src,
		})
		return
	}
	http.NotFound(w, r)
}
