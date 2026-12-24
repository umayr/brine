package web

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
)

// auditPageSize bounds the rows rendered on one page.
const auditPageSize = 100

type auditRow struct {
	audit.Entry
	Tone, Label string
	ISO, Exact  string
	// ShortRevision is the revision cut to 12 characters after any "sha256:",
	// as Git shortens a commit; the whole one is shown on hover.
	ShortRevision string
}

func shortRevision(r string) string {
	r = strings.TrimPrefix(r, "sha256:")
	if len(r) > 12 {
		r = r[:12]
	}
	return r
}

type auditPageData struct {
	pageData
	Status      audit.Status
	Unavailable bool
	Rows        []auditRow
	Total       int
	Filter      string
	PageNo      int
	PrevHref    string
	NextHref    string
	From, To    int
	UsedLabel   string
	MaxLabel    string
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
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

func (h *Handler) settingsAudit(w http.ResponseWriter, r *http.Request) {
	if !auditAllowed(w, r) {
		return
	}
	data := &auditPageData{pageData: pageData{Page: "settings"}, Filter: r.URL.Query().Get("q")}
	if len(data.Filter) > 128 {
		data.Filter = data.Filter[:128]
	}
	data.PageNo, _ = strconv.Atoi(r.URL.Query().Get("page"))
	if data.PageNo < 1 {
		data.PageNo = 1
	}
	if h.audit == nil {
		data.Unavailable = true
		data.Status = audit.Status{State: audit.StateUnavailable, Reason: "The audit log is not configured."}
	} else {
		page, err := h.audit.Read(data.Filter, (data.PageNo-1)*auditPageSize, auditPageSize)
		data.Status = page.Status
		if errors.Is(err, audit.ErrUnavailable) {
			data.Unavailable = true
		} else {
			data.Total = page.Total
			for _, e := range page.Entries {
				tone, label := auditTone(e.Result)
				// The log keeps the stable ID; only the page names it.
				if e.Host == audit.LocalHost {
					e.Host = h.machineName(r.Context())
				}
				data.Rows = append(data.Rows, auditRow{Entry: e, Tone: tone, Label: label,
					ISO: e.Time.Format(time.RFC3339), Exact: e.Time.UTC().Format("2006-01-02 15:04:05 UTC"), ShortRevision: shortRevision(e.Revision)})
			}
		}
	}
	data.UsedLabel, data.MaxLabel = humanBytes(data.Status.Used), humanBytes(data.Status.Max)
	if data.Total > 0 {
		data.From = (data.PageNo-1)*auditPageSize + 1
		data.To = data.From + len(data.Rows) - 1
	}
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
	if data.PageNo > 1 {
		data.PrevHref = link(data.PageNo - 1)
	}
	if data.To < data.Total {
		data.NextHref = link(data.PageNo + 1)
	}
	h.render(w, r, "settings/audit.html", data)
}

// settingsAuditExport streams a snapshot of the raw JSON lines. An unreadable log is refused,
// never exported as an empty file.
func (h *Handler) settingsAuditExport(w http.ResponseWriter, r *http.Request) {
	if !auditAllowed(w, r) {
		return
	}
	if h.audit == nil {
		http.Error(w, "The audit log is unavailable", http.StatusServiceUnavailable)
		return
	}
	rc, err := h.audit.Snapshot()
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
