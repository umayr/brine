package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/metricshistory"
	"github.com/umayr/brine/internal/switches"
)

// clearAges are the ages the settings page offers, in days. The API accepts any
// whole number of days up to metricshistory.MaxAgeDays.
var clearAges = []int{7, 30, 90, 180, 365}

type clearOption struct{ Value, Label string }

type metricsHistorySettingsData struct {
	Switch featureSwitch
	// Kept says there is a history to show, recording or not.
	Kept bool
	pageData
	On        bool
	Recording bool
	Reason    string
	Path      string
	Size      string
	SizeKnown bool
	KeepDays  int // 0 keeps all there is room for
	MaxDays   int
	Done      string
	Error     string
	// Hosts are the hosts with history in the file, and All hosts; Ages are
	// the ages to clear. ClearError replaces the form when the file cannot be read.
	Hosts      []clearOption
	Ages       []clearOption
	ClearError string
}

// clearReview is what a clear would delete, shown before it is confirmed.
type clearReview struct {
	Host     string // "" for every host
	Scope    string
	Days     int
	Before   time.Time
	Samples  int64
	From, To time.Time // zero when Samples is 0
	Size     string
}

type clearOutcome struct{ Tone, Title, Text string }

type metricsHistoryClearData struct {
	pageData
	Review  clearReview
	Outcome *clearOutcome
}

// settingsMetricsHistory says whether metrics history records, where its file
// is and how big it is, and offers to set how many days are kept and to clear
// what is older than a chosen age. Recording itself changes only at restart.
func (h *hostPages) settingsMetricsHistory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !auth.IsOwner(r) {
		http.Error(w, "Only the owner can open this page", http.StatusForbidden)
		return
	}
	h.metricsHistoryPage(w, r, &metricsHistorySettingsData{})
}

