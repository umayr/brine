package web

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
)

// auditPageSize is how many rows a page starts with and adds each time.
const auditPageSize = 100

type auditRow struct {
	audit.Entry
	auditWords
	Tone, Label string
	ISO, Exact  string
	// NoHost leaves the host out of the list: it is Brine's own, or the
	// subject already names it.
	NoHost bool
}

type auditPageData struct {
	pageData
	Status      audit.Status
	Unavailable bool
	Rows        []auditRow
	Matching    int
	Filter      string
	PageNo      int
	NextHref    string
	Shown       int
}

// auditAllowed admits only the owner (browser session or owner API token). Members,
// scoped keys and unauthenticated development mode are refused.
func auditAllowed(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	if !auth.Authenticated(r) {
		http.Error(w, "Authentication is required", http.StatusUnauthorized)
		return false
	}
	if !auth.IsOwner(r) {
		http.Error(w, "The audit log is available to administrators only", http.StatusForbidden)
		return false
	}
	return true
}

func auditTone(result string) (string, string) {
	switch result {
	case audit.ResultAccepted:
		return "ok", "Accepted"
	case audit.ResultRefused:
		return "warn", "Refused"
	case audit.ResultInvalid:
		return "neutral", "Invalid"
	case audit.ResultStarted:
		return "neutral", "Started"
	}
	return "err", "Error"
}

func (h *activityPages) settingsAudit(w http.ResponseWriter, r *http.Request) {
	if !auditAllowed(w, r) {
		return
	}
	data := &auditPageData{pageData: h.head(r, "settings"), Filter: r.URL.Query().Get("q")}
	if len(data.Filter) > 128 {
		data.Filter = data.Filter[:128]
	}
	data.PageNo, _ = strconv.Atoi(r.URL.Query().Get("page"))
	data.PageNo = min(max(data.PageNo, 1), 10000)
	// The log holds a host's ID, and the filter takes its name too.
	host, _ := h.HostNamed(r.Context(), strings.TrimSpace(data.Filter))
	page, err := h.Audit.ReadAttempts(data.Filter, host, 0, data.PageNo*auditPageSize)
	data.Status = page.Status
	if errors.Is(err, audit.ErrUnavailable) {
		data.Unavailable = true
	} else {
		data.Matching = page.Total
		for _, e := range page.Entries {
			tone, label := auditTone(e.Result)
			// The log keeps the stable ID; only the page names it.
			local := e.Host == audit.LocalHost
			if local {
				e.Host = h.machineName(r.Context())
			}
			data.Rows = append(data.Rows, auditRow{Entry: e, Tone: tone, Label: label, NoHost: local,
				ISO: e.Time.Format(time.RFC3339), Exact: e.Time.UTC().Format("2006-01-02 15:04:05 UTC")})
		}
		h.inWords(r.Context(), data.Rows)
	}
	data.Shown = len(data.Rows)
	link := func(page int) string {
		q := url.Values{}
		if data.Filter != "" {
			q.Set("q", data.Filter)
		}
		if page > 1 {
			q.Set("page", strconv.Itoa(page))
		}
		if len(q) == 0 {
			return "/settings/audit"
		}
		return "/settings/audit?" + q.Encode()
	}
	if data.Shown < data.Matching {
		data.NextHref = link(data.PageNo + 1)
	}
	if r.Header.Get("HX-Request") != "" { // the filter, as it is typed
		w.Header().Set("HX-Replace-Url", link(data.PageNo))
	}
	h.render(w, "settings/audit.html", data)
}

// settingsAuditExport streams a snapshot of the raw JSON lines. An unreadable log is refused,
// never exported as an empty file.
func (h *activityPages) settingsAuditExport(w http.ResponseWriter, r *http.Request) {
	if !auditAllowed(w, r) {
		return
	}
	rc, err := h.Audit.Snapshot()
	if err != nil {
		http.Error(w, "The audit log is unavailable", http.StatusServiceUnavailable)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Disposition", `attachment; filename="brine-audit.jsonl"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = io.Copy(w, rc)
}
