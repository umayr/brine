package web

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/switches"
)

// BackupSettings is the configuration the Backup page reports.
type BackupSettings struct {
	Destination string
	Keep        int
	Interval    time.Duration // 0: manual only
	// SameDisk is set where the folder is the one in the data folder.
	SameDisk bool
}

// BackupControl is the server-owned snapshot runner. Run is bound to the server's
// lifetime, not the request, so a dropped browser does not abort a snapshot.
type BackupControl interface {
	Settings() BackupSettings
	History() ([]backup.Record, error)
	Run(trigger string) (backup.Record, error)
}

type backupRow struct {
	At               time.Time
	Tone, Label      string
	Trigger          string
	Snapshot, Reason string
	Removed          int
}

type backupOutcome struct {
	Tone, Title, Text string
}

type backupPageData struct {
	pageData
	Configured     bool
	Settings       BackupSettings
	Schedule       string
	Unavailable    bool
	Rows           []backupRow
	CanRun         bool
	DisabledReason string
	Outcome        *backupOutcome
	// Destinations are for the stacks' copies, not Brine's own.
	Destinations *destinationsData
	Switch       featureSwitch
	// Every are the choices of how often. FolderBy, EveryBy and KeepBy say what
	// set each, so that it cannot be changed here.
	Every                     []everyChoice
	FolderBy, EveryBy, KeepBy switches.By
}

type everyChoice struct {
	Value int64 // in seconds
	Label string
	Now   bool
}

// everyChoices are the usual intervals, and the present one.
func everyChoices(now time.Duration) []everyChoice {
	usual := []time.Duration{time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour, 7 * 24 * time.Hour, 0}
	if !slices.Contains(usual, now) {
		usual = append([]time.Duration{now}, usual...)
	}
	out := make([]everyChoice, len(usual))
	for i, every := range usual {
		out[i] = everyChoice{int64(every / time.Second), scheduleLabel(every), every == now}
		if every == 0 {
			out[i].Label = "Only by hand"
		}
	}
	return out
}

// backupSetBy says what set the folder, the interval and the number kept.
func (h *backupPages) backupSetBy() (folder, every, keep switches.By) {
	inFile := func(named bool, option string) bool { return named && !h.File.Options[option] }
	if h.Switches != nil {
		now := h.Switches.Schedule()
		every, keep = now.EveryBy, now.KeepBy
		if h.Started.Backup.Folder != nil {
			folder = switches.ByOption
		}
	} else {
		if inFile(h.File.Backup.Every != nil, "--backup-interval") {
			every = switches.ByFile
		}
		if inFile(h.File.Backup.Keep != nil, "--backup-keep") {
			keep = switches.ByFile
		}
	}
	if inFile(h.File.Backup.Folder != nil, "--backup-dir") {
		folder = switches.ByFile
	}
	return folder, every, keep
}

func backupTrigger(t string) string {
	switch t {
	case "manual":
		return "Manual"
	case "schedule":
		return "Scheduled"
	}
	return t
}

// backupRows returns records newest first. Anything other than a recorded
// success is shown as failed or as the raw reported result, never as success.
func backupRows(records []backup.Record) []backupRow {
	sorted := slices.Clone(records)
	slices.SortStableFunc(sorted, func(a, b backup.Record) int { return b.At.Compare(a.At) })
	rows := make([]backupRow, 0, len(sorted))
	for _, rec := range sorted {
		row := backupRow{At: rec.At, Trigger: backupTrigger(rec.Trigger), Snapshot: rec.Snapshot, Reason: rec.Reason, Removed: len(rec.Removed)}
		switch rec.Result {
		case backup.Succeeded:
			row.Tone, row.Label = "ok", "Succeeded"
		case backup.Failed:
			row.Tone, row.Label = "err", "Failed"
		default:
			row.Tone, row.Label = "unknown", rec.Result
			if row.Label == "" {
				row.Label = "Unknown"
			}
		}
		rows = append(rows, row)
	}
	return rows
}

func scheduleLabel(interval time.Duration) string {
	if interval <= 0 {
		return "Manual only"
	}
	switch {
	case interval%(24*time.Hour) == 0:
		if n := int(interval / (24 * time.Hour)); n > 1 {
			return fmt.Sprintf("Every %d days", n)
		}
		return "Every day"
	case interval%time.Hour == 0:
		if n := int(interval / time.Hour); n > 1 {
			return fmt.Sprintf("Every %d hours", n)
		}
		return "Every hour"
	}
	return "Every " + shortDuration(interval)
}