// settingsMetricsHistoryKeep saves how many days are kept, and deletes what is
// older at once. It is CSRF checked by the middleware.
func (h *hostPages) settingsMetricsHistoryKeep(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !auth.IsOwner(r) {
		http.Error(w, "Only the owner can change how long metrics history is kept", http.StatusForbidden)
		return
	}
	if h.History == nil {
		http.Error(w, "Metrics history is off", http.StatusNotFound)
		return
	}
	if h.File.MetricsHistory.Keep != nil {
		w.WriteHeader(http.StatusConflict)
		h.metricsHistoryPage(w, r, &metricsHistorySettingsData{Error: setByFile})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if r.ParseForm() != nil || !r.PostForm.Has("days") {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	days := 0
	if typed := r.PostForm.Get("days"); typed != "" {
		var err error
		if days, err = strconv.Atoi(typed); err != nil || days == 0 {
			days = -1 // refused by Keep below
		}
	}
	if err := h.History.Keep(r.Context(), days); err != nil {
		w.WriteHeader(clearStatus(err))
		h.metricsHistoryPage(w, r, &metricsHistorySettingsData{Error: sentence(strings.TrimSuffix(err.Error(), ".")) + "."})
		return
	}
	audit.NoteOption(r.Context(), fmt.Sprintf("days=%d", days))
	data := &metricsHistorySettingsData{Done: "Saved."}
	if days > 0 {
		n, err := h.History.Clear(r.Context(), "", time.Now().AddDate(0, 0, -days))
		audit.NoteOption(r.Context(), fmt.Sprintf("deleted=%d", n))
		data.Done = fmt.Sprintf("Saved. Deleted %d samples older than %d days.", n, days)
		if err != nil {
			data.Done, data.Error = "", fmt.Sprintf("Saved, but %s. Brine tries again every hour.", err)
		}
	}
	h.metricsHistoryPage(w, r, data)
}

func (h *hostPages) metricsHistoryPage(w http.ResponseWriter, r *http.Request, data *metricsHistorySettingsData) {
	data.pageData = h.head(r, "settings")
	data.Switch = h.switchOf(r, switches.MetricsHistory, h.History != nil)
	data.On = h.history() != nil
	if h.History != nil {
		st := h.History.Status()
		data.Kept, data.Recording, data.Reason, data.Path = true, st.Recording, st.Reason, st.Path
		data.KeepDays, data.MaxDays = st.KeepDays, metricshistory.MaxAgeDays
		if st.Size >= 0 {
			data.Size, data.SizeKnown = formatBytes(st.Size), true
		}
		data.Ages = clearAgeOptions()
		hosts, err := h.clearHosts(r.Context())
		if err != nil {
			data.ClearError = "The metrics history cannot be read, so it cannot be cleared here. Recording is unaffected."
		} else {
			data.Hosts = hosts
		}
	}
	h.render(w, "settings/metrics-history.html", data)
}

func clearAgeOptions() []clearOption {
	var ages []clearOption
	for _, d := range clearAges {
		label := fmt.Sprintf("%d days", d)
		if d == 365 {
			label = "1 year"
		}
		ages = append(ages, clearOption{strconv.Itoa(d), label})
	}
	return ages
}

// clearHosts lists All hosts, then each host with history in the file. A host
// that is no longer paired is listed by its ID.
func (h *hostPages) clearHosts(ctx context.Context) ([]clearOption, error) {
	ids, err := h.History.Hosts(ctx)
	if err != nil {
		return nil, err
	}
	options := []clearOption{{"", "All hosts"}}
	for _, id := range ids {
		options = append(options, clearOption{id, h.historyHostName(ctx, id)})
	}
	return options, nil
}

func (h *hostPages) historyHostName(ctx context.Context, id string) string {
	if name := h.hostNames(ctx)[id]; name != "" {
		return name
	}
	return "Not paired (" + id + ")"
}

// scopeName says a clear's host in words, for the people reading the page.
func (h *hostPages) scopeName(ctx context.Context, host string) string {
	if host == "" {
		return "all hosts"
	}
	return "host " + h.historyHostName(ctx, host)
}

// settingsMetricsHistoryClear shows what a clear would delete: the samples
// older than the chosen age, of one host or every host, with their time range
// and the file's size. Nothing is deleted here.
func (h *hostPages) settingsMetricsHistoryClear(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !auth.IsOwner(r) {
		http.Error(w, "Only the owner can clear metrics history", http.StatusForbidden)
		return
	}
	if h.History == nil {
		http.Error(w, "Metrics history is off", http.StatusNotFound)
		return
	}
	host := r.URL.Query().Get("host")
	days, err := strconv.Atoi(r.URL.Query().Get("days"))
	if err != nil {
		days = 0 // refused by Cutoff below
	}
	before, err := metricshistory.Cutoff(r.Context(), h.History, host, days, time.Now())
	if err != nil {
		h.clearFailed(w, err)
		return
	}
	p, err := h.History.Preview(r.Context(), host, before)
	if err != nil {
		h.clearFailed(w, err)
		return
	}
	review := clearReview{Host: host, Scope: h.scopeName(r.Context(), host), Days: days, Before: before, Samples: p.Samples, From: p.From, To: p.To, Size: "unknown"}
	if st := h.History.Status(); st.Size >= 0 {
		review.Size = formatBytes(st.Size)
	}
	h.render(w, "settings/metrics-history-clear.html", &metricsHistoryClearData{pageData: h.head(r, "settings"), Review: review})
}

// settingsMetricsHistoryClearRun deletes what the review showed: the samples
// before the reviewed cutoff, of the reviewed host. It is owner-only and CSRF
// checked by the middleware; the audit entry holds the scope and the count.
func (h *hostPages) settingsMetricsHistoryClearRun(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !auth.IsOwner(r) {
		http.Error(w, "Only the owner can clear metrics history", http.StatusForbidden)
		return
	}
	if h.History == nil {
		http.Error(w, "Metrics history is off", http.StatusNotFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if r.ParseForm() != nil {
		http.Error(w, "Invalid clear request", http.StatusBadRequest)
		return
	}
	host := r.PostForm.Get("host")
	days, err := strconv.Atoi(r.PostForm.Get("days"))
	if err != nil {
		days = 0 // refused by Cutoff below
	}
	// The host and age are checked again; the cutoff is the one reviewed, so
	// exactly the rows the review counted are the rows deleted.
	latest, err := metricshistory.Cutoff(r.Context(), h.History, host, days, time.Now())
	if err != nil {
		h.clearFailed(w, err)
		return
	}
	unix, err := strconv.ParseInt(r.PostForm.Get("before"), 10, 64)
	if err != nil {
		http.Error(w, "Invalid clear cutoff; review the clear again", http.StatusBadRequest)
		return
	}
	before := time.Unix(unix, 0).UTC()
	// Never newer than the age allows, which is what the audit entry records.
	if !r.PostForm.Has("host") || before.After(latest) || before.Before(time.Now().AddDate(0, 0, -metricshistory.MaxAgeDays-1)) {
		http.Error(w, "Invalid clear cutoff; review the clear again", http.StatusBadRequest)
		return
	}
	// The audit entry names the host by its ID, not by the name a page shows.
	object := "all hosts"
	if host != "" {
		object = "host " + host
	}
	audit.NoteObject(r.Context(), object)
	scope := h.scopeName(r.Context(), host)
	audit.NoteOption(r.Context(), fmt.Sprintf("older=%dd", days))
	n, err := h.History.Clear(r.Context(), host, before)
	audit.NoteOption(r.Context(), fmt.Sprintf("deleted=%d", n))
	out := &clearOutcome{Tone: "ok", Title: "History cleared", Text: fmt.Sprintf("Deleted %d samples of %s older than %d days. The file does not shrink; freed space is reused by new samples.", n, scope, days)}
	switch {
	case err != nil:
		out = &clearOutcome{Tone: "err", Title: "Clear failed", Text: fmt.Sprintf("Deleted %d samples of %s before the failure. %s Recording is unaffected.", n, scope, err.Error())}
	case n == 0:
		out = &clearOutcome{Tone: "info", Title: "Nothing cleared", Text: fmt.Sprintf("No samples of %s were older than %d days.", scope, days)}
	}
	h.render(w, "settings/metrics-history-clear.html", &metricsHistoryClearData{pageData: h.head(r, "settings"), Outcome: out})
}

// clearFailed answers a refused clear with 400 and its reason, and a failed one
// with 500 and no detail the page could not show.
func (h *hostPages) clearFailed(w http.ResponseWriter, err error) {
	text := "The metrics history cannot be read or cleared."
	if clearStatus(err) == http.StatusBadRequest {
		text = err.Error()
	}
	http.Error(w, text, clearStatus(err))
}

func clearStatus(err error) int {
	if _, ok := errors.AsType[metricshistory.BadScope](err); ok {
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}