func (h *backupPages) backupPage(r *http.Request) *backupPageData {
	data := &backupPageData{pageData: h.head(r, "settings")}
	switch {
	case !h.Auth.Enabled():
		data.DisabledReason = "Sign-in is not enabled, so manual backups are unavailable here."
	case !auth.CookieAuthenticated(r):
		data.DisabledReason = "Sign in with a browser session to start a backup."
	default:
		data.CanRun = true
	}
	data.Switch = h.switchOf(r, switches.Backup, h.Backup != nil)
	if h.Backup == nil {
		return data
	}
	// What was recorded stays to be read while backups are off.
	data.Configured, data.Settings = true, h.Backup.Settings()
	data.Schedule = scheduleLabel(data.Settings.Interval)
	data.Every = everyChoices(data.Settings.Interval)
	data.FolderBy, data.EveryBy, data.KeepBy = h.backupSetBy()
	records, err := h.Backup.History()
	if err != nil {
		data.Unavailable = true
		return data
	}
	data.Rows = backupRows(records)
	return data
}

func (h *backupPages) settingsBackup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	data := h.backupPage(r)
	if c, err := r.Cookie(backupResultCookie); err == nil {
		data.Outcome = h.takeBackupOutcome(c.Value)
		http.SetCookie(w, &http.Cookie{Name: backupResultCookie, Path: "/settings/backup", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	}
	data.Destinations = h.destinationsPanel(r)
	h.render(w, "settings/backup.html", data)
}

const backupResultCookie = "brine_backup_result"

type stashedOutcome struct {
	out *backupOutcome
	at  time.Time
}

// stashBackupOutcome keeps one result for the redirect that follows a plain form
// submit. Entries are single-use, expire after two minutes and are capped.
func (h *backupPages) stashBackupOutcome(out *backupOutcome) string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	token := hex.EncodeToString(buf)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.outcomes == nil {
		h.outcomes = map[string]stashedOutcome{}
	}
	for k, v := range h.outcomes {
		if time.Since(v.at) > 2*time.Minute {
			delete(h.outcomes, k)
		}
	}
	if len(h.outcomes) >= 16 {
		h.outcomes = map[string]stashedOutcome{}
	}
	h.outcomes[token] = stashedOutcome{out, time.Now()}
	return token
}

func (h *backupPages) takeBackupOutcome(token string) *backupOutcome {
	h.mu.Lock()
	defer h.mu.Unlock()
	v, ok := h.outcomes[token]
	delete(h.outcomes, token)
	if !ok || time.Since(v.at) > 2*time.Minute {
		return nil
	}
	return v.out
}

// backupRun starts one manual snapshot. It needs an interactive, CSRF-checked
// browser session; bearer tokens, scoped keys and members are refused. Run
// outcomes (succeeded, busy, failed) are answered as 200 notices so HTMX swaps
// them in; every refusal keeps its real status.
func (h *backupPages) backupRun(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !auth.CookieAuthenticated(r) {
		http.Error(w, "Sign in with a browser session to start a backup", http.StatusForbidden)
		return
	}
	// The lease only proves the session is still the one that submitted this form.
	// A snapshot can take long and is bound to the server, so it is released before
	// Run: holding it would block logout and every other submission meanwhile.
	_, release, ok := h.Auth.SubmissionLease(r)
	if !ok {
		http.Error(w, "Browser session changed; sign in again", http.StatusForbidden)
		return
	}
	release()
	if h.backup() == nil {
		http.Error(w, "Backups are not configured", http.StatusServiceUnavailable)
		return
	}
	record, err := h.backup().Run("manual")
	out := &backupOutcome{}
	switch {
	case errors.Is(err, backup.ErrBusy):
		out.Tone, out.Title, out.Text = "warn", "Backup already running", "Another backup holds the destination. Nothing was started or recorded; try again when it finishes."
	case err != nil || record.Result != backup.Succeeded:
		out.Tone, out.Title = "err", "Backup failed"
		out.Text = record.Reason
		if out.Text == "" {
			out.Text = "No reason was reported."
		}
	default:
		out.Tone, out.Title, out.Text = "ok", "Backup succeeded", "Snapshot "+record.Snapshot+" was taken."
		if record.Reason != "" {
			out.Tone, out.Text = "warn", out.Text+" Retention reported: "+record.Reason
		}
	}
	if r.Header.Get("HX-Request") == "true" {
		h.render(w, "backup-result", out)
		return
	}
	// A plain form submit is redirected back with a one-shot result, so a refresh
	// cannot resubmit it and no bare fragment is shown.
	http.SetCookie(w, &http.Cookie{Name: backupResultCookie, Value: h.stashBackupOutcome(out), Path: "/settings/backup", MaxAge: 120, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, "/settings/backup", http.StatusSeeOther)
}
